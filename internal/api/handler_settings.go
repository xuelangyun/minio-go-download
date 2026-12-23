package api

import (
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

// handleSystemShutdown 触发服务端有序安全退出（暂停在途下载、清理 .staging、停止核查、刷新 SQLite 后退出进程）。
func (s *Server) handleSystemShutdown(c *gin.Context) {
	s.shutdownMu.RLock()
	trigger := s.onShutdown
	s.shutdownMu.RUnlock()

	if trigger == nil {
		writeErr(c, http.StatusServiceUnavailable, "当前运行模式未挂载安全退出触发器")
		return
	}

	activeRuns := 0
	if s.dlMgr != nil {
		activeRuns = len(s.dlMgr.ActiveRunsTelemetry())
	}
	hasCheck := s.checkerEng != nil && s.checkerEng.ActiveJobSnapshot() != nil

	if !s.shuttingDown.CompareAndSwap(false, true) {
		writeOK(c, model.SystemShutdownResult{
			Accepted:            true,
			AlreadyShuttingDown: true,
			ActiveRunsCount:     activeRuns,
			HasActiveCheck:      hasCheck,
			Message:             "服务正在执行安全退出流程，请稍候",
		})
		return
	}

	// 延迟 150ms 触发停机，确保当前 HTTP 200 响应已完整刷回前端页面
	go func() {
		time.Sleep(150 * time.Millisecond)
		trigger("Web UI 用户点击安全退出")
	}()

	writeOK(c, model.SystemShutdownResult{
		Accepted:            true,
		AlreadyShuttingDown: false,
		ActiveRunsCount:     activeRuns,
		HasActiveCheck:      hasCheck,
		Message:             "已受理安全退出请求：正在暂停在途下载、停止核查并刷新 SQLite 后关闭服务",
	})
}
