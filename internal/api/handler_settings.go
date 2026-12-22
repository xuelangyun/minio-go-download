package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/pg"
)

// handleGetSettings 获取当前运行时脱敏配置视图。
func (s *Server) handleGetSettings(c *gin.Context) {
	writeOK(c, s.runtimeCfg.GetMaskedView())
}

// handleUpdateSettings 持久化并热更新 PG/MinIO/下载调优参数，自动重建连接池。
func (s *Server) handleUpdateSettings(c *gin.Context) {
	var req model.UpdateSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "请求参数格式错误: "+err.Error())
		return
	}
	updated, err := s.runtimeCfg.Update(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "保存配置失败: "+err.Error())
		return
	}
	s.pgClient.Reconfigure(updated.PG)
	s.minioClient.Reconfigure(updated.MinIO)
	writeOK(c, s.runtimeCfg.GetMaskedView())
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
