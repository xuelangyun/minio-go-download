package api

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/pg"
)

// handleGetSettings 获取当前运行时脱敏配置视图。
func (s *Server) handleGetSettings(c *gin.Context) {
	writeOK(c, s.runtimeCfg.GetMaskedView())
}

// handleUpdateSettings 持久化并热更新 PG/MinIO/下载调优参数；仅在连接配置变更时重建连接池，避免干扰在途下载。
func (s *Server) handleUpdateSettings(c *gin.Context) {
	var req model.UpdateSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "请求参数格式错误: "+err.Error())
		return
	}
	prev := s.runtimeCfg.Get()
	updated, err := s.runtimeCfg.Update(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "保存配置失败: "+err.Error())
		return
	}
	if updated.PG != prev.PG {
		s.pgClient.Reconfigure(updated.PG)
	}
	if updated.MinIO != prev.MinIO {
		s.minioClient.Reconfigure(updated.MinIO)
	}
	if s.dlMgr != nil {
		s.dlMgr.ApplyTuningUpdate(updated.DownloadTuning)
	}
	writeOK(c, s.runtimeCfg.GetMaskedView())
}

// handleUpdateDownloadTuning 仅热更新下载调优参数并实时作用于运行中的下载批次，零连接抖动。
func (s *Server) handleUpdateDownloadTuning(c *gin.Context) {
	var req model.DownloadTuningConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "下载调优参数格式错误: "+err.Error())
		return
	}
	updated, err := s.runtimeCfg.UpdateDownloadTuning(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "保存下载调优参数失败: "+err.Error())
		return
	}
	if s.dlMgr != nil {
		s.dlMgr.ApplyTuningUpdate(updated)
	}
	writeOK(c, updated)
}

// handleTestPG 测试给定（或沿用当前密码）PG 连接与只读权限。
func (s *Server) handleTestPG(c *gin.Context) {
	var req model.PgConnectionConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "PG 测试参数错误: "+err.Error())
		return
	}
	resolved := s.runtimeCfg.ResolvePGConfig(req)
	res := pg.TestConnection(c.Request.Context(), resolved)
	writeOK(c, res)
}

// handleTestMinio 测试给定（或沿用当前密钥）MinIO 连接并返回可见桶列表。
func (s *Server) handleTestMinio(c *gin.Context) {
	var req model.MinioConnectionConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "MinIO 测试参数错误: "+err.Error())
		return
	}
	resolved := s.runtimeCfg.ResolveMinioConfig(req)
	res := minioext.TestConnection(c.Request.Context(), resolved)
	writeOK(c, res)
}

// handleSystemShutdown 触发服务端有序安全退出（默认等待在途 Episode 落盘提交后再退出，支持随时传 force_abort_now=true 立即中止）。
func (s *Server) handleSystemShutdown(c *gin.Context) {
	var req model.SystemShutdownRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(c, http.StatusBadRequest, "安全退出参数错误: "+err.Error())
		return
	}

	s.shutdownMu.RLock()
	triggerOpts := s.onShutdownWithOpts
	triggerLegacy := s.onShutdown
	forceAbortFn := s.onForceAbort
	s.shutdownMu.RUnlock()

	if triggerOpts == nil && triggerLegacy == nil {
		writeErr(c, http.StatusServiceUnavailable, "当前运行模式未挂载安全退出触发器")
		return
	}

	activeRuns, inFlightItems := 0, 0
	if s.dlMgr != nil {
		activeRuns, inFlightItems, _ = s.dlMgr.InFlightSummary()
	}
	hasCheck := s.checkerEng != nil && s.checkerEng.ActiveJobSnapshot() != nil

	drainInFlight := true
	if req.DrainInFlight != nil {
		drainInFlight = *req.DrainInFlight
	}
	timeoutSec := req.DrainTimeoutSec
	if !drainInFlight {
		timeoutSec = 0
	} else if timeoutSec <= 0 {
		timeoutSec = 180
	} else if timeoutSec > 1800 {
		timeoutSec = 1800
	}

	if !s.shuttingDown.CompareAndSwap(false, true) {
		if req.ForceAbortNow {
			s.shutdownMu.Lock()
			s.shutdownMode = "immediate"
			s.shutdownTimeoutSec = 0
			s.shutdownReason = "Web UI 用户点击立即中止退出"
			s.shutdownMu.Unlock()
			if forceAbortFn != nil {
				go forceAbortFn()
			}
			writeOK(c, model.SystemShutdownResult{
				Accepted:            true,
				AlreadyShuttingDown: true,
				DrainInFlight:       false,
				ForceAborted:        true,
				ActiveRunsCount:     activeRuns,
				InFlightItems:       inFlightItems,
				HasActiveCheck:      hasCheck,
				Message:             "已触发立即中止：正在终止剩余在途传输并清理 .staging 后退出",
			})
			return
		}
		s.shutdownMu.RLock()
		curDrain := s.shutdownMode != "immediate"
		s.shutdownMu.RUnlock()
		writeOK(c, model.SystemShutdownResult{
			Accepted:            true,
			AlreadyShuttingDown: true,
			DrainInFlight:       curDrain,
			ActiveRunsCount:     activeRuns,
			InFlightItems:       inFlightItems,
			HasActiveCheck:      hasCheck,
			Message:             "服务正在执行安全退出流程，请稍候",
		})
		return
	}

	mode := "drain"
	reason := "Web UI 用户点击安全退出（等待在途落盘）"
	respMsg := "已受理安全退出请求：已停止派发新任务，正在等待在途下载落盘提交后自动关闭服务"
	if !drainInFlight {
		mode = "immediate"
		reason = "Web UI 用户点击立即中止退出"
		respMsg = "已受理立即退出请求：正在中止在途下载、清理 .staging 并刷新 SQLite 后关闭服务"
	} else if inFlightItems == 0 {
		respMsg = "已受理安全退出请求：当前无在途下载，正在刷新 SQLite 后关闭服务"
	}

	s.shutdownMu.Lock()
	s.shutdownMode = mode
	s.shutdownStartedAt = time.Now()
	s.shutdownTimeoutSec = timeoutSec
	s.shutdownReason = reason
	s.shutdownMu.Unlock()

	normalizedDrain := drainInFlight
	normalizedReq := model.SystemShutdownRequest{
		DrainInFlight:   &normalizedDrain,
		DrainTimeoutSec: timeoutSec,
	}

	// 延迟 150ms 触发停机，确保当前 HTTP 200 响应已完整刷回前端页面
	go func() {
		time.Sleep(150 * time.Millisecond)
		if triggerOpts != nil {
			triggerOpts(normalizedReq, reason)
		} else if triggerLegacy != nil {
			triggerLegacy(reason)
		}
	}()

	writeOK(c, model.SystemShutdownResult{
		Accepted:            true,
		AlreadyShuttingDown: false,
		DrainInFlight:       drainInFlight,
		ActiveRunsCount:     activeRuns,
		InFlightItems:       inFlightItems,
		HasActiveCheck:      hasCheck,
		Message:             respMsg,
	})
}
