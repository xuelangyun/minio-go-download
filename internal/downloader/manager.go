package downloader

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"runtime"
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
	consolidator *consolidateCoordinator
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
		store:        store,
		manifestSvc:  manifestSvc,
		diskMgr:      diskMgr,
		minioClient:  minioClient,
		runtimeCfg:   runtimeCfg,
		activeRuns:   make(map[string]*activeRun),
		consolidator: newConsolidateCoordinator(),
	}
}

// diskInitialTaskGroups 单盘初始预热的亲和任务组列表。
type diskInitialTaskGroups struct {
	diskUUID string   // 磁盘 UUID
	groups   []string // 已分配至该盘的任务组名称列表
}

// diskTaskGroupCacheEntry 单盘任务组分布内存缓存项。
type diskTaskGroupCacheEntry struct {
	diskUUID string                    // 磁盘 UUID
	stats    []model.DiskTaskGroupStat // 该盘各 task_group 汇总统计
}

// freshRunBootstrap 新建批次内存直启快照（跳过刚落库即重查 15 万行明细的冗余开销）。
type freshRunBootstrap struct {
	summary         model.DownloadRunSummary   // 已落库的批次摘要
	disks           []model.DownloadRunDisk    // 已落库的绑定盘列表
	registeredViews []model.RegisteredDiskView // 已扫描的磁盘实时视图
	unassignedItems int64                      // 初始未分配挂起条数
	unassignedBytes int64                      // 初始未分配挂起预估字节
	diskGroups      []diskInitialTaskGroups    // 各盘初始亲和任务组
}

// startRunOptions 启动或恢复下载批次的控制选项。
type startRunOptions struct {
	allowAutoAttach   bool               // 是否允许自动拉入其他未绑定在线盘
	deferStartWorkers bool               // 是否延后启动 worker 协程（用于恢复批次并同步加盘/整理超配）
	freshBootstrap    *freshRunBootstrap // 非 nil 时直接使用新建规划快照初始化内存态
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

	topoMu            sync.Mutex // 串行化批次加盘、移出盘、切盘改派与失败重试拓扑变更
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

	tgCacheMu  sync.Mutex                // 保护各盘任务组分布内存缓存
	tgCacheSeq uint64                    // 当前缓存对应的拓扑版本号
	tgCache    []diskTaskGroupCacheEntry // 按盘缓存的任务组统计

	topoSeq           atomic.Uint64 // 拓扑变更版本号（每次改派/移出/修剪/重试后递增）
	completedItems    atomic.Int64
	skippedEmptyItems atomic.Int64
	failedItems       atomic.Int64
	downloadedBytes   atomic.Int64
	workerCount       atomic.Int32
}

// bumpTopologyVersion 递增拓扑版本号以使批次任务组分布缓存失效。
func (ar *activeRun) bumpTopologyVersion() {
	if ar != nil {
		ar.topoSeq.Add(1)
	}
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

// diskPendingReservation 记录指定磁盘被其他活跃下载批次占用的未落盘预估字节。
type diskPendingReservation struct {
	diskUUID     string // 磁盘 UUID
	pendingBytes int64  // 未落盘预估字节数（PENDING + DOWNLOADING 与内存队列取大值）
}

// FindActiveDownloadRunUsingDisk 判断指定磁盘是否正被除 excludeRunID 外的其他活跃下载批次使用。
func (m *Manager) FindActiveDownloadRunUsingDisk(excludeRunID, diskUUID string) (string, string, bool) {
	if m == nil || diskUUID == "" {
		return "", "", false
	}
	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for id, ar := range m.activeRuns {
		if id != excludeRunID && ar != nil {
			runs = append(runs, ar)
		}
	}
	m.mu.RUnlock()

	for _, ar := range runs {
		ar.mu.Lock()
		w := ar.workers[diskUUID]
		runID := ar.runID
		runName := ar.runName
		ar.mu.Unlock()
		if w == nil {
			continue
		}
		st, _, _, _ := w.StateSnapshot()
		if st != model.DiskStateOffline || w.InFlightCount() > 0 {
			return runID, runName, true
		}
	}
	return "", "", false
}

// collectOtherActivePendingReservations 汇总除 excludeRunID 外所有活跃下载批次在各盘尚未落盘的预估字节。
func (m *Manager) collectOtherActivePendingReservations(ctx context.Context, excludeRunID string) []diskPendingReservation {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	runs := make([]*activeRun, 0, len(m.activeRuns))
	for id, ar := range m.activeRuns {
		if id != excludeRunID && ar != nil {
			runs = append(runs, ar)
		}
	}
	m.mu.RUnlock()
	if len(runs) == 0 {
		return nil
	}

	totals := make(map[string]int64)
	for _, ar := range runs {
		var dbStats map[string]sqlite.DiskPendingStats
		if m.store != nil {
			dbStats, _ = m.store.GetRunActivePendingStatsByDisk(ctx, ar.runID)
		}
		ar.mu.Lock()
		workers := make([]*DiskWorker, 0, len(ar.workerOrder))
		for _, du := range ar.workerOrder {
			if w := ar.workers[du]; w != nil {
				workers = append(workers, w)
			}
		}
		ar.mu.Unlock()

		seenDisk := make(map[string]struct{}, len(workers)+len(dbStats))
		for _, w := range workers {
			seenDisk[w.diskUUID] = struct{}{}
			st, _, _, _ := w.StateSnapshot()
			if st == model.DiskStateOffline && w.InFlightCount() == 0 {
				continue
			}
			reserved := dbStats[w.diskUUID].ExpectedBytes
			if memPending := w.InMemoryPendingBytes(); memPending > reserved {
				reserved = memPending
			}
			if reserved > 0 {
				totals[w.diskUUID] += reserved
			}
		}
		for du, st := range dbStats {
			if du == "" {
				continue
			}
			if _, handled := seenDisk[du]; handled {
				continue
			}
			if st.ExpectedBytes > 0 {
				totals[du] += st.ExpectedBytes
			}
		}
	}
	if len(totals) == 0 {
		return nil
	}
	out := make([]diskPendingReservation, 0, len(totals))
	for du, bytes := range totals {
		out = append(out, diskPendingReservation{diskUUID: du, pendingBytes: bytes})
	}
	return out
}

// applyCandidatePendingReservations 从新建批次候选盘可用额度中扣减其他活跃下载批次已占用的未落盘空间。
func (m *Manager) applyCandidatePendingReservations(ctx context.Context, excludeRunID string, candidates []scheduler.CandidateDisk) {
	reservations := m.collectOtherActivePendingReservations(ctx, excludeRunID)
	if len(reservations) == 0 {
		return
	}
	reservedByDisk := make(map[string]int64, len(reservations))
	for _, r := range reservations {
		reservedByDisk[r.diskUUID] = r.pendingBytes
	}
	for i := range candidates {
		if res := reservedByDisk[candidates[i].DiskUUID]; res > 0 {
			usable := candidates[i].UsableBytes - res
			if usable < 0 {
				usable = 0
			}
			candidates[i].UsableBytes = usable
		}
	}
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

	regViews, err := m.diskMgr.ListRegisteredDisks(ctx)
	if err != nil {
		return model.DownloadRunSummary{}, err
	}
	candidates, err := m.buildCandidateDisksFromViews(regViews, req.DiskUUIDs, 0)
	if err != nil {
		return model.DownloadRunSummary{}, err
	}
	for _, c := range candidates {
		if _, jobRunName, locked := m.FindConsolidationUsingDisk(c.DiskUUID); locked {
			return model.DownloadRunSummary{}, fmt.Errorf("磁盘「%s」正被归类作业「%s」占用（运行中或暂停中），请先完成或取消归类后再发起下载", c.Label, jobRunName)
		}
	}
	m.applyCandidatePendingReservations(ctx, "", candidates)
	planOut, err := scheduler.BuildGroupedAffinityPlan(req.ManifestID, groupStats, candidates, func(taskGroup string) ([]model.ManifestItemLite, error) {
		return m.manifestSvc.GetGroupItemsLite(ctx, req.ManifestID, taskGroup)
	})
	if err != nil {
		return model.DownloadRunSummary{}, err
	}
	if planOut.Preview.UnassignedItems > 0 && !req.AllowPartialStart {
		return model.DownloadRunSummary{}, fmt.Errorf("所选磁盘总可用空间不足，存在 %d 条无法分配的记录（缺口 %d 字节）；请勾选更多盘或确认允许部分启动",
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

	initStatus := model.RunStatusRunning
	initErr := ""
	if planOut.Preview.UnassignedItems > 0 {
		// 部分启动时直接以真实挂起状态落库并返回，确保 API 返回与运行态严格一致
		initStatus = model.RunStatusPausedWaitDisk
		initErr = fmt.Sprintf("尚有 %d 条未分配记录等待换盘或扩容后重分配", planOut.Preview.UnassignedItems)
	}

	now := time.Now().Format(time.RFC3339)
	runSummary := model.DownloadRunSummary{
		RunID:             runID,
		ManifestID:        req.ManifestID,
		ManifestName:      detail.Name,
		RunName:           runName,
		Status:            initStatus,
		DisconnectWaitSec: waitSec,
		TotalItems:        planOut.Preview.TotalItems,
		ExpectedBytes:     planOut.Preview.TotalBytes,
		LastError:         initErr,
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

	initialDiskGroups := make([]diskInitialTaskGroups, 0, len(planOut.Preview.DiskPlans))
	for _, dp := range planOut.Preview.DiskPlans {
		groups := make([]string, 0, len(dp.FullGroups)+len(dp.SplitGroups))
		groups = append(groups, dp.FullGroups...)
		groups = append(groups, dp.SplitGroups...)
		initialDiskGroups = append(initialDiskGroups, diskInitialTaskGroups{
			diskUUID: dp.DiskUUID,
			groups:   groups,
		})
	}

	bootstrap := &freshRunBootstrap{
		summary:         runSummary,
		disks:           runDisks,
		registeredViews: regViews,
		unassignedItems: planOut.Preview.UnassignedItems,
		unassignedBytes: planOut.Preview.UnassignedBytes,
		diskGroups:      initialDiskGroups,
	}
	if err := m.startRunByID(ctx, runID, startRunOptions{freshBootstrap: bootstrap}); err != nil {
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
	needTopoAdjust := req.DiskUUIDs != nil || req.RebalanceOversubscribed
	if err := m.startRunByID(ctx, runID, startRunOptions{
		allowAutoAttach:   false,
		deferStartWorkers: needTopoAdjust,
	}); err != nil {
		return err
	}
	if needTopoAdjust {
		// 先完成加盘、重连与超配修剪重分配，再统一启动所有盘协程避免旧盘抢跑超配项
		return m.attachNewDisksAndReassign(ctx, runID, req.DiskUUIDs, req.RebalanceOversubscribed)
	}
	return nil
}

// RemoveDiskFromRun 无需整批暂停和手动停用磁盘，直接将指定磁盘移出当前批次并改派其未完成项；
// 当 opts.DeleteCompletedData 为 true 时，会先校验磁盘在线/挂载完整，物理删除本批次该盘上已完成的目录与随盘 CSV，
// 再将已完成/空跳过/失败项与未完成项一并重置为 PENDING 改派到其他健康盘（无可用盘时挂起为 PAUSED_WAIT_DISK）。
func (m *Manager) RemoveDiskFromRun(ctx context.Context, runID, diskUUID string, opts model.RemoveDiskRequest) (model.ReassignResult, error) {
	if m.IsRunLockedByConsolidation(runID) {
		return model.ReassignResult{}, fmt.Errorf("该批次正在执行或暂停盘间任务归类，请先完成或取消归类后再移出磁盘")
	}
	m.mu.RLock()
	ar, running := m.activeRuns[runID]
	m.mu.RUnlock()

	if running {
		// 使用拓扑互斥锁串行化移出盘、加盘、切盘改派与失败重试，锁序始终 m.mu -> ar.topoMu -> ar.mu/w.mu
		ar.topoMu.Lock()
		defer ar.topoMu.Unlock()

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
			res = ar.reassignItemsFromDiskLocked(ctx, diskUUID, allToReassign, reason)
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
		ar.bumpTopologyVersion()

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
	if m.IsRunLockedByConsolidation(runID) {
		return fmt.Errorf("该批次正在执行或暂停盘间任务归类，请先完成或取消归类后再取消批次")
	}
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
	if m.IsRunLockedByConsolidation(runID) {
		return fmt.Errorf("该批次正在执行或暂停盘间任务归类，请先完成或取消归类后再删除批次")
	}
	m.mu.RLock()
	_, active := m.activeRuns[runID]
	m.mu.RUnlock()
	if active {
		return fmt.Errorf("下载批次正在运行或等待换盘中，请先取消后再删除")
	}
	return m.store.DeleteDownloadRun(ctx, runID)
}

// ForceFailoverDisk 人工同步中止等待重连或挂起的指定磁盘并将其未完成项改派到其他健康盘。
func (m *Manager) ForceFailoverDisk(ctx context.Context, runID, diskUUID string) (model.ReassignResult, error) {
	m.mu.RLock()
	ar, ok := m.activeRuns[runID]
	m.mu.RUnlock()
	if !ok {
		return model.ReassignResult{}, fmt.Errorf("下载批次未在运行中: %s", runID)
	}

	ar.topoMu.Lock()
	defer ar.topoMu.Unlock()

	ar.mu.Lock()
	w, exists := ar.workers[diskUUID]
	ar.mu.Unlock()
	if !exists || w == nil {
		return model.ReassignResult{}, fmt.Errorf("批次未绑定该磁盘: %s", diskUUID)
	}

	curState, _, _, _ := w.StateSnapshot()
	if curState != model.DiskStateWaitingReconnect && !w.HasPendingWork() {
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

	// 同步排空本盘全部未完成条目并置为 OFFLINE，直接返回精确改派计数
	pending, err := w.EvictPending(ctx, "人工触发立即切盘", false)
	if err != nil {
		return model.ReassignResult{}, err
	}
	res := ar.reassignItemsFromDiskLocked(ctx, diskUUID, pending, "人工触发立即切盘")
	return res, nil
}

// RetryOnlineDisk 人工重插盘后触发立即探测并尝试恢复该盘上线。
func (m *Manager) RetryOnlineDisk(ctx context.Context, runID, diskUUID string) error {
	if _, jobRunName, locked := m.FindConsolidationUsingDisk(diskUUID); locked {
		return fmt.Errorf("该磁盘正被归类作业「%s」占用，请先完成或取消归类后再重连", jobRunName)
	}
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
	if _, jobRunName, locked := m.FindConsolidationUsingDisk(diskUUID); locked {
		return fmt.Errorf("该磁盘正被归类作业「%s」占用，请先完成或取消归类后再恢复写入", jobRunName)
	}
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

// RetryFailedItems 将批次内全部 FAILED 项重置为 PENDING；
// 已暂停批次仅重置为待处理而不误触发整批恢复下载；已完结/部分失败批次自动拉起仅重试该批失败项。
func (m *Manager) RetryFailedItems(ctx context.Context, runID string) (model.RetryFailedResult, error) {
	if m.IsRunLockedByConsolidation(runID) {
		return model.RetryFailedResult{}, fmt.Errorf("该批次正在执行或暂停盘间任务归类，请先完成或取消归类后再重试失败项")
	}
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
		detail, dErr := m.store.GetDownloadRunDetail(ctx, runID)
		if dErr != nil {
			return model.RetryFailedResult{RetriedCount: cnt}, dErr
		}
		// 暂停或等待换盘批次严格保持原暂停状态，绝不因点「重试失败项」误拉起整批下载
		if detail.Run.Status == model.RunStatusPaused || detail.Run.Status == model.RunStatusPausedWaitDisk {
			_ = m.store.SyncDownloadRunStats(ctx, runID, detail.Run.Status, detail.Run.LastError, false)
			return model.RetryFailedResult{
				RetriedCount: cnt,
				RunStatus:    detail.Run.Status,
				AutoStarted:  false,
			}, nil
		}
		if err := m.startRunByID(ctx, runID, startRunOptions{}); err != nil {
			return model.RetryFailedResult{RetriedCount: cnt}, err
		}
		return model.RetryFailedResult{
			RetriedCount: cnt,
			RunStatus:    model.RunStatusRunning,
			AutoStarted:  true,
		}, nil
	}

	ar.topoMu.Lock()
	defer ar.topoMu.Unlock()

	// 以明细表真实聚合值校准失败计数，杜绝缓存或相对扣减偏差导致完成后仍显示失败条数
	if agg, aErr := m.store.GetRunAggregatedCounts(ctx, runID); aErr == nil {
		ar.failedItems.Store(agg.Failed)
	} else {
		addClampedAtomic(&ar.failedItems, -cnt)
	}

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
		ar.reassignItemsFromDiskLocked(ctx, "", needReassign, "重试失败项重分配")
	} else {
		ar.bumpTopologyVersion()
		_ = m.store.SyncDownloadRunStats(ctx, runID, nextStatus, nextErr, false)
	}
	return model.RetryFailedResult{
		RetriedCount: cnt,
		RunStatus:    nextStatus,
		AutoStarted:  true,
	}, nil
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
	m.shutdownConsolidation()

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

// normalizeMountKey 规范化挂载点路径用于重复挂载点冲突检测。
func normalizeMountKey(mp string) string {
	cleaned := filepath.Clean(strings.TrimSpace(mp))
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

func (m *Manager) buildCandidateDisks(ctx context.Context, diskUUIDs []string, overrideReserve int64) ([]scheduler.CandidateDisk, error) {
	if len(diskUUIDs) == 0 {
		return nil, fmt.Errorf("请至少选择一块在线磁盘")
	}
	views, err := m.diskMgr.ListRegisteredDisks(ctx)
	if err != nil {
		return nil, err
	}
	candidates, err := m.buildCandidateDisksFromViews(views, diskUUIDs, overrideReserve)
	if err != nil {
		return nil, err
	}
	m.applyCandidatePendingReservations(ctx, "", candidates)
	return candidates, nil
}

// buildCandidateDisksFromViews 基于已扫描的磁盘视图构建候选列表，拦截重复挂载点以防重复计容。
func (m *Manager) buildCandidateDisksFromViews(views []model.RegisteredDiskView, diskUUIDs []string, overrideReserve int64) ([]scheduler.CandidateDisk, error) {
	if len(diskUUIDs) == 0 {
		return nil, fmt.Errorf("请至少选择一块在线磁盘")
	}
	viewMap := make(map[string]model.RegisteredDiskView, len(views))
	for _, v := range views {
		viewMap[v.DiskUUID] = v
	}

	candidates := make([]scheduler.CandidateDisk, 0, len(diskUUIDs))
	seen := make(map[string]struct{}, len(diskUUIDs))
	seenMounts := make(map[string]string, len(diskUUIDs))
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
		mountKey := normalizeMountKey(v.MountPoint)
		if mountKey != "" {
			if prevLabel, dupMount := seenMounts[mountKey]; dupMount {
				return nil, fmt.Errorf("所选磁盘包含重复挂载点 %s（与 %s 冲突），请勿将同一分区重复加入同一批次", v.MountPoint, prevLabel)
			}
			seenMounts[mountKey] = v.Label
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
func (m *Manager) startRunByID(ctx context.Context, runID string, opts startRunOptions) error {
	if m.IsRunLockedByConsolidation(runID) {
		return fmt.Errorf("该批次正在执行或暂停盘间任务归类，请先完成或取消归类后再启动下载")
	}
	var detail model.DownloadRunDetail
	var pendingStatsByDisk map[string]sqlite.DiskPendingStats
	var regViews []model.RegisteredDiskView
	initialDiskGroups := make(map[string][]string)

	if opts.freshBootstrap != nil {
		// 新建批次直接复用规划快照，跳过刚落库即重扫 15 万行 SQLite 与重复全盘 ScanVolumes
		fb := opts.freshBootstrap
		detail = model.DownloadRunDetail{
			Run:   fb.summary,
			Disks: append([]model.DownloadRunDisk(nil), fb.disks...),
		}
		pendingStatsByDisk = make(map[string]sqlite.DiskPendingStats, len(fb.disks)+1)
		for _, rd := range fb.disks {
			pendingStatsByDisk[rd.DiskUUID] = sqlite.DiskPendingStats{
				Count:         rd.AssignedItems,
				ExpectedBytes: rd.AssignedBytes,
			}
		}
		if fb.unassignedItems > 0 || fb.unassignedBytes > 0 {
			pendingStatsByDisk[""] = sqlite.DiskPendingStats{
				Count:         fb.unassignedItems,
				ExpectedBytes: fb.unassignedBytes,
			}
		}
		regViews = fb.registeredViews
		for _, dg := range fb.diskGroups {
			initialDiskGroups[dg.diskUUID] = dg.groups
		}
	} else {
		var err error
		detail, err = m.store.GetDownloadRunDetail(ctx, runID)
		if err != nil {
			return err
		}
		if err := m.store.ResetRunDownloadingToPending(ctx, runID); err != nil {
			return err
		}
		// 用明细表实时聚合计数覆写批次缓存字段，杜绝重试失败项后仍残留旧 failed_items 计数
		if agg, aErr := m.store.GetRunAggregatedCounts(ctx, runID); aErr == nil {
			detail.Run.CompletedItems = agg.Completed
			detail.Run.SkippedEmptyItems = agg.Skipped
			detail.Run.FailedItems = agg.Failed
			detail.Run.DownloadedBytes = agg.DownloadedBytes
		}
		pendingStatsByDisk, err = m.store.GetRunPendingStatsByDisk(ctx, runID)
		if err != nil {
			return err
		}
		// 暂停/重启恢复时从 SQLite 一次性预热每块盘已承接的 task_group，确保后续加盘或改派能识别历史同任务亲和
		if preheated, gErr := m.store.GetRunTaskGroupsByDisk(ctx, runID); gErr == nil {
			initialDiskGroups = preheated
		}
		// 读取最新磁盘在线视图（支持换盘后新增可用盘）
		regViews, _ = m.diskMgr.ListRegisteredDisks(ctx)
	}

	regMap := make(map[string]model.RegisteredDiskView, len(regViews))
	for _, rv := range regViews {
		regMap[rv.DiskUUID] = rv
	}

	freshCreated := opts.freshBootstrap != nil
	initStatus := model.RunStatusRunning
	initErr := ""
	if detail.Run.Status == model.RunStatusPausedWaitDisk {
		initStatus = model.RunStatusPausedWaitDisk
		initErr = detail.Run.LastError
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
		status:            initStatus,
		lastError:         initErr,
		workers:           make(map[string]*DiskWorker),
		workerOrder:       make([]string, 0, len(detail.Disks)),
		unassignedQueue:   make([]model.DownloadRunItemView, 0),
		runCtx:            runCtx,
		cancelFunc:        cancel,
	}
	ar.topoSeq.Store(1)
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

		if online {
			if _, jobRunName, locked := m.FindConsolidationUsingDisk(d.DiskUUID); locked {
				return fmt.Errorf("磁盘「%s」正被归类作业「%s」占用（运行中或暂停中），请先完成或取消归类后再启动批次", d.Label, jobRunName)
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

	// 并发防重：持 m.mu 二次核验归类磁盘锁（严格锁序 m.mu -> m.consolidator.mu -> job.mu）
	m.mu.Lock()
	if _, exists := m.activeRuns[runID]; exists {
		m.mu.Unlock()
		cancel()
		if opts.allowAutoAttach {
			return m.attachNewDisksAndReassign(ctx, runID, nil, false)
		}
		return nil
	}
	for _, du := range ar.workerOrder {
		w := ar.workers[du]
		if w == nil {
			continue
		}
		st, _, _, _ := w.StateSnapshot()
		if st == model.DiskStateOffline {
			continue
		}
		if _, jobRunName, locked := m.FindConsolidationUsingDisk(du); locked {
			lbl := w.label
			if lbl == "" {
				lbl = du
			}
			m.mu.Unlock()
			cancel()
			return fmt.Errorf("磁盘「%s」正被归类作业「%s」占用（运行中或暂停中），请先完成或取消归类后再启动批次", lbl, jobRunName)
		}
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
		if opts.allowAutoAttach {
			_ = m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusRunning, "", false)
			_ = m.attachNewDisksAndReassign(ctx, runID, nil, false)
		} else {
			// 不自动拉入未选盘，也不对已排满的所选盘强行重分配；保持已选盘正常工作、未分配项挂起等待显式换盘重分配
			waitMsg := fmt.Sprintf("尚有 %d 条记录未分配挂起，已仅按当前已选在线盘启动；如需接入新盘请点击「恢复并重分配」勾选目标盘", unassignedDBCount)
			ar.mu.Lock()
			ar.status = model.RunStatusPausedWaitDisk
			ar.lastError = waitMsg
			ar.mu.Unlock()
			if !freshCreated || relocatedAny {
				_ = m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusPausedWaitDisk, waitMsg, false)
			}
		}
	} else if !freshCreated || relocatedAny {
		_ = m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusRunning, "", false)
	}

	if opts.deferStartWorkers {
		return nil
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

// EnrichActiveRunDetail 用活跃批次内存实时状态与版本化 TaskGroups 缓存覆盖详情，避免重复执行 15 万行 SQLite JOIN 与读到旧进度。
func (m *Manager) EnrichActiveRunDetail(ctx context.Context, detail *model.DownloadRunDetail) bool {
	if detail == nil || detail.Run.RunID == "" {
		return false
	}
	m.mu.RLock()
	ar, ok := m.activeRuns[detail.Run.RunID]
	m.mu.RUnlock()
	if !ok || ar == nil {
		return false
	}

	ar.mu.Lock()
	status := ar.status
	lastErr := ar.lastError
	unassignedItems := ar.unassignedTotalLocked()
	unassignedBytes := ar.unassignedBytesTotalLocked()
	workers := make([]*DiskWorker, 0, len(ar.workerOrder))
	for _, du := range ar.workerOrder {
		if w := ar.workers[du]; w != nil {
			workers = append(workers, w)
		}
	}
	ar.mu.Unlock()

	detail.Run.Status = status
	detail.Run.LastError = lastErr
	detail.Run.CompletedItems = ar.completedItems.Load()
	detail.Run.SkippedEmptyItems = ar.skippedEmptyItems.Load()
	detail.Run.FailedItems = ar.failedItems.Load()
	detail.Run.DownloadedBytes = ar.downloadedBytes.Load()
	detail.UnassignedItems = unassignedItems
	detail.UnassignedBytes = unassignedBytes

	// 按 disk_uuid 合并已持久化盘与刚热加入内存的新盘，并覆盖实时计数
	diskIdx := make(map[string]int, len(detail.Disks))
	for i := range detail.Disks {
		diskIdx[detail.Disks[i].DiskUUID] = i
	}
	for _, w := range workers {
		st, mp, dr, _ := w.StateSnapshot()
		w.mu.Lock()
		lbl := w.label
		prio := w.priority
		w.mu.Unlock()

		assignedItems := w.assignedItems.Load()
		completedItems := w.completedItems.Load()
		assignedBytes := w.assignedBytes.Load()
		writtenBytes := w.writtenBytes.Load()

		if idx, exists := diskIdx[w.diskUUID]; exists {
			if lbl != "" {
				detail.Disks[idx].Label = lbl
			}
			if mp != "" {
				detail.Disks[idx].MountPoint = mp
			}
			if dr != "" {
				detail.Disks[idx].DataRoot = dr
			}
			detail.Disks[idx].RuntimeState = st
			detail.Disks[idx].AssignedItems = assignedItems
			detail.Disks[idx].CompletedItems = completedItems
			detail.Disks[idx].AssignedBytes = assignedBytes
			detail.Disks[idx].WrittenBytes = writtenBytes
			continue
		}
		diskIdx[w.diskUUID] = len(detail.Disks)
		detail.Disks = append(detail.Disks, model.DownloadRunDisk{
			RunID:          detail.Run.RunID,
			DiskUUID:       w.diskUUID,
			Label:          lbl,
			MountPoint:     mp,
			DataRoot:       dr,
			PriorityOrder:  prio,
			RuntimeState:   st,
			AssignedItems:  assignedItems,
			CompletedItems: completedItems,
			AssignedBytes:  assignedBytes,
			WrittenBytes:   writtenBytes,
		})
	}

	// 按拓扑版本号复用 TaskGroups 分布缓存，拓扑无变化时跳过 15 万行 SQLite JOIN
	tgEntries := ar.getCachedTaskGroups(ctx)
	if len(tgEntries) > 0 {
		tgMap := make(map[string][]model.DiskTaskGroupStat, len(tgEntries))
		for _, entry := range tgEntries {
			tgMap[entry.diskUUID] = entry.stats
		}
		for i := range detail.Disks {
			if groups := tgMap[detail.Disks[i].DiskUUID]; len(groups) > 0 {
				detail.Disks[i].TaskGroups = groups
			}
		}
	}
	return true
}

// getCachedTaskGroups 返回当前拓扑版本对应的各盘任务组分布缓存，未命中时回源 SQLite 并刷新。
func (ar *activeRun) getCachedTaskGroups(ctx context.Context) []diskTaskGroupCacheEntry {
	curSeq := ar.topoSeq.Load()
	ar.tgCacheMu.Lock()
	if ar.tgCacheSeq == curSeq && ar.tgCache != nil {
		out := make([]diskTaskGroupCacheEntry, len(ar.tgCache))
		copy(out, ar.tgCache)
		ar.tgCacheMu.Unlock()
		return out
	}
	ar.tgCacheMu.Unlock()

	if ar.mgr == nil || ar.mgr.store == nil {
		return nil
	}
	tgByDisk, err := ar.mgr.store.GetRunDiskTaskGroupStats(ctx, ar.runID)
	if err != nil {
		return nil
	}
	entries := make([]diskTaskGroupCacheEntry, 0, len(tgByDisk))
	for du, stats := range tgByDisk {
		entries = append(entries, diskTaskGroupCacheEntry{
			diskUUID: du,
			stats:    stats,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].diskUUID < entries[j].diskUUID
	})

	ar.tgCacheMu.Lock()
	if ar.topoSeq.Load() == curSeq {
		ar.tgCacheSeq = curSeq
		ar.tgCache = entries
	}
	ar.tgCacheMu.Unlock()
	return entries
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

	ar.topoMu.Lock()
	defer ar.topoMu.Unlock()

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
			if _, jobRunName, locked := m.FindConsolidationUsingDisk(rv.DiskUUID); locked {
				return fmt.Errorf("所选磁盘「%s」正被归类作业「%s」占用（运行中或暂停中），请先完成或取消归类后再加入", rv.Label, jobRunName)
			}
			candidateViews = append(candidateViews, rv)
		}
	} else {
		for _, rv := range regViews {
			if rv.Enabled && rv.Online {
				if _, _, locked := m.FindConsolidationUsingDisk(rv.DiskUUID); locked {
					continue
				}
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
		// 先单次聚合各盘待下预估字节，跳过未超配健康盘避免无意义拉取数万条明细
		var activePendingStats map[string]sqlite.DiskPendingStats
		if m.store != nil {
			activePendingStats, _ = m.store.GetRunActivePendingStatsByDisk(ctx, runID)
		}
		trimmedAny := false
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
			if activePendingStats != nil && activePendingStats[w.diskUUID].ExpectedBytes <= usable && w.InMemoryPendingBytes() <= usable {
				continue
			}
			trimmed := w.TrimExcessPendingItems(ctx, usable)
			if len(trimmed) > 0 {
				trimmedAny = true
			}
			for _, it := range trimmed {
				if _, dup := seen[it.ID]; dup {
					continue
				}
				seen[it.ID] = struct{}{}
				pending = append(pending, it)
			}
		}
		if trimmedAny {
			ar.bumpTopologyVersion()
		}
	}

	if len(pending) > 0 {
		reassignReason := "换盘恢复重分配"
		if rebalanceOversubscribed {
			reassignReason = "整理超配待下队列并重分配"
		}
		ar.reassignItemsFromDiskLocked(ctx, "", pending, reassignReason)
	} else {
		// 无待分配项时，若原盘已恢复在线且无未分配挂起，将 PAUSED_WAIT_DISK 恢复为 RUNNING
		hasOnline := false
		for _, w := range existingWorkers {
			st, _, _, _ := w.StateSnapshot()
			if st == model.DiskStateOnline {
				hasOnline = true
				break
			}
		}
		needSyncRunning := false
		ar.mu.Lock()
		if hasOnline && ar.status == model.RunStatusPausedWaitDisk && ar.unassignedTotalLocked() == 0 {
			ar.status = model.RunStatusRunning
			ar.lastError = ""
			needSyncRunning = true
		}
		ar.mu.Unlock()
		if needSyncRunning {
			_ = m.store.SyncDownloadRunStats(ctx, runID, model.RunStatusRunning, "", false)
		}
		ar.checkCompletion(ctx)
	}
	// 兜底确保延后启动（PAUSED 恢复加盘/整理超配）及新加入的所有盘协程统一启动
	ar.startAllWorkers()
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

// reassignItemsFromDisk 获取拓扑锁后将掉线盘、满盘或人工移出盘的未完成项按亲和性与剩余空间改派到其他健康盘。
func (ar *activeRun) reassignItemsFromDisk(ctx context.Context, fromDiskUUID string, items []model.DownloadRunItemView, reason string) model.ReassignResult {
	ar.topoMu.Lock()
	defer ar.topoMu.Unlock()
	return ar.reassignItemsFromDiskLocked(ctx, fromDiskUUID, items, reason)
}

// reassignItemsFromDiskLocked 在调用方已持有 ar.topoMu 的前提下执行改派，仅短时持有 ar.mu 保护内存快照，避免阻塞 500ms SSE 采样。
func (ar *activeRun) reassignItemsFromDiskLocked(ctx context.Context, fromDiskUUID string, items []model.DownloadRunItemView, reason string) model.ReassignResult {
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
	otherReservations := ar.mgr.collectOtherActivePendingReservations(ctx, ar.runID)
	otherPendingByDisk := make(map[string]int64, len(otherReservations))
	for _, r := range otherReservations {
		otherPendingByDisk[r.diskUUID] = r.pendingBytes
	}

	// 仅在微秒级临界区内快照 worker 列表，慢速磁盘探测与 SQLite 批写入均在 ar.mu 外执行
	ar.mu.Lock()
	workerSnapshot := make([]*DiskWorker, 0, len(ar.workerOrder))
	workerByUUID := make(map[string]*DiskWorker, len(ar.workerOrder))
	for _, du := range ar.workerOrder {
		if w := ar.workers[du]; w != nil {
			workerSnapshot = append(workerSnapshot, w)
			workerByUUID[du] = w
		}
	}
	ar.mu.Unlock()

	// 构建当前所有 ONLINE 盘的实时可用容量快照（严格扣除该盘已排队但尚未写入的待下预估字节，防止容量超卖）
	quotas := make([]scheduler.RuntimeDiskQuota, 0, len(workerSnapshot))
	quotaFree := make(map[string]int64)
	for _, w := range workerSnapshot {
		du := w.diskUUID
		if du == fromDiskUUID {
			continue
		}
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
		usable := sp.FreeBytes - w.ReserveBytes() - reservedPending - otherPendingByDisk[du]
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
		if w := workerByUUID[du]; w != nil && w.HasTaskGroup(tg) {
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
		w := workerByUUID[targetUUID]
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

	ar.mu.Lock()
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
	} else if totalUnassigned := ar.unassignedTotalLocked(); totalUnassigned > 0 {
		ar.status = model.RunStatusPausedWaitDisk
		ar.lastError = fmt.Sprintf("仍有 %d 条记录挂起等待换盘/追加新盘后点击「恢复并重分配」", totalUnassigned)
	} else {
		ar.status = model.RunStatusRunning
		ar.lastError = ""
	}
	nextStatus := ar.status
	nextErr := ar.lastError
	reassignedCount := int64(len(items) - len(leftover))
	res := model.ReassignResult{
		ReassignedCount: reassignedCount,
		UnassignedCount: ar.unassignedTotalLocked(),
		RunStatus:       nextStatus,
	}
	ar.mu.Unlock()

	ar.bumpTopologyVersion()
	_ = ar.mgr.store.SyncDownloadRunStats(ctx, ar.runID, nextStatus, nextErr, false)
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
	// 收尾判定前以 SQLite 明细表真实聚合值为准，避免残留脏失败计数误判为 PARTIAL_FAILED
	if ar.mgr != nil && ar.mgr.store != nil {
		if agg, aErr := ar.mgr.store.GetRunAggregatedCounts(context.Background(), ar.runID); aErr == nil {
			if agg.Pending+agg.Downloading > 0 {
				ar.mu.Unlock()
				return
			}
			ar.completedItems.Store(agg.Completed)
			ar.skippedEmptyItems.Store(agg.Skipped)
			ar.failedItems.Store(agg.Failed)
			ar.downloadedBytes.Store(agg.DownloadedBytes)
		}
	}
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
