package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"minio-downloader/internal/model"
)

// handleListManifests 分页查询已保存的 SQLite 数据集清单。
func (s *Server) handleListManifests(c *gin.Context) {
	page, pageSize := parsePageParams(c, 20)
	keyword := c.Query("keyword")
	res, err := s.manifestSvc.List(c.Request.Context(), page, pageSize, keyword)
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "查询清单列表失败: "+err.Error())
		return
	}
	writeOK(c, res)
}

// handleGetManifestDetail 获取单个清单详情与 task_group 分布统计。
func (s *Server) handleGetManifestDetail(c *gin.Context) {
	id := c.Param("id")
	detail, err := s.manifestSvc.Detail(c.Request.Context(), id)
	if err != nil {
		writeErr(c, http.StatusNotFound, err.Error())
		return
	}
	writeOK(c, detail)
}

// handleListManifestItems 分页查询清单内明细。
func (s *Server) handleListManifestItems(c *gin.Context) {
	id := c.Param("id")
	page, pageSize := parsePageParams(c, 50)
	taskGroup := c.Query("task_group")
	keyword := c.Query("keyword")
	res, err := s.manifestSvc.ListItems(c.Request.Context(), id, taskGroup, keyword, page, pageSize)
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "查询清单明细失败: "+err.Error())
		return
	}
	writeOK(c, res)
}

// handleUpdateManifest 修改清单名称和描述。
func (s *Server) handleUpdateManifest(c *gin.Context) {
	id := c.Param("id")
	var req model.UpdateManifestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "更新参数错误: "+err.Error())
		return
	}
	updated, err := s.manifestSvc.Update(c.Request.Context(), id, req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, updated)
}

// handleDeleteManifest 删除清单（若有关联活跃下载批次则拒绝）。
func (s *Server) handleDeleteManifest(c *gin.Context) {
	id := c.Param("id")
	if err := s.manifestSvc.Delete(c.Request.Context(), id); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}
