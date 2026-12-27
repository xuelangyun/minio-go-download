package downloader

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"minio-downloader/internal/config"
	"minio-downloader/internal/disk"
	"minio-downloader/internal/manifest"
	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/scheduler"
	"minio-downloader/internal/sqlite"
)

// Manager 协调多个下载执行批次（支持同 manifest 1:N 反复发起新批次）、掉盘切盘与优雅停机。
type Manager struct {
	store       *sqlite.Store
	manifestSvc *manifest.Service
	diskMgr     *disk.Manager
	minioClient *minioext.Client
	runtimeCfg  *config.RuntimeManager

	mu           sync.RWMutex
	activeRuns   map[string]*activeRun
	shuttingDown atomic.Bool
}

// ShutdownOptions 控制下载管理器安全退出行为（支持等在途下完再退出、最长等待超时与随时强制中止）。
type ShutdownOptions struct {
	DrainInFlight bool            // true: 停止派发新任务并等待在途 Episode 落盘；false: 立即中止
	DrainTimeout  time.Duration   // Drain 最长等待时长（<=0 默认 180 秒）
	AbortCh       <-chan struct{} // 关闭该通道时立即从 Drain 转为强制中止
}

// NewManager 创建下载批次管理器。
func NewManager(
	store *sqlite.Store,
	manifestSvc *manifest.Service,
	diskMgr *disk.Manager,
	minioClient *minioext.Client,
	runtimeCfg *config.RuntimeManager,
) *Manager {
	return &Manager{
		store:       store,
		manifestSvc: manifestSvc,
		diskMgr:     diskMgr,
		minioClient: minioClient,
		runtimeCfg:  runtimeCfg,
		activeRuns:  make(map[string]*activeRun),
	}
}

// activeRun 单个运行中或等待换盘中的下载批次内存态协调器。
type activeRun struct {
	mgr               *Manager
	runID             string
	runName           string
	disconnectWaitSec int
	totalItems        int64
	expectedBytes     int64
	sessionStartBytes int64
	startedAt         time.Time

	mu                sync.Mutex
	status            string
	lastError         string
	workers           map[string]*DiskWorker
	workerOrder       []string
	unassignedQueue   []model.DownloadRunItemView
	unassignedDBCount int64
	unassignedDBBytes int64
	runCtx            context.Context
	cancelFunc        context.CancelFunc
	wg                sync.WaitGroup

	completedItems    atomic.Int64
	skippedEmptyItems atomic.Int64
	failedItems       atomic.Int64
	downloadedBytes   atomic.Int64
	workerCount       atomic.Int32
}

func maxInt64Zero(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

// activeBufferDiskCount 统计当前批次中实际占用或即将占用串行写缓冲池的活跃在线盘数（排除历史 OFFLINE/FULL/空闲盘）。
func (ar *activeRun) activeBufferDiskCount(includingDiskUUID string) int {
	if ar == nil {
		return 1
	}
	ar.mu.Lock()
	workers := make([]*DiskWorker, 0, len(ar.workers))
	for _, wk := range ar.workers {
		if wk != nil {
			workers = append(workers, wk)
		}
	}
	ar.mu.Unlock()

	if len(workers) == 0 {
		if cnt := int(ar.workerCount.Load()); cnt > 0 {
			return cnt
		}
		return 1
	}

	active := 0
	for _, wk := range workers {
		if wk.diskUUID == includingDiskUUID || wk.isActiveBufferConsumer() {
			active++
		}
	}
	if active < 1 {
		return 1
	}
	return active
}

func (ar *activeRun) unassignedTotalLocked() int64 {
	return int64(len(ar.unassignedQueue)) + ar.unassignedDBCount
}

func (ar *activeRun) unassignedBytesTotalLocked() int64 {
	total := ar.unassignedDBBytes
	for _, it := range ar.unassignedQueue {
		if it.ExpectedBytes > 0 {
			total += it.ExpectedBytes
		}
	}
	return total
}

// PlanDownload 执行按组聚合的二级亲和分盘 Dry-Run 预演，不写数据库（15 万+ 明细仅按组聚合计算）。
func (m *Manager) PlanDownload(ctx context.Context, req model.PlanDownloadRequest) (model.DownloadPlanPreview, error) {
	groupStats, err := m.manifestSvc.GetGroupPlanStats(ctx, req.ManifestID)
	if err != nil {
		return model.DownloadPlanPreview{}, err
	}
	if len(groupStats) == 0 {
		return model.DownloadPlanPreview{}, fmt.Errorf("清单为空或不存在: %s", req.ManifestID)
	}
	candidates, err := m.buildCandidateDisks(ctx, req.DiskUUIDs, req.OverrideReserveBytes)
	if err != nil {
		return model.DownloadPlanPreview{}, err
	}
	out, err := scheduler.BuildGroupedAffinityPlan(req.ManifestID, groupStats, candidates, func(taskGroup string) ([]model.ManifestItemLite, error) {
		return m.manifestSvc.GetGroupItemsLite(ctx, req.ManifestID, taskGroup)
	})
	if err != nil {
		return model.DownloadPlanPreview{}, err
	}
	return out.Preview, nil
}

// CreateAndStartRun 基于指定 manifest_id 创建新的独立下载执行批次并立即异步启动（按组规划 + SQL 内部直灌）。
func (m *Manager) CreateAndStartRun(ctx context.Context, req model.CreateDownloadRunRequest) (model.DownloadRunSummary, error) {
	if m.shuttingDown.Load() {
		return model.DownloadRunSummary{}, fmt.Errorf("服务正在执行安全退出，已禁止启动新下载批次")
	}
	groupStats, err := m.manifestSvc.GetGroupPlanStats(ctx, req.ManifestID)
	if err != nil {
		return model.DownloadRunSummary{}, err
	}
	if len(groupStats) == 0 {
		return model.DownloadRunSummary{}, fmt.Errorf("清单为空或不存在: %s", req.ManifestID)
	}
	detail, err := m.manifestSvc.Detail(ctx, req.ManifestID)
	if err != nil {
		return model.DownloadRunSummary{}, err
	}

	candidates, err := m.buildCandidateDisks(ctx, req.DiskUUIDs, 0)
	if err != nil {
		return model.DownloadRunSummary{}, err
	}
	planOut, err := scheduler.BuildGroupedAffinityPlan(req.ManifestID, groupStats, candidates, func(taskGroup string) ([]model.ManifestItemLite, error) {
		return m.manifestSvc.GetGroupItemsLite(ctx, req.ManifestID, taskGroup)
	})
	if err != nil {
		return model.DownloadRunSummary{}, err
	}
	if planOut.Preview.UnassignedItems > 0 && !req.AllowPartialStart {
		return model.DownloadRunSummary{}, fmt.Errorf("所选 SSD 总可用空间不足，存在 %d 条无法分配的记录（缺口 %d 字节）；请勾选更多盘或确认允许部分启动",
			planOut.Preview.UnassignedItems, planOut.Preview.UnassignedBytes)
	}

	runID := "run_" + uuid.NewString()
	runName := strings.TrimSpace(req.RunName)
	if runName == "" {
		runName = fmt.Sprintf("%s_%s", detail.Name, time.Now().Format("0102_150405"))
	}
	waitSec := req.DisconnectWaitSec
	if waitSec < -1 {
		waitSec = m.runtimeCfg.Get().DownloadTuning.DefaultDisconnectWaitSec
	}

	now := time.Now().Format(time.RFC3339)
	runSummary := model.DownloadRunSummary{
		RunID:             runID,
		ManifestID:        req.ManifestID,
		ManifestName:      detail.Name,
		RunName:           runName,
		Status:            model.RunStatusRunning,
		DisconnectWaitSec: waitSec,
		TotalItems:        planOut.Preview.TotalItems,
		ExpectedBytes:     planOut.Preview.TotalBytes,
		CreatedAt:         now,
		StartedAt:         now,
	}

	planDiskMap := make(map[string]model.DiskPlanSummary, len(planOut.Preview.DiskPlans))
	for _, dp := range planOut.Preview.DiskPlans {
		planDiskMap[dp.DiskUUID] = dp
	}

	runDisks := make([]model.DownloadRunDisk, 0, len(candidates))
	for _, c := range candidates {
		dp := planDiskMap[c.DiskUUID]
		runDisks = append(runDisks, model.DownloadRunDisk{
			RunID:         runID,
			DiskUUID:      c.DiskUUID,
			Label:         c.Label,
			MountPoint:    c.MountPoint,
			DataRoot:      c.DataRoot,
			PriorityOrder: c.PriorityOrder,
			RuntimeState:  model.DiskStateOnline,
			AssignedItems: dp.AssignedItems,
			AssignedBytes: dp.AssignedBytes,
		})
	}

	if err := m.store.CreateDownloadRunFromPlan(ctx, runSummary, runDisks, planOut.FullGroupDisk, planOut.SplitItemDisk); err != nil {
		return model.DownloadRunSummary{}, err
	}

	initialDiskGroups := make(map[string][]string, len(planOut.Preview.DiskPlans))
	for _, dp := range planOut.Preview.DiskPlans {
		groups := make([]string, 0, len(dp.FullGroups)+len(dp.SplitGroups))
		groups = append(groups, dp.FullGroups...)
		groups = append(groups, dp.SplitGroups...)
		initialDiskGroups[dp.DiskUUID] = groups
	}

	if err := m.startRunByID(ctx, runID, false, true, initialDiskGroups); err != nil {
		return model.DownloadRunSummary{}, err
	}
	return runSummary, nil
}

// PauseRun 暂停指定下载批次。
func (m *Manager) PauseRun(ctx context.Context, runID string) error {
	m.mu.Lock()
	ar, ok := m.activeRuns[runID]
	if ok {
		delete(m.activeRuns, runID)
	}
	m.mu.Unlock()

	if ok {
		ar.stopWorkers()
	}
	return m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusPaused, "", false)
}

// ResumeRun 恢复指定批次（空选盘参数，保持向后兼容）。
func (m *Manager) ResumeRun(ctx context.Context, runID string) error {
	return m.ResumeRunWithOptions(ctx, runID, model.ResumeRunRequest{})
}

// ResumeRunWithDisks 恢复指定批次或换盘重分配（兼容既有调用签名）。
func (m *Manager) ResumeRunWithDisks(ctx context.Context, runID string, diskUUIDs []string) error {
	return m.ResumeRunWithOptions(ctx, runID, model.ResumeRunRequest{DiskUUIDs: diskUUIDs})
}

// ResumeRunWithOptions 恢复指定批次、运行中提前加盘或按真实剩余空间整理超配队列：
//   - 当批次已在活跃态（RUNNING / PAUSED_WAIT_DISK）时，支持直接绑定/启动新选盘、整理超配盘尾部待下队列并重分配未分配项；
//     req.DiskUUIDs 非 nil 时严格仅处理所选盘（绝不误拉其他并发批次正在使用的盘）；
//   - 当批次处于已暂停/重启恢复态时，先仅按原绑定盘启动；若显式传入了 req.DiskUUIDs 或 req.RebalanceOversubscribed，再立即追加所选盘/整理超配并重分配。
func (m *Manager) ResumeRunWithOptions(ctx context.Context, runID string, req model.ResumeRunRequest) error {
	if m.shuttingDown.Load() {
		return fmt.Errorf("服务正在执行安全退出，已禁止恢复或变更下载批次")
	}
	m.mu.RLock()
	_, running := m.activeRuns[runID]
	m.mu.RUnlock()
	if running {
		return m.attachNewDisksAndReassign(ctx, runID, req.DiskUUIDs, req.RebalanceOversubscribed)
	}
	if err := m.startRunByID(ctx, runID, false, false, nil); err != nil {
		return err
	}
	if req.DiskUUIDs != nil || req.RebalanceOversubscribed {
		return m.attachNewDisksAndReassign(ctx, runID, req.DiskUUIDs, req.RebalanceOversubscribed)
	}
	return nil
}

// RemoveDiskFromRun 无需整批暂停和手动停用磁盘，直接将指定磁盘移出当前批次并改派其未完成项；
// 当 opts.DeleteCompletedData 为 true 时，会先校验磁盘在线/挂载完整，物理删除本批次该盘上已完成的目录与随盘 CSV，
// 再将已完成/空跳过/失败项与未完成项一并重置为 PENDING 改派到其他健康盘（无可用盘时挂起为 PAUSED_WAIT_DISK）。
func (m *Manager) RemoveDiskFromRun(ctx context.Context, runID, diskUUID string, opts model.RemoveDiskRequest) (model.ReassignResult, error) {
	m.mu.RLock()
	ar, running := m.activeRuns[runID]
	m.mu.RUnlock()

	if running {
		ar.mu.Lock()
		w, exists := ar.workers[diskUUID]
		ar.mu.Unlock()
		if !exists || w == nil {
			return model.ReassignResult{}, fmt.Errorf("批次未绑定该磁盘: %s", diskUUID)
		}

		// 若勾选了删除已完成数据，先校验磁盘当前在线可读可删，避免离线盘误停写或删错路径
		var resolvedDataRoot string
		if opts.DeleteCompletedData {
			w.mu.Lock()
			mp, dr, devID := w.mountPoint, w.dataRoot, w.expectedDevID
			w.mu.Unlock()
			_, vDR, err := m.verifyDiskAccessibleForDeletion(ctx, diskUUID, mp, dr, devID, true)
			if err != nil {
				return model.ReassignResult{}, err
			}
			resolvedDataRoot = vDR
		}

		reason := "人工移出本批次并改派"
		if opts.DeleteCompletedData {
			reason = "人工移出本批次并删除已完成数据改派"
		}
		pending, err := w.EvictPending(ctx, reason, opts.DeleteCompletedData)
		if err != nil {
			return model.ReassignResult{}, err
		}

		var delOut diskCompletedDeleteOutcome
		if opts.DeleteCompletedData {
			w.mu.Lock()
			mp, dr, devID := w.mountPoint, w.dataRoot, w.expectedDevID
			w.mu.Unlock()
			if _, vDR, vErr := m.verifyDiskAccessibleForDeletion(ctx, diskUUID, mp, dr, devID, true); vErr == nil && vDR != "" {
				resolvedDataRoot = vDR
			}
			delOut, err = m.deleteDiskCompletedDataAndCollectReset(ctx, runID, diskUUID, resolvedDataRoot)
			if err != nil {
				return model.ReassignResult{}, err
			}
			// 同步回滚内存已完成/失败/已写统计，避免遥测展示滞后或超过 100%
			addClampedAtomic(&ar.completedItems, -delOut.decCompleted)
			addClampedAtomic(&ar.skippedEmptyItems, -delOut.decSkipped)
			addClampedAtomic(&ar.failedItems, -delOut.decFailed)
			addClampedAtomic(&ar.downloadedBytes, -delOut.decBytes)
			addClampedAtomic(&w.completedItems, -(delOut.decCompleted + delOut.decSkipped))
			addClampedAtomic(&w.writtenBytes, -delOut.decBytes)
			addClampedAtomic(&w.assignedItems, -int64(len(delOut.resetItems)))
			addClampedAtomic(&w.assignedBytes, -delOut.resetExpectedBytes)
			w.csvDirty.Store(false)
		}

		// 合并未完成项与本次物理删除后需重下的条目（按 item.ID 去重）
		allToReassign := make([]model.DownloadRunItemView, 0, len(pending)+len(delOut.resetItems))
		seenID := make(map[int64]struct{}, len(pending)+len(delOut.resetItems))
		for _, it := range pending {
			if _, dup := seenID[it.ID]; dup {
				continue
			}
			seenID[it.ID] = struct{}{}
			allToReassign = append(allToReassign, it)
		}
		for _, it := range delOut.resetItems {
			if _, dup := seenID[it.ID]; dup {
				continue
			}
			seenID[it.ID] = struct{}{}
			allToReassign = append(allToReassign, it)
		}

		var res model.ReassignResult
		if len(allToReassign) > 0 {
			res = ar.reassignItemsFromDisk(ctx, diskUUID, allToReassign, reason)
		} else {
			ar.mu.Lock()
			res = model.ReassignResult{
				ReassignedCount: 0,
				UnassignedCount: ar.unassignedTotalLocked(),
				RunStatus:       ar.status,
			}
			curStatus := ar.status
			curErr := ar.lastError
			ar.mu.Unlock()
			_ = m.store.SyncDownloadRunStats(ctx, runID, curStatus, curErr, false)
		}
		res.DeletedCompletedItems = delOut.deletedCompletedItems
		res.DeletedCompletedBytes = delOut.deletedCompletedBytes

		if removed, dErr := m.store.DeleteDownloadRunDiskIfEmpty(ctx, runID, diskUUID); dErr == nil && removed {
			ar.mu.Lock()
			if curW, ok := ar.workers[diskUUID]; ok && curW == w {
				delete(ar.workers, diskUUID)
				filtered := ar.workerOrder[:0]
				for _, du := range ar.workerOrder {
					if du != diskUUID {
						filtered = append(filtered, du)
					}
				}
				ar.workerOrder = filtered
				ar.workerCount.Store(int32(len(ar.workerOrder)))
			}
			ar.mu.Unlock()
			w.StopWorker()
			res.DiskRemoved = true
		}

		ar.checkCompletion(ctx)
		ar.mu.Lock()
		res.UnassignedCount = ar.unassignedTotalLocked()
		res.RunStatus = ar.status
		ar.mu.Unlock()

		if len(delOut.deleteErrors) > 0 {
			return res, fmt.Errorf("已改派可处理项，但有 %d 条已完成目录删除失败（首条: %s）", len(delOut.deleteErrors), delOut.deleteErrors[0])
		}
		return res, nil
	}

	// 非活跃批次：仅允许 PAUSED / PAUSED_WAIT_DISK 在 SQLite 内安全退回未完成项（可选物理清除已完成数据）
	detail, err := m.store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		return model.ReassignResult{}, err
	}
	if detail.Run.Status != model.RunStatusPaused && detail.Run.Status != model.RunStatusPausedWaitDisk {
		return model.ReassignResult{}, fmt.Errorf("当前批次状态为 %s，不支持移出磁盘", detail.Run.Status)
	}
	var targetDisk *model.DownloadRunDisk
	for i := range detail.Disks {
		if detail.Disks[i].DiskUUID == diskUUID {
			targetDisk = &detail.Disks[i]
			break
		}
	}
	if targetDisk == nil {
		return model.ReassignResult{}, fmt.Errorf("批次未绑定该磁盘: %s", diskUUID)
	}

	var delOut diskCompletedDeleteOutcome
	if opts.DeleteCompletedData {
		_, resolvedDR, vErr := m.verifyDiskAccessibleForDeletion(ctx, diskUUID, targetDisk.MountPoint, targetDisk.DataRoot, 0, false)
		if vErr != nil {
			return model.ReassignResult{}, vErr
		}
		delOut, err = m.deleteDiskCompletedDataAndCollectReset(ctx, runID, diskUUID, resolvedDR)
		if err != nil {
			return model.ReassignResult{}, err
		}
		if len(delOut.resetItems) > 0 {
			updates := make([]sqlite.RunItemReassignUpdate, 0, len(delOut.resetItems))
			for _, it := range delOut.resetItems {
				updates = append(updates, sqlite.RunItemReassignUpdate{
					ItemID:           it.ID,
					AssignedDiskUUID: "",
					ReassignCount:    it.ReassignCount + 1,
					ErrorMsg:         "人工移出并清除已完成数据待重分配",
				})
			}
			if bErr := m.store.BatchReassignRunItems(ctx, updates); bErr != nil {
				return model.ReassignResult{}, bErr
			}
		}
	}

	if _, err := m.store.UnassignDiskPendingItems(ctx, runID, diskUUID); err != nil {
		return model.ReassignResult{}, err
	}
	if !opts.DeleteCompletedData {
		if _, resolvedDR, vErr := m.verifyDiskAccessibleForDeletion(ctx, diskUUID, targetDisk.MountPoint, targetDisk.DataRoot, 0, false); vErr == nil && resolvedDR != "" {
			cleanupRunStagingDir(resolvedDR, runID)
		}
	}
	_ = m.store.UpdateDownloadRunDiskState(ctx, runID, diskUUID, targetDisk.MountPoint, targetDisk.DataRoot, model.DiskStateOffline)
	removed, _ := m.store.DeleteDownloadRunDiskIfEmpty(ctx, runID, diskUUID)

	pendingByDisk, _ := m.store.GetRunPendingCountsByDisk(ctx, runID)
	unassigned := pendingByDisk[""]
	nextStatus := detail.Run.Status
	nextErr := detail.Run.LastError
	if unassigned > 0 {
		nextStatus = model.RunStatusPausedWaitDisk
		nextErr = fmt.Sprintf("已将磁盘「%s」移出，尚有 %d 条未分配记录等待勾选新盘后重分配", targetDisk.Label, unassigned)
	}
	_ = m.store.SyncDownloadRunStats(ctx, runID, nextStatus, nextErr, false)
	res := model.ReassignResult{
		ReassignedCount:       0,
		UnassignedCount:       unassigned,
		RunStatus:             nextStatus,
		DiskRemoved:           removed,
		DeletedCompletedItems: delOut.deletedCompletedItems,
		DeletedCompletedBytes: delOut.deletedCompletedBytes,
	}
	if len(delOut.deleteErrors) > 0 {
		return res, fmt.Errorf("已退回可处理项，但有 %d 条已完成目录删除失败（首条: %s）", len(delOut.deleteErrors), delOut.deleteErrors[0])
	}
	return res, nil
}

// CancelRun 取消下载批次并清理各绑定盘的 .staging/<run_id> 残片。
func (m *Manager) CancelRun(ctx context.Context, runID string) error {
	m.mu.Lock()
	ar, ok := m.activeRuns[runID]
	if ok {
		delete(m.activeRuns, runID)
	}
	m.mu.Unlock()

	if ok {
		ar.stopWorkers()
	}

	detail, err := m.store.GetDownloadRunDetail(ctx, runID)
	if err == nil {
		for _, d := range detail.Disks {
			cleanupRunStagingDir(d.DataRoot, runID)
		}
	}
	return m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusCancelled, "用户手动取消批次", true)
}

// DeleteRun 删除已终结（已取消/已完成/部分失败）的下载批次记录，不触碰磁盘上已下载的数据文件。
func (m *Manager) DeleteRun(ctx context.Context, runID string) error {
	m.mu.RLock()
	_, active := m.activeRuns[runID]
	m.mu.RUnlock()
	if active {
		return fmt.Errorf("下载批次正在运行或等待换盘中，请先取消后再删除")
	}
	return m.store.DeleteDownloadRun(ctx, runID)
}

// ForceFailoverDisk 人工立即将处于等待重连的掉线盘未完成项改派到其他健康盘。
func (m *Manager) ForceFailoverDisk(ctx context.Context, runID, diskUUID string) (model.ReassignResult, error) {
	m.mu.RLock()
	ar, ok := m.activeRuns[runID]
	m.mu.RUnlock()
	if !ok {
		return model.ReassignResult{}, fmt.Errorf("下载批次未在运行中: %s", runID)
	}
	ar.mu.Lock()
	w, exists := ar.workers[diskUUID]
	ar.mu.Unlock()
	if !exists {
		return model.ReassignResult{}, fmt.Errorf("批次未绑定该磁盘: %s", diskUUID)
	}

	w.TriggerForceFailover()
	// 稍等状态机完成改派汇总
	time.Sleep(150 * time.Millisecond)

	ar.mu.Lock()
	unassigned := ar.unassignedTotalLocked()
	status := ar.status
	ar.mu.Unlock()

	return model.ReassignResult{
		ReassignedCount: 0,
		UnassignedCount: unassigned,
		RunStatus:       status,
	}, nil
}

// RetryOnlineDisk 人工重插盘后触发立即探测并尝试恢复该盘上线。
func (m *Manager) RetryOnlineDisk(ctx context.Context, runID, diskUUID string) error {
	m.mu.RLock()
	ar, ok := m.activeRuns[runID]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("下载批次未在运行中: %s", runID)
	}
	ar.mu.Lock()
	w, exists := ar.workers[diskUUID]
	ar.mu.Unlock()
	if !exists {
		return fmt.Errorf("批次未绑定该磁盘: %s", diskUUID)
	}
	w.TriggerRetryOnline()
	return nil
}

// PauseDisk 手动暂停运行中批次里的指定磁盘，保留其待下队列且不影响其他磁盘继续下载。
func (m *Manager) PauseDisk(ctx context.Context, runID, diskUUID string) error {
	m.mu.RLock()
	ar, ok := m.activeRuns[runID]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("下载批次未在运行中: %s", runID)
	}
	ar.mu.Lock()
	w, exists := ar.workers[diskUUID]
	ar.mu.Unlock()
	if !exists {
		return fmt.Errorf("批次未绑定该磁盘: %s", diskUUID)
	}
	return w.Pause()
}

// ResumeDisk 恢复运行中批次里已手动暂停的指定磁盘继续下载。
func (m *Manager) ResumeDisk(ctx context.Context, runID, diskUUID string) error {
	m.mu.RLock()
	ar, ok := m.activeRuns[runID]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("下载批次未在运行中: %s", runID)
	}
	ar.mu.Lock()
	w, exists := ar.workers[diskUUID]
	ar.mu.Unlock()
	if !exists {
		return fmt.Errorf("批次未绑定该磁盘: %s", diskUUID)
	}
	return w.Resume()
}

// RetryFailedItems 将批次内全部 FAILED 项重置为 PENDING 并自动重新入队或恢复运行。
func (m *Manager) RetryFailedItems(ctx context.Context, runID string) (model.RetryFailedResult, error) {
	items, err := m.store.RequeueFailedItemsWithViews(ctx, runID)
	if err != nil {
		return model.RetryFailedResult{}, err
	}
	cnt := int64(len(items))
	if cnt == 0 {
		return model.RetryFailedResult{RetriedCount: 0}, nil
	}

	m.mu.RLock()
	ar, running := m.activeRuns[runID]
	m.mu.RUnlock()

	if !running {
		if err := m.startRunByID(ctx, runID, false, false, nil); err != nil {
			return model.RetryFailedResult{RetriedCount: cnt}, err
		}
		return model.RetryFailedResult{RetriedCount: cnt}, nil
	}

	// 运行中批次：同步扣减内存失败计数，将健康盘归属项直接重新入队；非在线盘项仅在已绑定健康盘内尝试改派（不自动拉入未选盘）
	addClampedAtomic(&ar.failedItems, -cnt)

	var needReassign []model.DownloadRunItemView
	requeuedOnline := 0

	ar.mu.Lock()
	for _, it := range items {
		if it.AssignedDiskUUID != "" {
			if w, exists := ar.workers[it.AssignedDiskUUID]; exists {
				st, _, _, _ := w.StateSnapshot()
				if st == model.DiskStateOnline || st == model.DiskStatePaused {
					w.RequeueLocal(it)
					requeuedOnline++
					continue
				}
				w.DecrementAssigned(1, it.ExpectedBytes)
			}
		}
		it.AssignedDiskUUID = ""
		needReassign = append(needReassign, it)
	}
	if requeuedOnline > 0 && ar.status == model.RunStatusPausedWaitDisk && ar.unassignedTotalLocked() == 0 && len(needReassign) == 0 {
		ar.status = model.RunStatusRunning
		ar.lastError = ""
	}
	nextStatus := ar.status
	nextErr := ar.lastError
	ar.mu.Unlock()

	if len(needReassign) > 0 {
		ar.reassignItemsFromDisk(ctx, "", needReassign, "重试失败项重分配")
	} else {
		_ = m.store.SyncDownloadRunStats(ctx, runID, nextStatus, nextErr, false)
	}
	return model.RetryFailedResult{RetriedCount: cnt}, nil
}

// ActiveRunsTelemetry 采样全部活跃下载批次实时遥测（供 TelemetryHub 每 500ms 广播）。
func (m *Manager) ActiveRunsTelemetry() []model.ActiveRunTelemetry {
	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for _, r := range m.activeRuns {
		runs = append(runs, r)
	}
	m.mu.RUnlock()

	sort.Slice(runs, func(i, j int) bool {
		return runs[i].startedAt.After(runs[j].startedAt)
	})

	out := make([]model.ActiveRunTelemetry, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.sampleTelemetry())
	}
	return out
}

// InFlightSummary 返回当前全部活跃下载批次的批次数、正在传输中的在途 Episode 条数与活跃写入文件路数。
func (m *Manager) InFlightSummary() (activeRuns int, inFlightItems int, activeFiles int) {
	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for _, r := range m.activeRuns {
		runs = append(runs, r)
	}
	m.mu.RUnlock()

	activeRuns = len(runs)
	for _, r := range runs {
		r.mu.Lock()
		workers := make([]*DiskWorker, 0, len(r.workers))
		for _, w := range r.workers {
			if w != nil {
				workers = append(workers, w)
			}
		}
		r.mu.Unlock()
		for _, w := range workers {
			inFlightItems += w.InFlightCount()
			activeFiles += int(w.activeFiles.Load())
		}
	}
	return activeRuns, inFlightItems, activeFiles
}

// Shutdown 立即暂停所有运行中的下载批次并刷新 SQLite 统计（向后兼容接口）。
func (m *Manager) Shutdown() {
	m.ShutdownWithOptions(ShutdownOptions{DrainInFlight: false})
}

// ShutdownWithOptions 有序关闭全部运行中的下载批次：
//   - DrainInFlight=true 时保持 activeRuns 可见以便 SSE 持续推送收尾进度，先停派新任务并等待在途 Episode 落盘提交；
//   - 若达到 DrainTimeout 或 AbortCh 被关闭，自动降级为立即取消剩余在途传输并清理 .staging；
//   - 全部收拢后导出增量随盘清单，并将未自然完结的批次统一持久化为 PAUSED。
func (m *Manager) ShutdownWithOptions(opts ShutdownOptions) {
	m.shuttingDown.Store(true)

	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for _, r := range m.activeRuns {
		runs = append(runs, r)
	}
	m.mu.RUnlock()

	if len(runs) == 0 {
		return
	}

	// 先将所有 worker 切入 Drain，阻止任何新 Episode 派发与预列举
	for _, r := range runs {
		r.beginDrain()
	}

	allDone := make(chan struct{})
	go func() {
		for _, r := range runs {
			r.wg.Wait()
		}
		close(allDone)
	}()

	forcedAbort := false
	if !opts.DrainInFlight {
		forcedAbort = true
		for _, r := range runs {
			if r.cancelFunc != nil {
				r.cancelFunc()
			}
		}
		<-allDone
	} else {
		timeout := opts.DrainTimeout
		if timeout <= 0 {
			timeout = 180 * time.Second
		}
		timer := time.NewTimer(timeout)
		defer timer.Stop()

		select {
		case <-allDone:
			log.Printf("安全退出收尾完成：所有在途 Episode 已落盘提交。")
		case <-opts.AbortCh:
			forcedAbort = true
			log.Printf("安全退出收尾被人工/信号中断，立即取消剩余在途传输并清理 .staging...")
			for _, r := range runs {
				if r.cancelFunc != nil {
					r.cancelFunc()
				}
			}
			<-allDone
		case <-timer.C:
			forcedAbort = true
			log.Printf("安全退出等待在途落盘超过 %v，自动转为强制中止并清理 .staging...", timeout)
			for _, r := range runs {
				if r.cancelFunc != nil {
					r.cancelFunc()
				}
			}
			<-allDone
		}
	}

	// 所有协程已彻底收拢：从活跃表摘除、导出增量随盘清单、并刷新未完结批次状态至 SQLite
	m.mu.Lock()
	for _, r := range runs {
		delete(m.activeRuns, r.runID)
	}
	m.mu.Unlock()

	pauseReason := "服务安全退出已等待在途落盘后暂停，重启后可无缝恢复"
	if forcedAbort {
		pauseReason = "服务优雅停机已暂停，重启后可恢复"
	}
	for _, r := range runs {
		r.exportAllDiskCSVs(context.Background())
		r.mu.Lock()
		curStatus := r.status
		r.mu.Unlock()
		if curStatus == model.RunStatusCompleted || curStatus == model.RunStatusPartialFailed || curStatus == model.RunStatusCancelled {
			continue
		}
		_ = m.store.SyncDownloadRunStats(context.Background(), r.runID, model.RunStatusPaused, pauseReason, false)
	}
}

func (m *Manager) buildCandidateDisks(ctx context.Context, diskUUIDs []string, overrideReserve int64) ([]scheduler.CandidateDisk, error) {
	if len(diskUUIDs) == 0 {
		return nil, fmt.Errorf("请至少选择一块在线 SSD")
	}
	views, err := m.diskMgr.ListRegisteredDisks(ctx)
	if err != nil {
		return nil, err
	}
	viewMap := make(map[string]model.RegisteredDiskView, len(views))
	for _, v := range views {
		viewMap[v.DiskUUID] = v
	}

	candidates := make([]scheduler.CandidateDisk, 0, len(diskUUIDs))
	seen := make(map[string]struct{})
	for idx, du := range diskUUIDs {
		if _, dup := seen[du]; dup {
			continue
		}
		seen[du] = struct{}{}
		v, ok := viewMap[du]
		if !ok {
			return nil, fmt.Errorf("未找到已注册磁盘: %s", du)
		}
		if !v.Online || !v.Enabled {
			return nil, fmt.Errorf("磁盘 %s (%s) 未启用或离线: %s", v.Label, v.MountPoint, v.OfflineReason)
		}
		reserve := v.ReserveBytes
		if overrideReserve > 0 {
			reserve = overrideReserve
		}
		usable := v.FreeBytes - reserve
		if usable < 0 {
			usable = 0
		}
		candidates = append(candidates, scheduler.CandidateDisk{
			DiskUUID:      v.DiskUUID,
			Label:         v.Label,
			MountPoint:    v.MountPoint,
			DataRoot:      v.DataRoot,
			FreeBytes:     v.FreeBytes,
			ReserveBytes:  reserve,
			UsableBytes:   usable,
			PriorityOrder: idx,
		})
	}
	return candidates, nil
}

// startRunByID 启动指定批次（采用按盘计数 + 分页流式拉取，避免启动瞬间将 15 万+ 明细全量载入内存）。
// allowAutoAttach 为 false 时严格仅使用该批次已绑定的磁盘；freshCreated 为 true 时跳过无变更的冗余全表汇总。
func (m *Manager) startRunByID(ctx context.Context, runID string, allowAutoAttach bool, freshCreated bool, initialDiskGroups map[string][]string) error {
	detail, err := m.store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		return err
	}
	if !freshCreated {
		if err := m.store.ResetRunDownloadingToPending(ctx, runID); err != nil {
			return err
		}
	}
	pendingStatsByDisk, err := m.store.GetRunPendingStatsByDisk(ctx, runID)
	if err != nil {
		return err
	}
	// 暂停/重启恢复时从 SQLite 一次性预热每块盘已承接的 task_group，确保后续加盘或改派能识别历史同任务亲和
	if initialDiskGroups == nil {
		if preheated, gErr := m.store.GetRunTaskGroupsByDisk(ctx, runID); gErr == nil {
			initialDiskGroups = preheated
		}
	}

	// 读取最新磁盘在线视图（支持换盘后新增可用盘）
	regViews, _ := m.diskMgr.ListRegisteredDisks(ctx)
	regMap := make(map[string]model.RegisteredDiskView, len(regViews))
	for _, rv := range regViews {
		regMap[rv.DiskUUID] = rv
	}

	runCtx, cancel := context.WithCancel(context.Background())
	ar := &activeRun{
		mgr:               m,
		runID:             detail.Run.RunID,
		runName:           detail.Run.RunName,
		disconnectWaitSec: detail.Run.DisconnectWaitSec,
		totalItems:        detail.Run.TotalItems,
		expectedBytes:     detail.Run.ExpectedBytes,
		sessionStartBytes: detail.Run.DownloadedBytes,
		startedAt:         time.Now(),
		status:            model.RunStatusRunning,
		workers:           make(map[string]*DiskWorker),
		workerOrder:       make([]string, 0, len(detail.Disks)),
		unassignedQueue:   make([]model.DownloadRunItemView, 0),
		runCtx:            runCtx,
		cancelFunc:        cancel,
	}
	ar.completedItems.Store(detail.Run.CompletedItems)
	ar.skippedEmptyItems.Store(detail.Run.SkippedEmptyItems)
	ar.failedItems.Store(detail.Run.FailedItems)
	ar.downloadedBytes.Store(detail.Run.DownloadedBytes)

	unassignedDBCount := pendingStatsByDisk[""].Count
	unassignedDBBytes := pendingStatsByDisk[""].ExpectedBytes
	tuning := m.runtimeCfg.Get().DownloadTuning
	knownDisks := make(map[string]struct{}, len(detail.Disks))
	relocatedAny := false

	for _, d := range detail.Disks {
		knownDisks[d.DiskUUID] = struct{}{}
		reserve := tuning.DefaultReserveBytes
		conc := tuning.DefaultDiskConcurrency
		benchSpeed := 0.0
		online := false
		diskPendingStat := pendingStatsByDisk[d.DiskUUID]
		diskPending := diskPendingStat.Count
		if rv, ok := regMap[d.DiskUUID]; ok {
			reserve = rv.ReserveBytes
			conc = rv.MaxConcurrency
			benchSpeed = rv.LastSpeedMBps
			if rv.Online && rv.Enabled {
				prevMount, prevRoot, prevState := d.MountPoint, d.DataRoot, d.RuntimeState
				d.MountPoint = rv.MountPoint
				d.DataRoot = rv.DataRoot
				// 已被移出或离线且名下无待下项的盘（OFFLINE && diskPending==0）在暂停/重启恢复时保持 OFFLINE，
				// 防止误拉后移出并保留已完成记录的盘在重启后自动复活重新吃任务。
				if d.RuntimeState != model.DiskStatePaused && !(d.RuntimeState == model.DiskStateOffline && diskPending == 0) {
					d.RuntimeState = model.DiskStateOnline
				}
				// 暂停期间发生盘符/挂载点漂移或离线盘重新上线时，立即将最新路径与状态回写 DB，保证前端与重启一致
				if d.MountPoint != prevMount || d.DataRoot != prevRoot || d.RuntimeState != prevState {
					_ = m.store.UpdateDownloadRunDiskState(ctx, runID, d.DiskUUID, d.MountPoint, d.DataRoot, d.RuntimeState)
				}
				online = d.RuntimeState != model.DiskStateOffline
			} else {
				d.RuntimeState = model.DiskStateOffline
			}
		} else {
			d.RuntimeState = model.DiskStateOffline
		}

		if !online {
			// 原绑定盘离线或停用：在 SQLite 内部一次性将其名下 PENDING 项置为未分配，避免卡死在 OFFLINE worker 且不占用大量内存
			_ = m.store.UpdateDownloadRunDiskState(ctx, runID, d.DiskUUID, d.MountPoint, d.DataRoot, model.DiskStateOffline)
			if diskPending > 0 {
				moved, uErr := m.store.UnassignDiskPendingItems(ctx, runID, d.DiskUUID)
				if uErr == nil {
					unassignedDBCount += moved
					unassignedDBBytes += diskPendingStat.ExpectedBytes
					relocatedAny = true
				}
				if d.AssignedItems >= diskPending {
					d.AssignedItems -= diskPending
				} else {
					d.AssignedItems = 0
				}
				// 按预估字节口径扣减已退回项的 expected_bytes，避免混用 actual written_bytes 导致总预估大小对账偏差
				if d.AssignedBytes >= diskPendingStat.ExpectedBytes {
					d.AssignedBytes -= diskPendingStat.ExpectedBytes
				} else {
					d.AssignedBytes = 0
				}
				diskPending = 0
			}
		}

		if online && m.diskMgr != nil {
			// 启动工作器前双重兜底幂等确保目标盘挂载与块层写入参数已优化
			m.diskMgr.EnsureMountWriteOptimized(d.MountPoint)
		}

		w := NewDiskWorker(ar, d, reserve, conc, nil)
		w.SetBenchmarkSpeed(benchSpeed)
		w.SetInitialDBPending(diskPending)
		if initialDiskGroups != nil {
			w.AddTaskGroups(initialDiskGroups[d.DiskUUID]...)
		}
		ar.workers[d.DiskUUID] = w
		ar.workerOrder = append(ar.workerOrder, d.DiskUUID)
	}
	ar.workerCount.Store(int32(len(ar.workerOrder)))

	// 处理归属到未知盘 UUID 的孤儿待执行项
	for du, st := range pendingStatsByDisk {
		if du == "" || st.Count <= 0 {
			continue
		}
		if _, exists := knownDisks[du]; exists {
			continue
		}
		if moved, uErr := m.store.UnassignDiskPendingItems(ctx, runID, du); uErr == nil {
			unassignedDBCount += moved
			unassignedDBBytes += st.ExpectedBytes
			relocatedAny = true
		}
	}
	ar.unassignedDBCount = unassignedDBCount
	ar.unassignedDBBytes = unassignedDBBytes

	// 并发防重：若同时有另一个恢复请求已启动该批次，则取消本地构造对象并按开关决定是否热重分配
	m.mu.Lock()
	if _, exists := m.activeRuns[runID]; exists {
		m.mu.Unlock()
		cancel()
		if allowAutoAttach {
			return m.attachNewDisksAndReassign(ctx, runID, nil, false)
		}
		return nil
	}
	m.activeRuns[runID] = ar
	activeIDs := make(map[string]struct{}, len(m.activeRuns))
	for id := range m.activeRuns {
		activeIDs[id] = struct{}{}
	}
	m.mu.Unlock()

	// 批次启动前自动清理各在线盘 .staging 下非当前活跃批次的历史孤儿暂存目录，防止旧残片占用空间导致误报 FULL
	for _, du := range ar.workerOrder {
		if w := ar.workers[du]; w != nil {
			st, _, dr, _ := w.StateSnapshot()
			if st == model.DiskStateOnline && dr != "" {
				_, _ = cleanupOrphanStagingDirs(dr, activeIDs)
			}
		}
	}

	if unassignedDBCount > 0 {
		if allowAutoAttach {
			_ = m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusRunning, "", false)
			_ = m.attachNewDisksAndReassign(ctx, runID, nil, false)
		} else {
			// 不自动拉入未选盘，也不对已排满的所选盘强行重分配；保持已选盘正常工作、未分配项挂起等待显式换盘重分配
			waitMsg := fmt.Sprintf("尚有 %d 条记录未分配挂起，已仅按当前已选在线盘启动；如需接入新盘请点击「恢复并重分配」勾选目标盘", unassignedDBCount)
			ar.mu.Lock()
			ar.status = model.RunStatusPausedWaitDisk
			ar.lastError = waitMsg
			ar.mu.Unlock()
			_ = m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusPausedWaitDisk, waitMsg, false)
		}
	} else if !freshCreated || relocatedAny {
		_ = m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusRunning, "", false)
	}

	ar.startAllWorkers()
	ar.checkCompletion(ctx)
	return nil
}

// IsRunActive 返回指定下载批次当前是否正在内存中活跃运行。
func (m *Manager) IsRunActive(runID string) bool {
	m.mu.RLock()
	_, ok := m.activeRuns[runID]
	m.mu.RUnlock()
	return ok
}

// ApplyTuningUpdate 将最新的全局下载调优参数实时热更新到所有运行中的下载批次，无需暂停或重启。
func (m *Manager) ApplyTuningUpdate(tuning model.DownloadTuningConfig) {
	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for _, ar := range m.activeRuns {
		runs = append(runs, ar)
	}
	m.mu.RUnlock()

	for _, ar := range runs {
		ar.mu.Lock()
		workers := make([]*DiskWorker, 0, len(ar.workers))
		for _, w := range ar.workers {
			workers = append(workers, w)
		}
		ar.mu.Unlock()
		for _, w := range workers {
			w.ApplyTuning(tuning)
		}
	}
}

// ApplyDiskConfigUpdate 将单盘备注名、并发流数与预留空间热更新到所有运行中的下载批次，立即生效无需暂停。
func (m *Manager) ApplyDiskConfigUpdate(diskUUID, label string, maxConcurrency int, reserveBytes int64) {
	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for _, ar := range m.activeRuns {
		runs = append(runs, ar)
	}
	m.mu.RUnlock()

	for _, ar := range runs {
		ar.mu.Lock()
		w, ok := ar.workers[diskUUID]
		ar.mu.Unlock()
		if ok && w != nil {
			w.ApplyDiskConfig(label, maxConcurrency, reserveBytes)
		}
	}
}

// ApplyDiskLabelUpdate 将磁盘最新备注名热更新到所有运行中的下载批次，避免重启自动同步后仍显示旧名。
func (m *Manager) ApplyDiskLabelUpdate(diskUUID, label string) {
	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for _, ar := range m.activeRuns {
		runs = append(runs, ar)
	}
	m.mu.RUnlock()

	for _, ar := range runs {
		ar.mu.Lock()
		w, ok := ar.workers[diskUUID]
		ar.mu.Unlock()
		if ok && w != nil {
			w.ApplyLabel(label)
		}
	}
}

func (m *Manager) attachNewDisksAndReassign(ctx context.Context, runID string, selectedDiskUUIDs []string, rebalanceOversubscribed bool) error {
	m.mu.RLock()
	ar, ok := m.activeRuns[runID]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("批次未处于活跃状态: %s", runID)
	}

	regViews, err := m.diskMgr.ListRegisteredDisks(ctx)
	if err != nil {
		return err
	}

	// 构建本次允许接入/激活的候选盘列表：
	//   - selectedDiskUUIDs != nil：严格按前端显式勾选顺序校验并仅处理所选盘，绝不误拉其他并发批次的盘；
	//   - selectedDiskUUIDs == nil：兼容旧调用，自动扫描所有在线且已启用磁盘。
	var candidateViews []model.RegisteredDiskView
	strictSelection := selectedDiskUUIDs != nil
	if strictSelection {
		regMap := make(map[string]model.RegisteredDiskView, len(regViews))
		for _, rv := range regViews {
			regMap[rv.DiskUUID] = rv
		}
		seen := make(map[string]struct{}, len(selectedDiskUUIDs))
		for _, rawID := range selectedDiskUUIDs {
			du := strings.TrimSpace(rawID)
			if du == "" {
				continue
			}
			if _, dup := seen[du]; dup {
				continue
			}
			seen[du] = struct{}{}
			rv, exists := regMap[du]
			if !exists {
				return fmt.Errorf("所选磁盘不存在或已从台账移除: %s", du)
			}
			if !rv.Enabled {
				return fmt.Errorf("所选磁盘「%s」当前已停用，请先在磁盘管理中启用后再选用", rv.Label)
			}
			if !rv.Online {
				return fmt.Errorf("所选磁盘「%s」当前离线，无法加入本批次", rv.Label)
			}
			candidateViews = append(candidateViews, rv)
		}
	} else {
		for _, rv := range regViews {
			if rv.Enabled && rv.Online {
				candidateViews = append(candidateViews, rv)
			}
		}
	}

	ar.mu.Lock()
	// 仅在非显式加盘且非整理超配且无待分配项时直接返回；允许 RUNNING 状态下提前绑定新盘或整理超配队列
	if !rebalanceOversubscribed && !(strictSelection && len(candidateViews) > 0) &&
		ar.status != model.RunStatusPausedWaitDisk && ar.unassignedTotalLocked() == 0 {
		ar.mu.Unlock()
		return nil
	}
	// 1. 收集需同步恢复的离线/掉盘/暂停 worker，以及绑定新选在线盘
	var newlyAdded []*DiskWorker
	var toReconnect []*DiskWorker
	var toResume []*DiskWorker
	for _, rv := range candidateViews {
		if w, exists := ar.workers[rv.DiskUUID]; exists {
			st, _, _, _ := w.StateSnapshot()
			if st == model.DiskStatePaused && strictSelection {
				toResume = append(toResume, w)
			} else if st != model.DiskStateOnline && st != model.DiskStatePaused {
				toReconnect = append(toReconnect, w)
			}
			continue
		}
		// 将新发现/显式勾选的在线盘绑定到当前批次
		newDisk := model.DownloadRunDisk{
			RunID:         runID,
			DiskUUID:      rv.DiskUUID,
			Label:         rv.Label,
			MountPoint:    rv.MountPoint,
			DataRoot:      rv.DataRoot,
			PriorityOrder: len(ar.workerOrder),
			RuntimeState:  model.DiskStateOnline,
		}
		_ = m.store.UpsertDownloadRunDisk(ctx, newDisk)
		if m.diskMgr != nil {
			m.diskMgr.EnsureMountWriteOptimized(newDisk.MountPoint)
		}
		w := NewDiskWorker(ar, newDisk, rv.ReserveBytes, rv.MaxConcurrency, nil)
		w.SetBenchmarkSpeed(rv.LastSpeedMBps)
		ar.workers[rv.DiskUUID] = w
		ar.workerOrder = append(ar.workerOrder, rv.DiskUUID)
		ar.workerCount.Store(int32(len(ar.workerOrder)))
		newlyAdded = append(newlyAdded, w)
	}

	pending := make([]model.DownloadRunItemView, len(ar.unassignedQueue))
	copy(pending, ar.unassignedQueue)
	ar.unassignedQueue = ar.unassignedQueue[:0]
	hasDBUnassigned := ar.unassignedDBCount > 0
	ar.unassignedDBCount = 0
	ar.unassignedDBBytes = 0
	existingWorkers := make([]*DiskWorker, 0, len(ar.workerOrder))
	for _, du := range ar.workerOrder {
		if w := ar.workers[du]; w != nil {
			existingWorkers = append(existingWorkers, w)
		}
	}
	ar.mu.Unlock()

	// 先同步唤醒已重插/显式选中的原盘，确保后续 reassignItemsFromDisk 立刻将其识别为 ONLINE 参与分盘
	for _, w := range toResume {
		_ = w.Resume()
	}
	for _, w := range toReconnect {
		_ = w.ReconnectNow(ctx)
	}
	for _, w := range newlyAdded {
		ar.startWorker(w)
	}

	seen := make(map[int64]struct{}, len(pending))
	for _, it := range pending {
		seen[it.ID] = struct{}{}
	}

	if hasDBUnassigned {
		var cursorID int64
		for {
			page, pErr := m.store.FetchUnassignedPendingItemsPage(ctx, runID, cursorID, diskQueuePageSize)
			if pErr != nil || len(page) == 0 {
				break
			}
			for _, it := range page {
				if it.ID > cursorID {
					cursorID = it.ID
				}
				if _, dup := seen[it.ID]; dup {
					continue
				}
				seen[it.ID] = struct{}{}
				pending = append(pending, it)
			}
			if len(page) < diskQueuePageSize {
				break
			}
		}
	}

	// 按各在线盘真实剩余空间无损修剪尾部超配的 PENDING 队列，统一汇入待分配池重算（不中断在途下载）
	if rebalanceOversubscribed {
		for _, w := range existingWorkers {
			st, mp, _, _ := w.StateSnapshot()
			if st != model.DiskStateOnline || strings.TrimSpace(mp) == "" {
				continue
			}
			if err := w.VerifyMountAndIdentity(); err != nil {
				w.MarkOffline(fmt.Sprintf("挂载校验失败，检测到原盘已卸载或同挂载点已换新盘: %v", err))
				continue
			}
			sp, sErr := disk.GetDiskSpace(mp)
			if sErr != nil {
				continue
			}
			usable := sp.FreeBytes - w.ReserveBytes()
			if usable < 0 {
				usable = 0
			}
			trimmed := w.TrimExcessPendingItems(ctx, usable)
			for _, it := range trimmed {
				if _, dup := seen[it.ID]; dup {
					continue
				}
				seen[it.ID] = struct{}{}
				pending = append(pending, it)
			}
		}
	}

	if len(pending) > 0 {
		reassignReason := "换盘恢复重分配"
		if rebalanceOversubscribed {
			reassignReason = "整理超配待下队列并重分配"
		}
		ar.reassignItemsFromDisk(ctx, "", pending, reassignReason)
	} else {
		ar.checkCompletion(ctx)
	}
	return nil
}

// startWorker 幂等启动单个 DiskWorker 协程，避免同一盘重复启动双事件循环。
func (ar *activeRun) startWorker(w *DiskWorker) {
	if w == nil || !w.TryMarkStarted() {
		return
	}
	wCtx, wCancel := context.WithCancel(ar.runCtx)
	w.initLifecycle(wCancel)
	ar.wg.Add(1)
	go func(worker *DiskWorker) {
		defer ar.wg.Done()
		defer worker.markStopped()
		worker.Run(wCtx)
	}(w)
}

// startAllWorkers 幂等启动当前批次已挂载的全部 DiskWorker 协程。
func (ar *activeRun) startAllWorkers() {
	ar.mu.Lock()
	workers := make([]*DiskWorker, 0, len(ar.workerOrder))
	for _, du := range ar.workerOrder {
		if w, ok := ar.workers[du]; ok {
			workers = append(workers, w)
		}
	}
	ar.mu.Unlock()

	for _, w := range workers {
		ar.startWorker(w)
	}
}

func (ar *activeRun) beginDrain() {
	ar.mu.Lock()
	workers := make([]*DiskWorker, 0, len(ar.workerOrder))
	for _, du := range ar.workerOrder {
		if w, ok := ar.workers[du]; ok && w != nil {
			workers = append(workers, w)
		}
	}
	ar.mu.Unlock()
	for _, w := range workers {
		w.BeginDrain()
	}
}

func (ar *activeRun) stopWorkers() {
	if ar.cancelFunc != nil {
		ar.cancelFunc()
	}
	ar.wg.Wait()
	// 所有在途下载协程收拢后，为存在新完成项的在线/满盘/暂停盘统一原子导出随盘交付清单
	ar.exportAllDiskCSVs(context.Background())
}

// exportAllDiskCSVs 为当前批次中所有存在增量完成记录的磁盘一次性原子导出 manifest_<run_id>.csv。
func (ar *activeRun) exportAllDiskCSVs(ctx context.Context) {
	ar.mu.Lock()
	workers := make([]*DiskWorker, 0, len(ar.workerOrder))
	for _, du := range ar.workerOrder {
		if w, ok := ar.workers[du]; ok {
			workers = append(workers, w)
		}
	}
	ar.mu.Unlock()

	for _, w := range workers {
		_ = w.ExportManifestCSV(ctx, false)
	}
}

// cleanupAllDiskStagingDirs 批次结束后清理各可访问绑定盘的 .staging/<run_id> 及空 .staging 根目录。
func (ar *activeRun) cleanupAllDiskStagingDirs() {
	ar.mu.Lock()
	workers := make([]*DiskWorker, 0, len(ar.workerOrder))
	for _, du := range ar.workerOrder {
		if w, ok := ar.workers[du]; ok {
			workers = append(workers, w)
		}
	}
	ar.mu.Unlock()

	for _, w := range workers {
		w.CleanupRunStagingDir()
	}
}

// reassignItemsFromDisk 将掉线盘、满盘或人工移出盘的未完成项按亲和性与剩余空间改派到其他健康盘；无盘可用时挂起 PAUSED_WAIT_DISK。
func (ar *activeRun) reassignItemsFromDisk(ctx context.Context, fromDiskUUID string, items []model.DownloadRunItemView, reason string) model.ReassignResult {
	if len(items) == 0 {
		ar.checkCompletion(ctx)
		ar.mu.Lock()
		res := model.ReassignResult{
			ReassignedCount: 0,
			UnassignedCount: ar.unassignedTotalLocked(),
			RunStatus:       ar.status,
		}
		ar.mu.Unlock()
		return res
	}

	// 统计本次待改派条目若在 DB 中仍归属某盘时的预估字节，避免扣除盘上既有待下队列时重复扣减
	incomingBytesByDisk := make(map[string]int64)
	for _, it := range items {
		if it.AssignedDiskUUID != "" && it.ExpectedBytes > 0 {
			incomingBytesByDisk[it.AssignedDiskUUID] += it.ExpectedBytes
		}
	}
	var dbPendingStats map[string]sqlite.DiskPendingStats
	if ar.mgr != nil && ar.mgr.store != nil {
		dbPendingStats, _ = ar.mgr.store.GetRunActivePendingStatsByDisk(ctx, ar.runID)
	}

	ar.mu.Lock()
	// 构建当前所有 ONLINE 盘的实时可用容量快照（严格扣除该盘已排队但尚未写入的待下预估字节，防止容量超卖）
	quotas := make([]scheduler.RuntimeDiskQuota, 0, len(ar.workerOrder))
	quotaFree := make(map[string]int64)
	for _, du := range ar.workerOrder {
		if du == fromDiskUUID {
			continue
		}
		w := ar.workers[du]
		st, mp, _, _ := w.StateSnapshot()
		if st != model.DiskStateOnline {
			continue
		}
		// 重分配前校验挂载设备号完整性与身份文件，识别原盘已卸载或同挂载点已换新盘的旧 worker 并自动置为 OFFLINE
		if err := w.VerifyMountAndIdentity(); err != nil {
			w.MarkOffline(fmt.Sprintf("挂载校验失败，检测到原盘已卸载或同挂载点已换新盘: %v", err))
			continue
		}
		sp, err := disk.GetDiskSpace(mp)
		if err != nil {
			continue
		}
		reservedPending := dbPendingStats[du].ExpectedBytes - incomingBytesByDisk[du]
		if reservedPending < 0 {
			reservedPending = 0
		}
		if memPending := w.InMemoryPendingBytes(); memPending > reservedPending {
			reservedPending = memPending
		}
		usable := sp.FreeBytes - w.ReserveBytes() - reservedPending
		if usable < 0 {
			usable = 0
		}
		quotaFree[du] = usable
		quotas = append(quotas, scheduler.RuntimeDiskQuota{
			DiskUUID:      du,
			PriorityOrder: w.priority,
			UsableBytes:   usable,
			PendingItems:  w.PendingCount(),
		})
	}

	// 按 task_group 聚合待分配条目（一级策略优先整组落单盘，二级策略组内连续溢出且循环内实时记账亲和，避免多块新盘锯齿打散）
	type reassignGroup struct {
		taskGroup  string
		items      []model.DownloadRunItemView
		totalBytes int64
		minID      int64
		hasAff     bool
	}

	liveDiskGroups := make(map[string]map[string]bool, len(quotas))
	for _, q := range quotas {
		liveDiskGroups[q.DiskUUID] = make(map[string]bool)
	}
	diskHasGroup := func(du, tg string) bool {
		if tg == "" {
			return false
		}
		if liveDiskGroups[du][tg] {
			return true
		}
		if w := ar.workers[du]; w != nil && w.HasTaskGroup(tg) {
			return true
		}
		return false
	}

	groupMap := make(map[string]*reassignGroup)
	groups := make([]*reassignGroup, 0)
	for _, it := range items {
		g, exists := groupMap[it.TaskGroup]
		if !exists {
			g = &reassignGroup{
				taskGroup: it.TaskGroup,
				minID:     it.ID,
			}
			groupMap[it.TaskGroup] = g
			groups = append(groups, g)
		}
		g.items = append(g.items, it)
		if it.ExpectedBytes > 0 {
			g.totalBytes += it.ExpectedBytes
		}
		if it.ID < g.minID {
			g.minID = it.ID
		}
	}
	for _, g := range groups {
		// 组内按主键升序保持原有顺序
		sort.SliceStable(g.items, func(i, j int) bool {
			return g.items[i].ID < g.items[j].ID
		})
		for _, q := range quotas {
			if diskHasGroup(q.DiskUUID, g.taskGroup) {
				g.hasAff = true
				break
			}
		}
	}
	// 优先处理已有在线盘亲和的任务组（避免无亲和的新组抢占原亲和盘余量），同类别按总大小降序（BFD 减少碎片）
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].hasAff != groups[j].hasAff {
			return groups[i].hasAff
		}
		if groups[i].totalBytes != groups[j].totalBytes {
			return groups[i].totalBytes > groups[j].totalBytes
		}
		return groups[i].minID < groups[j].minID
	})

	// 按用户选盘优先级对候选盘排序（用于一级整组落盘时按序装满新盘，与初始规划一致）
	orderedQuotas := make([]int, len(quotas))
	for i := range quotas {
		orderedQuotas[i] = i
	}
	sort.SliceStable(orderedQuotas, func(i, j int) bool {
		return quotas[orderedQuotas[i]].PriorityOrder < quotas[orderedQuotas[j]].PriorityOrder
	})

	var leftover []model.DownloadRunItemView
	dbUpdates := make([]sqlite.RunItemReassignUpdate, 0, len(items))
	perTargetItems := make(map[string][]model.DownloadRunItemView)

	assignOne := func(it model.DownloadRunItemView, targetUUID string) {
		it.AssignedDiskUUID = targetUUID
		it.ReassignCount++
		it.Status = model.ItemStatusPending
		if it.ExpectedBytes > 0 {
			if quotaFree[targetUUID] >= it.ExpectedBytes {
				quotaFree[targetUUID] -= it.ExpectedBytes
			} else {
				quotaFree[targetUUID] = 0
			}
		}
		if it.TaskGroup != "" {
			if liveDiskGroups[targetUUID] == nil {
				liveDiskGroups[targetUUID] = make(map[string]bool)
			}
			liveDiskGroups[targetUUID][it.TaskGroup] = true
		}
		dbUpdates = append(dbUpdates, sqlite.RunItemReassignUpdate{
			ItemID:           it.ID,
			AssignedDiskUUID: targetUUID,
			ReassignCount:    it.ReassignCount,
			ErrorMsg:         "",
		})
		perTargetItems[targetUUID] = append(perTargetItems[targetUUID], it)
	}

	for _, g := range groups {
		// 一级策略：寻找能完整容纳整组的在线盘（优先已有同组亲和且空间最大者，其次按选盘优先级首个能装下整组者）
		var wholeTarget string
		var bestAffFree int64 = -1
		for _, idx := range orderedQuotas {
			du := quotas[idx].DiskUUID
			free := quotaFree[du]
			if free < g.totalBytes {
				continue
			}
			if diskHasGroup(du, g.taskGroup) {
				if free > bestAffFree {
					bestAffFree = free
					wholeTarget = du
				}
			}
		}
		if wholeTarget == "" {
			for _, idx := range orderedQuotas {
				du := quotas[idx].DiskUUID
				if quotaFree[du] >= g.totalBytes {
					wholeTarget = du
					break
				}
			}
		}
		if wholeTarget != "" {
			for _, it := range g.items {
				assignOne(it, wholeTarget)
			}
			continue
		}

		// 二级策略：单盘装不下整组时，组内按序逐条溢出分配并黏性优先填满当前目标盘，
		// 避免同一大组在多块已有亲和盘之间来回锯齿分摊，为后续整组保留更大块连续空余空间。
		var stickyDisk string
		for _, it := range g.items {
			if stickyDisk != "" && stickyDisk != fromDiskUUID && quotaFree[stickyDisk] >= maxInt64Zero(it.ExpectedBytes) {
				assignOne(it, stickyDisk)
				continue
			}
			for i := range quotas {
				du := quotas[i].DiskUUID
				quotas[i].UsableBytes = quotaFree[du]
				quotas[i].HasTaskGroup = diskHasGroup(du, it.TaskGroup)
			}
			targetUUID, ok := scheduler.PickReassignDisk(quotas, fromDiskUUID, it.ExpectedBytes)
			if !ok {
				it.AssignedDiskUUID = ""
				it.Status = model.ItemStatusPending
				leftover = append(leftover, it)
				dbUpdates = append(dbUpdates, sqlite.RunItemReassignUpdate{
					ItemID:           it.ID,
					AssignedDiskUUID: "",
					ReassignCount:    it.ReassignCount,
					ErrorMsg:         reason,
				})
				continue
			}
			stickyDisk = targetUUID
			assignOne(it, targetUUID)
		}
	}

	// 单事务批量持久化改派结果，避免数万条切盘时逐条写事务阻塞
	_ = ar.mgr.store.BatchReassignRunItems(ctx, dbUpdates)

	for targetUUID, list := range perTargetItems {
		w := ar.workers[targetUUID]
		if w == nil || len(list) == 0 {
			continue
		}
		// 同步本轮新落入该盘的全部 task_group 亲和（包含超出内存队列上限走 SQLite 分页续拉的条目）
		if grpSet := liveDiskGroups[targetUUID]; len(grpSet) > 0 {
			newGroups := make([]string, 0, len(grpSet))
			for tg := range grpSet {
				newGroups = append(newGroups, tg)
			}
			w.AddTaskGroups(newGroups...)
		}
		// 内存队列尚有余量时直接入队立即可跑，超出分页上限的部分留给 worker 按游标从 SQLite 续拉
		room := diskQueuePageSize - w.InMemoryQueueLen()
		if room < 0 {
			room = 0
		}
		if room > len(list) {
			room = len(list)
		}
		if room > 0 {
			w.Enqueue(list[:room]...)
		}
		if rest := list[room:]; len(rest) > 0 {
			minID := rest[0].ID
			var restBytes int64
			for _, r := range rest {
				if r.ID < minID {
					minID = r.ID
				}
				if r.ExpectedBytes > 0 {
					restBytes += r.ExpectedBytes
				}
			}
			w.MarkDBHasMore(int64(len(rest)), restBytes, minID)
		}
	}

	if len(leftover) > 0 {
		// 若未分配项较少直接保留在内存，较多则计数由 SQLite 托管避免撑爆内存
		if len(ar.unassignedQueue)+len(leftover) <= diskQueuePageSize {
			ar.unassignedQueue = append(ar.unassignedQueue, leftover...)
		} else {
			ar.unassignedDBCount += int64(len(leftover))
			for _, lf := range leftover {
				if lf.ExpectedBytes > 0 {
					ar.unassignedDBBytes += lf.ExpectedBytes
				}
			}
		}
		totalUnassigned := ar.unassignedTotalLocked()
		ar.status = model.RunStatusPausedWaitDisk
		ar.lastError = fmt.Sprintf("无可用健康/足够容量 SSD，%d 条记录挂起等待插入新盘 (%s)", totalUnassigned, reason)
		_ = ar.mgr.store.SyncDownloadRunStats(ctx, ar.runID, model.RunStatusPausedWaitDisk, ar.lastError, false)
	} else if totalUnassigned := ar.unassignedTotalLocked(); totalUnassigned > 0 {
		ar.status = model.RunStatusPausedWaitDisk
		ar.lastError = fmt.Sprintf("仍有 %d 条记录挂起等待换盘/追加新盘后点击「恢复并重分配」", totalUnassigned)
		_ = ar.mgr.store.SyncDownloadRunStats(ctx, ar.runID, model.RunStatusPausedWaitDisk, ar.lastError, false)
	} else {
		ar.status = model.RunStatusRunning
		ar.lastError = ""
		_ = ar.mgr.store.SyncDownloadRunStats(ctx, ar.runID, model.RunStatusRunning, "", false)
	}
	reassignedCount := int64(len(items) - len(leftover))
	res := model.ReassignResult{
		ReassignedCount: reassignedCount,
		UnassignedCount: ar.unassignedTotalLocked(),
		RunStatus:       ar.status,
	}
	ar.mu.Unlock()
	return res
}

func (ar *activeRun) checkCompletion(ctx context.Context) {
	ar.mu.Lock()
	if ar.unassignedTotalLocked() > 0 {
		ar.mu.Unlock()
		return
	}
	for _, du := range ar.workerOrder {
		w := ar.workers[du]
		st, _, _, _ := w.StateSnapshot()
		if w.HasPendingWork() || st == model.DiskStateWaitingReconnect {
			ar.mu.Unlock()
			return
		}
	}

	finalStatus := model.RunStatusCompleted
	if ar.failedItems.Load() > 0 {
		finalStatus = model.RunStatusPartialFailed
	}
	ar.status = finalStatus
	cancel := ar.cancelFunc
	ar.mu.Unlock()

	// 批次结束收尾：确保所有含已完成条目的目标盘均已原子落盘最新随盘交付清单，并清理本批次 .staging 目录
	ar.exportAllDiskCSVs(context.Background())
	ar.cleanupAllDiskStagingDirs()

	if ar.mgr != nil && ar.mgr.store != nil {
		_ = ar.mgr.store.SyncDownloadRunStats(context.Background(), ar.runID, finalStatus, "", true)
	}
	if ar.mgr != nil {
		ar.mgr.mu.Lock()
		delete(ar.mgr.activeRuns, ar.runID)
		ar.mgr.mu.Unlock()
	}
	if cancel != nil {
		cancel()
	}
}

func (ar *activeRun) sampleTelemetry() model.ActiveRunTelemetry {
	ar.mu.Lock()
	status := ar.status
	unassignedItems := ar.unassignedTotalLocked()
	unassignedBytes := ar.unassignedBytesTotalLocked()
	order := append([]string(nil), ar.workerOrder...)
	workers := make([]*DiskWorker, 0, len(order))
	for _, du := range order {
		workers = append(workers, ar.workers[du])
	}
	ar.mu.Unlock()

	now := time.Now()
	diskTels := make([]model.DiskTelemetry, 0, len(workers))
	var totalSpeed float64
	for _, w := range workers {
		dt := w.SampleTelemetry(now)
		totalSpeed += dt.SpeedMBps
		diskTels = append(diskTels, dt)
	}

	dlBytes := ar.downloadedBytes.Load()
	sessionBytes := dlBytes - ar.sessionStartBytes
	if sessionBytes < 0 {
		sessionBytes = 0
	}
	elapsedSec := now.Sub(ar.startedAt).Seconds()
	var avgSpeed float64
	if elapsedSec >= 1.0 && sessionBytes > 0 {
		avgSpeed = float64(sessionBytes) / (1024.0 * 1024.0) / elapsedSec
	}

	var etaSec int64 = -1
	speedForETA := totalSpeed
	if speedForETA <= 0.1 {
		speedForETA = avgSpeed
	}
	if speedForETA > 0.1 && ar.expectedBytes > dlBytes {
		remMB := float64(ar.expectedBytes-dlBytes) / (1024.0 * 1024.0)
		etaSec = int64(remMB / speedForETA)
	}

	return model.ActiveRunTelemetry{
		RunID:             ar.runID,
		RunName:           ar.runName,
		Status:            status,
		TotalSpeedMBps:    totalSpeed,
		AvgSpeedMBps:      avgSpeed,
		TotalItems:        ar.totalItems,
		CompletedItems:    ar.completedItems.Load(),
		SkippedEmptyItems: ar.skippedEmptyItems.Load(),
		FailedItems:       ar.failedItems.Load(),
		UnassignedItems:   unassignedItems,
		UnassignedBytes:   unassignedBytes,
		ExpectedBytes:     ar.expectedBytes,
		DownloadedBytes:   dlBytes,
		ETASeconds:        etaSec,
		Disks:             diskTels,
	}
}
