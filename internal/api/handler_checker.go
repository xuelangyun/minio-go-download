package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"minio-downloader/internal/model"
)

// handleCheckerStats 查询银河2.2 与 银河2.1 两张 PG 核查表当前各状态计数。
func (s *Server) handleCheckerStats(c *gin.Context) {
	stats, err := s.checkerEng.GetTableStats(c.Request.Context())
	if err != nil {
		writeErr(c, http.StatusBadGateway, "查询 PG 核查统计失败: "+err.Error())
		return
	}
	writeOK(c, stats)
}

// handleListCheckJobs 分页查询本地 SQLite 核查任务历史。
func (s *Server) handleListCheckJobs(c *gin.Context) {
	page, pageSize := parsePageParams(c, 20)
	res, err := s.store.ListCheckJobs(c.Request.Context(), page, pageSize)
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "查询核查历史失败: "+err.Error())
		return
	}
	writeOK(c, res)
}

// handleStartCheckJob 启动银河2.1 或 银河2.2 核查任务。
func (s *Server) handleStartCheckJob(c *gin.Context) {
	var req model.StartCheckJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "核查任务参数错误: "+err.Error())
		return
	}
	job, err := s.checkerEng.StartJob(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, job)
}

// handleStopCheckJob 优雅停止指定核查任务。
func (s *Server) handleStopCheckJob(c *gin.Context) {
	if err := s.checkerEng.StopJob(c.Param("id")); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}
