package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"minio-downloader/internal/model"
)

// handleListPGTables 获取 public schema 表及字段元数据供 SQL 编辑器补全。
func (s *Server) handleListPGTables(c *gin.Context) {
	tables, err := s.pgClient.ListPublicTables(c.Request.Context())
	if err != nil {
		writeErr(c, http.StatusBadGateway, "查询 PG 表元数据失败: "+err.Error())
		return
	}
	writeOK(c, tables)
}

// handleListTemplates 列出内置与自定义 SQL 模板。
func (s *Server) handleListTemplates(c *gin.Context) {
	tpls, err := s.store.ListSqlTemplates(c.Request.Context())
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "查询 SQL 模板失败: "+err.Error())
		return
	}
	writeOK(c, tpls)
}

// handleSaveTemplate 新增或更新自定义 SQL 模板。
func (s *Server) handleSaveTemplate(c *gin.Context) {
	var req model.SaveSqlTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "模板参数格式错误: "+err.Error())
		return
	}
	if req.Name == "" || req.SQLText == "" {
		writeErr(c, http.StatusBadRequest, "模板名称与 SQL 语句均不能为空")
		return
	}
	tpl, err := s.store.SaveSqlTemplate(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, tpl)
}

// handleDeleteTemplate 删除自定义 SQL 模板（内置模板返回 400）。
func (s *Server) handleDeleteTemplate(c *gin.Context) {
	id := c.Param("id")
	if err := s.store.DeleteSqlTemplate(c.Request.Context(), id); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleQueryPreview 在 PG 只读事务下执行 SQL 预览并返回强类型矩阵。
func (s *Server) handleQueryPreview(c *gin.Context) {
	var req model.SqlPreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "查询参数错误: "+err.Error())
		return
	}
	res, err := s.querySvc.Preview(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, res)
}

// handleCommitManifest 流式执行 SQL（可选配额截断）并固化为 SQLite 清单快照。
func (s *Server) handleCommitManifest(c *gin.Context) {
	var req model.CommitManifestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "固化清单参数错误: "+err.Error())
		return
	}
	summary, err := s.querySvc.CommitManifest(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, summary)
}
