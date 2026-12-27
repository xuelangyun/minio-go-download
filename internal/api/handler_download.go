package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
// 对非活跃批次（已完结或已暂停未启动），实时核验各绑定盘的物理 UUID 在位状态，避免换盘后仍误显「在线」。
func (s *Server) handleGetDownloadRunDetail(c *gin.Context) {
	ctx := c.Request.Context()
	runID := c.Param("runId")
	detail, err := s.store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		writeErr(c, http.StatusNotFound, err.Error())
		return
	}
	isActive := s.dlMgr != nil && s.dlMgr.EnrichActiveRunDetail(ctx, &detail)
	if !isActive {
		if tgByDisk, tgErr := s.store.GetRunDiskTaskGroupStats(ctx, runID); tgErr == nil && len(tgByDisk) > 0 {
			for i := range detail.Disks {
				if groups := tgByDisk[detail.Disks[i].DiskUUID]; len(groups) > 0 {
					detail.Disks[i].TaskGroups = groups
				}
			}
		}
	}
	if !isActive && s.diskMgr != nil {
		for i := range detail.Disks {
			online, mp, reason := s.diskMgr.ProbeDiskPresence(ctx, detail.Disks[i].DiskUUID, detail.Disks[i].MountPoint)
			v := online
			detail.Disks[i].DiskOnline = &v
			detail.Disks[i].DiskOfflineReason = reason
			if online && mp != "" {
				detail.Disks[i].MountPoint = mp
			}
		}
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

// handleResumeRun 恢复批次（支持可选 disk_uuids 指定要追加/重连到本批次的磁盘，以及 rebalance_oversubscribed 整理超配队列）。
func (s *Server) handleResumeRun(c *gin.Context) {
	var req model.ResumeRunRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(c, http.StatusBadRequest, "恢复批次参数错误: "+err.Error())
		return
	}
	if err := s.dlMgr.ResumeRunWithOptions(c.Request.Context(), c.Param("runId"), req); err != nil {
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

// handlePreviewRemoveDisk 移出磁盘前预检该盘在本批次的待改派数、已完成数据目录清单与随盘 CSV，供前端核对确认。
func (s *Server) handlePreviewRemoveDisk(c *gin.Context) {
	preview, err := s.dlMgr.PreviewRemoveDiskFromRun(c.Request.Context(), c.Param("runId"), c.Param("diskUuid"))
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, preview)
}

// handleRemoveDisk 无需整批暂停，将指定磁盘移出当前批次并改派其未完成项（可选物理删除已完成数据并一并改派）。
func (s *Server) handleRemoveDisk(c *gin.Context) {
	var req model.RemoveDiskRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(c, http.StatusBadRequest, "移出磁盘参数错误: "+err.Error())
		return
	}
	res, err := s.dlMgr.RemoveDiskFromRun(c.Request.Context(), c.Param("runId"), c.Param("diskUuid"), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, res)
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

// handleVerifyDownloadRun 核对指定单盘或全批次的实盘数据条数、大小与归类残留重复情况。
func (s *Server) handleVerifyDownloadRun(c *gin.Context) {
	var req model.VerifyRunDataRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(c, http.StatusBadRequest, "核对请求参数错误: "+err.Error())
		return
	}
	report, err := s.dlMgr.VerifyRunData(c.Request.Context(), c.Param("runId"), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, report)
}

// handleRequeueMissingItems 二次实时复核确认实盘缺失的 COMPLETED 条目并一键重置为 PENDING 补下（同步统计与随盘 CSV）。
func (s *Server) handleRequeueMissingItems(c *gin.Context) {
	var req model.RequeueMissingItemsRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(c, http.StatusBadRequest, "重置缺失项参数错误: "+err.Error())
		return
	}
	res, err := s.dlMgr.RequeueVerifiedMissingItems(c.Request.Context(), c.Param("runId"), req)
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(c, res)
}

// handleExportDownloadRunExcel 导出包含各盘任务明细、盘小计与全批次合计的原生 .xlsx 报表。
func (s *Server) handleExportDownloadRunExcel(c *gin.Context) {
	data, filename, err := s.dlMgr.ExportRunReportExcel(c.Request.Context(), c.Param("runId"))
	if err != nil {
		writeErr(c, http.StatusBadRequest, err.Error())
		return
	}
	encodedName := url.PathEscape(filename)
	c.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="report.xlsx"; filename*=UTF-8''%s`, encodedName))
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data)
}
