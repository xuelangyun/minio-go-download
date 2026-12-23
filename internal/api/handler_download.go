package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"minio-downloader/internal/model"
)

// handlePlanDownload 二级亲和分盘 Dry-Run 预演接口。
func (s *Server) handlePlanDownload(c *gin.Context) {
	var req model.PlanDownloadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "分盘预演参数错误: "+err.Error())
		return
	}
	preview, err := s.dlMgr.PlanDownload(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, preview)
}

// handleCreateDownloadRun 基于清单创建并启动新的独立下载执行批次。
func (s *Server) handleCreateDownloadRun(c *gin.Context) {
	var req model.CreateDownloadRunRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "创建下载批次参数错误: "+err.Error())
		return
	}
	summary, err := s.dlMgr.CreateAndStartRun(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, summary)
}

// handleListDownloadRuns 分页查询历史与当前下载批次（支持 hide_cancelled=true 过滤已取消批次防干扰）。
func (s *Server) handleListDownloadRuns(c *gin.Context) {
	page, pageSize := parsePageParams(c, 20)
	hideCancelled := strings.EqualFold(c.Query("hide_cancelled"), "true") || c.Query("hide_cancelled") == "1"
	res, err := s.store.ListDownloadRuns(c.Request.Context(), page, pageSize, hideCancelled)
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "查询下载批次失败: "+err.Error())
		return
	}
	writeOK(c, res)
}

// handleGetDownloadRunDetail 获取单批次详情与各绑定盘状态。
func (s *Server) handleGetDownloadRunDetail(c *gin.Context) {
	runID := c.Param("runId")
	detail, err := s.store.GetDownloadRunDetail(c.Request.Context(), runID)
	if err != nil {
		writeErr(c, http.StatusNotFound, err.Error())
		return
	}
	writeOK(c, detail)
}

// handleListDownloadRunItems 按状态/磁盘/task_group/关键字分页查询 episode 明细。
func (s *Server) handleListDownloadRunItems(c *gin.Context) {
	page, pageSize := parsePageParams(c, 50)
	filter := model.DownloadItemFilter{
		RunID:     c.Param("runId"),
		Status:    c.Query("status"),
		DiskUUID:  c.Query("disk_uuid"),
		TaskGroup: c.Query("task_group"),
		Keyword:   c.Query("keyword"),
		Page:      page,
		PageSize:  pageSize,
	}
	res, err := s.store.ListDownloadRunItems(c.Request.Context(), filter)
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "查询批次明细失败: "+err.Error())
		return
	}
	writeOK(c, res)
}

// handlePauseRun 暂停下载批次。
func (s *Server) handlePauseRun(c *gin.Context) {
	if err := s.dlMgr.PauseRun(c.Request.Context(), c.Param("runId")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleResumeRun 恢复批次（含 PAUSED_WAIT_DISK 换盘后重分配恢复）。
func (s *Server) handleResumeRun(c *gin.Context) {
	if err := s.dlMgr.ResumeRun(c.Request.Context(), c.Param("runId")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleCancelRun 取消批次并清理暂存残片。
func (s *Server) handleCancelRun(c *gin.Context) {
	if err := s.dlMgr.CancelRun(c.Request.Context(), c.Param("runId")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleDeleteDownloadRun 删除已终结（已取消/已完成/部分失败）的下载批次记录，不触碰磁盘数据。
func (s *Server) handleDeleteDownloadRun(c *gin.Context) {
	if err := s.dlMgr.DeleteRun(c.Request.Context(), c.Param("runId")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleForceFailover 人工将掉线盘未完成项立即改派到其他健康盘。
func (s *Server) handleForceFailover(c *gin.Context) {
	res, err := s.dlMgr.ForceFailoverDisk(c.Request.Context(), c.Param("runId"), c.Param("diskUuid"))
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, res)
}

// handleRetryOnline 人工重插盘后触发立即探测并恢复该盘上线。
func (s *Server) handleRetryOnline(c *gin.Context) {
	if err := s.dlMgr.RetryOnlineDisk(c.Request.Context(), c.Param("runId"), c.Param("diskUuid")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handlePauseDisk 手动暂停运行中批次的指定磁盘，保留其队列不影响其他盘。
func (s *Server) handlePauseDisk(c *gin.Context) {
	if err := s.dlMgr.PauseDisk(c.Request.Context(), c.Param("runId"), c.Param("diskUuid")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleResumeDisk 恢复运行中批次里已暂停的指定磁盘继续下载。
func (s *Server) handleResumeDisk(c *gin.Context) {
	if err := s.dlMgr.ResumeDisk(c.Request.Context(), c.Param("runId"), c.Param("diskUuid")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleRetryFailed 重试本批次全部 FAILED 项。
func (s *Server) handleRetryFailed(c *gin.Context) {
	res, err := s.dlMgr.RetryFailedItems(c.Request.Context(), c.Param("runId"))
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, res)
}
