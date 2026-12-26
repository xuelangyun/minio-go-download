package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"minio-downloader/internal/model"
)

// handleScanVolumes 扫描操作系统挂载卷并自动重绑漂移的盘符/挂载点。
func (s *Server) handleScanVolumes(c *gin.Context) {
	vols, err := s.diskMgr.ScanVolumes(c.Request.Context())
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "扫描系统磁盘失败: "+err.Error())
		return
	}
	writeOK(c, vols)
}

// handleListDisks 列出已注册 SSD 台账及实时在线状态/剩余水位。
func (s *Server) handleListDisks(c *gin.Context) {
	disks, err := s.diskMgr.ListRegisteredDisks(c.Request.Context())
	if err != nil {
		writeErr(c, http.StatusInternalServerError, "读取磁盘台账失败: "+err.Error())
		return
	}
	writeOK(c, disks)
}

// handleRegisterDisk 注册挂载盘或手动目录。
func (s *Server) handleRegisterDisk(c *gin.Context) {
	var req model.RegisterDiskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "注册磁盘参数错误: "+err.Error())
		return
	}
	view, err := s.diskMgr.RegisterDisk(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	if s.dlMgr != nil {
		s.dlMgr.ApplyDiskConfigUpdate(view.DiskUUID, view.Label, view.MaxConcurrency, view.ReserveBytes)
	}
	writeOK(c, view)
}

// handleUpdateDisk 更新已注册磁盘备注、数据子目录、预留空间、并发流数与启用状态，并实时热更新到在途下载批次。
func (s *Server) handleUpdateDisk(c *gin.Context) {
	uuid := c.Param("uuid")
	var req model.UpdateDiskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeErr(c, http.StatusBadRequest, "更新磁盘参数错误: "+err.Error())
		return
	}
	view, err := s.diskMgr.UpdateDisk(c.Request.Context(), uuid, req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	if s.dlMgr != nil {
		s.dlMgr.ApplyDiskConfigUpdate(view.DiskUUID, view.Label, view.MaxConcurrency, view.ReserveBytes)
	}
	writeOK(c, view)
}

// handleDeleteDisk 从台账移除磁盘（不删除物理盘数据）。
func (s *Server) handleDeleteDisk(c *gin.Context) {
	uuid := c.Param("uuid")
	if err := s.diskMgr.DeleteDisk(c.Request.Context(), uuid); err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, model.EmptyResult{})
}

// handleBenchmarkDisk 对指定磁盘执行高精度顺序写测速。
func (s *Server) handleBenchmarkDisk(c *gin.Context) {
	uuid := c.Param("uuid")
	var req model.DiskBenchmarkRequest
	_ = c.ShouldBindJSON(&req)
	res, err := s.diskMgr.BenchmarkDisk(c.Request.Context(), uuid, req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, res)
}

// handleBenchmarkDisksBatch 对多块磁盘同步起跑并发测速，验证聚合写带宽与硬盘盒/总线共享瓶颈。
func (s *Server) handleBenchmarkDisksBatch(c *gin.Context) {
	var req model.DiskBatchBenchmarkRequest
	_ = c.ShouldBindJSON(&req)
	res, err := s.diskMgr.BenchmarkDisksConcurrent(c.Request.Context(), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, res)
}
