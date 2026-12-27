package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"minio-downloader/internal/model"
)

// handlePlanConsolidation 生成按最小搬移数据量优先的跨盘任务归类移动计划。
func (s *Server) handlePlanConsolidation(c *gin.Context) {
	var req model.ConsolidatePlanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "归类计划参数错误: "+err.Error())
		return
	}
	preview, err := s.dlMgr.PlanConsolidation(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, preview)
}

// handleStartConsolidationJob 确认并启动内存缓冲跨盘归类移动作业。
func (s *Server) handleStartConsolidationJob(c *gin.Context) {
	var req model.StartConsolidateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "启动归类参数错误: "+err.Error())
		return
	}
	snap, err := s.dlMgr.StartConsolidationJob(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, snap)
}

// handleGetCurrentConsolidationJob 查询当前活跃、暂停或最近一次归类作业快照。
func (s *Server) handleGetCurrentConsolidationJob(c *gin.Context) {
	writeOK(c, s.dlMgr.CurrentConsolidationJob())
}

// handlePauseConsolidationJob 暂停运行中的跨盘归类作业。
func (s *Server) handlePauseConsolidationJob(c *gin.Context) {
	if err := s.dlMgr.PauseConsolidation(c.Request.Context(), c.Param("jobId")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleResumeConsolidationJob 继续执行已暂停的跨盘归类作业。
func (s *Server) handleResumeConsolidationJob(c *gin.Context) {
	if err := s.dlMgr.ResumeConsolidation(c.Request.Context(), c.Param("jobId")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleCancelConsolidationJob 取消归类作业（已成功移动项保留在目标盘，未完成项保留在源盘）。
func (s *Server) handleCancelConsolidationJob(c *gin.Context) {
	if err := s.dlMgr.CancelConsolidation(c.Request.Context(), c.Param("jobId")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}
