package downloader

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

const (
	consolidateStageDirName = ".consolidate_staging"
	consolidateStreamBufSz  = 4 * 1024 * 1024 // 单块读/写缓冲尺寸 4 MiB
	consolidateMinMemBudget = 256 * 1024 * 1024
	consolidateMaxMemBudget = 3 * 1024 * 1024 * 1024 // 归类内存缓冲上限 3 GiB
)

// consolidateChunkPool 复用 4 MiB 归类读写分块切片，减少高频大对象 GC 抖动。
var consolidateChunkPool = sync.Pool{
	New: func() any {
		buf := make([]byte, consolidateStreamBufSz)
		return &buf
	},
}

// acquireConsolidateChunk 从池中借出 4 MiB 缓冲切片指针。
func acquireConsolidateChunk() *[]byte {
	return consolidateChunkPool.Get().(*[]byte)
}

// releaseConsolidateChunk 归还 4 MiB 缓冲切片指针至复用池。
func releaseConsolidateChunk(b *[]byte) {
	if b != nil && cap(*b) == consolidateStreamBufSz {
		consolidateChunkPool.Put(b)
	}
}

// consolidateDiskInfo 参与归类规划或执行的单块在线盘元数据。
type consolidateDiskInfo struct {
	diskUUID     string // 磁盘 UUID
	label        string // 磁盘备注名
	mountPoint   string // 实时挂载点
	dataRoot     string // 数据根目录
	mediaType    string // 介质类型（SSD/HDD）
	isExtraDisk  bool   // 是否为额外接入的承接盘
	totalBytes   int64  // 物理总容量字节
	freeBytes    int64  // 物理剩余字节
	reserveBytes int64  // 安全预留字节
	pendingBytes int64  // 本批次该盘尚未下载的待处理预估字节
	usableBytes  int64  // 当前可用写入预算字节（已扣预留与本批次待下）
}

// consolidateMoveStep 单个 (任务组, 源盘 -> 目标盘) 待搬移步进单元。
type consolidateMoveStep struct {
	taskGroup   string // 任务分组名
	srcDiskUUID string // 源盘 UUID
	dstDiskUUID string // 目标盘 UUID
	itemCount   int64  // 计划条数
	totalBytes  int64  // 计划字节数
	maxSingle   int64  // 可选限额（0 表示全搬源盘该组，>0 用于第二阶段尽力聚拢）
}

// consolidatePlannedItem 已展开的单个待搬移 Episode 计划项。
type consolidatePlannedItem struct {
	groupIdx      int    // 所属计划组下标
	taskGroup     string // 任务分组名
	srcDiskUUID   string // 源盘 UUID
	dstDiskUUID   string // 目标盘 UUID
	runItemID     int64  // download_run_items 主键 ID
	episodeID     string // 业务 episode_id
	localRelPath  string // 相对盘根目录路径
	fileCount     int    // 预期文件数
	expectedBytes int64  // 预估字节数
	actualBytes   int64  // 实际字节数
	done          bool   // 是否已完成原子提交与源清理
}

// pooledEpisodeChunk 记录单块内存缓冲切片及其回收句柄与实际堆占用字节。
type pooledEpisodeChunk struct {
	data       []byte  // 有效数据视图
	raw        *[]byte // 指向 4 MiB 复用池底层切片（小文件与尾块为 nil，避免 4 MiB 放大占用）
	allocBytes int64   // 本块实际计入 memUsed 的堆占用字节数
}

// bufferedEpisodeFile 读入内存缓冲的单文件元数据与分块切片。
type bufferedEpisodeFile struct {
	relPath string               // 相对 Episode 目录的路径
	size    int64                // 文件总字节数
	mode    fs.FileMode          // 文件权限模式
	chunks  []pooledEpisodeChunk // 池化内存分块数据（流式兜底路径下为空）
}

// bufferedEpisodePayload 供源盘读协程传递给目标盘写协程的单条 Episode 载荷。
type bufferedEpisodePayload struct {
	item          *consolidatePlannedItem // 对应计划项
	srcDir        string                  // 源盘 Episode 完整目录
	files         []bufferedEpisodeFile   // 已读入内存的文件列表
	totalBytes    int64                   // 本条实际字节总量
	reservedBytes int64                   // 已在全局内存配额中预留的字节数
	streamMode    bool                    // 超出归类内存预算上限时降级为大块流式读写
	streamFiles   []string                // 流式模式相对路径列表
}

// consolidateDiskRuntime 单盘归类执行期间实时状态。
type consolidateDiskRuntime struct {
	info          consolidateDiskInfo
	mu            sync.Mutex
	role          string
	currentTask   string
	currentRel    string
	currentFull   string
	peerLabel     string
	movedInItems  atomic.Int64
	movedInBytes  atomic.Int64
	movedOutItems atomic.Int64
	movedOutBytes atomic.Int64
	transferBytes atomic.Int64
	speedMeter    *speedMeter
	cachedFree    int64
	cachedTotal   int64
	spaceAt       time.Time
}

// consolidateGroupRuntime 单个任务组归类执行实时进度。
type consolidateGroupRuntime struct {
	taskGroup   string
	targetLabel string
	state       string
	totalItems  int64
	doneItems   int64
	totalBytes  int64
	doneBytes   int64
}

// consolidateJob 单个活跃/暂停或最近完成的盘间归类作业。
type consolidateJob struct {
	mgr           *Manager
	jobID         string
	runID         string
	runName       string
	parallelPairs int
	memBudget     int64
	memUsed       atomic.Int64
	memReserved   int64
	memMu         sync.Mutex
	memCond       *sync.Cond
	startedAt     time.Time
	startedAtStr  string

	mu                sync.Mutex
	status            string
	currentStep       string
	lastError         string
	finishedAtStr     string
	emptiedDiskLabels []string
	disks             map[string]*consolidateDiskRuntime
	diskOrder         []string
	groups            []*consolidateGroupRuntime
	items             []*consolidatePlannedItem
	changedDisks      map[string]struct{}
	runCtx            context.Context
	runCancel         context.CancelFunc
	wg                sync.WaitGroup
	doneBytes         atomic.Int64
	doneItems         atomic.Int64
	totalBytes        int64
	totalItems        int64
	speedMeter        *speedMeter
	transferBytes     atomic.Int64
}

// consolidateCoordinator 全局归类作业协调器（同一时刻最多运行或挂起 1 个归类作业，避免磁头争抢）。
type consolidateCoordinator struct {
	startMu sync.Mutex // 串行化启动与恢复请求，防止并发双启竞态
	mu      sync.RWMutex
	current *consolidateJob
}

func newConsolidateCoordinator() *consolidateCoordinator {
	return &consolidateCoordinator{}
}

// hasActiveOrPausedConsolidation 判断当前是否存在运行中或已暂停的归类作业。
func (m *Manager) hasActiveOrPausedConsolidation() bool {
	if m == nil || m.consolidator == nil {
		return false
	}
	m.consolidator.mu.RLock()
	job := m.consolidator.current
	m.consolidator.mu.RUnlock()
	if job == nil {
		return false
	}
	job.mu.Lock()
	st := job.status
	job.mu.Unlock()
	return st == model.ConsolidateStatusRunning || st == model.ConsolidateStatusPaused
}

// FindConsolidationUsingDisk 判断指定磁盘是否正被运行中或已暂停的归类作业占用。
func (m *Manager) FindConsolidationUsingDisk(diskUUID string) (string, string, bool) {
	if m == nil || m.consolidator == nil || diskUUID == "" {
		return "", "", false
	}
	m.consolidator.mu.RLock()
	job := m.consolidator.current
	m.consolidator.mu.RUnlock()
	if job == nil {
		return "", "", false
	}
	job.mu.Lock()
	st := job.status
	_, used := job.disks[diskUUID]
	jobID := job.jobID
	runName := job.runName
	job.mu.Unlock()
	if used && (st == model.ConsolidateStatusRunning || st == model.ConsolidateStatusPaused) {
		return jobID, runName, true
	}
	return "", "", false
}

// findActiveDownloadConflictLocked 在调用方已持有 m.mu.RLock 时检测目标盘列表是否被活跃下载批次占用。
func (m *Manager) findActiveDownloadConflictLocked(excludeRunID string, diskUUIDs []string) (string, string, bool) {
	for _, du := range diskUUIDs {
		for id, ar := range m.activeRuns {
			if id == excludeRunID || ar == nil {
				continue
			}
			ar.mu.Lock()
			w := ar.workers[du]
			runName := ar.runName
			ar.mu.Unlock()
			if w == nil {
				continue
			}
			st, _, _, _ := w.StateSnapshot()
			if st != model.DiskStateOffline || w.InFlightCount() > 0 {
				return du, runName, true
			}
		}
	}
	return "", "", false
}

// IsRunLockedByConsolidation 判断指定下载批次是否正被运行中或暂停中的归类作业锁定。
func (m *Manager) IsRunLockedByConsolidation(runID string) bool {
	if m == nil || m.consolidator == nil || runID == "" {
		return false
	}
	m.consolidator.mu.RLock()
	job := m.consolidator.current
	m.consolidator.mu.RUnlock()
	if job == nil || job.runID != runID {
		return false
	}
	job.mu.Lock()
	st := job.status
	job.mu.Unlock()
	return st == model.ConsolidateStatusRunning || st == model.ConsolidateStatusPaused
}

// IsRunActivelyConsolidating 判断指定下载批次当前是否有正在运行中（RUNNING）的归类作业。
func (m *Manager) IsRunActivelyConsolidating(runID string) bool {
	if m == nil || m.consolidator == nil || runID == "" {
		return false
	}
	m.consolidator.mu.RLock()
	job := m.consolidator.current
	m.consolidator.mu.RUnlock()
	if job == nil || job.runID != runID {
		return false
	}
	job.mu.Lock()
	st := job.status
	job.mu.Unlock()
	return st == model.ConsolidateStatusRunning
}

// ActiveConsolidationTelemetry 返回当前归类作业的实时遥测快照（供 SSE 500ms 通道广播）。
func (m *Manager) ActiveConsolidationTelemetry() *model.ConsolidationJobTelemetry {
	if m == nil || m.consolidator == nil {
		return nil
	}
	m.consolidator.mu.RLock()
	job := m.consolidator.current
	m.consolidator.mu.RUnlock()
	if job == nil {
		return nil
	}
	snap := job.snapshot(time.Now())
	return &snap
}

// CurrentConsolidationJob 返回当前活跃/暂停或最近一次归类作业快照。
func (m *Manager) CurrentConsolidationJob() *model.ConsolidationJobTelemetry {
	return m.ActiveConsolidationTelemetry()
}

// shutdownConsolidation 在服务安全退出时优雅暂停在途归类作业并刷新变动盘清单。
func (m *Manager) shutdownConsolidation() {
	if m == nil || m.consolidator == nil {
		return
	}
	m.consolidator.mu.RLock()
	job := m.consolidator.current
	m.consolidator.mu.RUnlock()
	if job == nil {
		return
	}
	job.mu.Lock()
	running := job.status == model.ConsolidateStatusRunning
	job.mu.Unlock()
	if running {
		_ = m.PauseConsolidation(context.Background(), job.jobID)
	}
}

// defaultConsolidateMemBudget 根据宿主物理内存计算归类缓冲内存预算（256 MiB ~ 3 GiB）。
func defaultConsolidateMemBudget() int64 {
	totalRAM := totalSystemMemoryBytes()
	if totalRAM <= 0 {
		return 512 * 1024 * 1024
	}
	budget := totalRAM / 8
	if budget < consolidateMinMemBudget {
		return consolidateMinMemBudget
	}
	if budget > consolidateMaxMemBudget {
		return consolidateMaxMemBudget
	}
	return budget
}

// PlanConsolidation 基于在线盘当前已完成分布生成「优先搬移数据量最少任务」的空间安全归类计划（严格只读，不触碰暂存目录）。
func (m *Manager) PlanConsolidation(ctx context.Context, req model.ConsolidatePlanRequest) (model.ConsolidatePlanPreview, error) {
	preview, _, _, err := m.buildConsolidationPlan(ctx, req, req.SelectedGroups, false)
	return preview, err
}

func (m *Manager) buildConsolidationPlan(
	ctx context.Context,
	req model.ConsolidatePlanRequest,
	selectedFilter []string,
	cleanStaging bool,
) (model.ConsolidatePlanPreview, []consolidateDiskInfo, []consolidateMoveStep, error) {
	if m.IsRunActive(req.RunID) {
		return model.ConsolidatePlanPreview{}, nil, nil, fmt.Errorf("该批次正在执行下载中，请先暂停或等待完成后再进行盘间归类")
	}
	detail, err := m.store.GetDownloadRunDetail(ctx, req.RunID)
	if err != nil {
		return model.ConsolidatePlanPreview{}, nil, nil, err
	}

	parallelPairs := req.ParallelPairs
	if parallelPairs < 1 {
		parallelPairs = 1
	} else if parallelPairs > 2 {
		parallelPairs = 2
	}

	canCleanStaging := cleanStaging && !m.hasActiveOrPausedConsolidation()

	// 收集参与归类的全部在线盘（绑定盘 + 额外勾选空闲盘）
	diskInfos := make([]consolidateDiskInfo, 0, len(detail.Disks)+len(req.ExtraDiskUUIDs))
	diskByUUID := make(map[string]consolidateDiskInfo)
	var offlineSkipped []string

	locations := m.resolveRunDiskLocations(ctx, detail.Run.RunID, detail.Disks)
	for _, loc := range locations {
		if !loc.online || loc.mountPoint == "" || loc.dataRoot == "" {
			offlineSkipped = append(offlineSkipped, loc.label)
			continue
		}
		if _, activeRunName, busy := m.FindActiveDownloadRunUsingDisk(req.RunID, loc.diskUUID); busy {
			return model.ConsolidatePlanPreview{}, nil, nil, fmt.Errorf("磁盘「%s」正被运行中的下载批次「%s」占用，请先暂停或等待完成后再归类", loc.label, activeRunName)
		}
		if canCleanStaging {
			_ = os.RemoveAll(disk.ToOSSafePath(filepath.Join(loc.dataRoot, consolidateStageDirName)))
		}
		sp, sErr := disk.GetDiskSpace(loc.mountPoint)
		if sErr != nil {
			offlineSkipped = append(offlineSkipped, loc.label)
			continue
		}
		var reserve int64
		if reg, exists, _ := m.store.GetRegisteredDisk(ctx, loc.diskUUID); exists {
			reserve = reg.ReserveBytes
		}
		info := consolidateDiskInfo{
			diskUUID:     loc.diskUUID,
			label:        loc.label,
			mountPoint:   loc.mountPoint,
			dataRoot:     loc.dataRoot,
			mediaType:    disk.DetectMediaType(loc.mountPoint),
			totalBytes:   sp.TotalBytes,
			freeBytes:    sp.FreeBytes,
			reserveBytes: reserve,
		}
		diskByUUID[info.diskUUID] = info
		diskInfos = append(diskInfos, info)
	}

	// 追加用户额外勾选的承接盘（防重复挂载点及跨批次写盘冲突）
	seenMount := make(map[string]string, len(diskInfos))
	for _, d := range diskInfos {
		seenMount[normalizeMountKey(d.mountPoint)] = d.label
	}
	for _, rawID := range req.ExtraDiskUUIDs {
		du := strings.TrimSpace(rawID)
		if du == "" {
			continue
		}
		if _, exists := diskByUUID[du]; exists {
			continue
		}
		if m.diskMgr == nil {
			return model.ConsolidatePlanPreview{}, nil, nil, fmt.Errorf("未初始化磁盘管理器，无法加入额外盘")
		}
		rv, exists, gErr := m.diskMgr.GetRegisteredDiskView(ctx, du)
		if gErr != nil || !exists {
			return model.ConsolidatePlanPreview{}, nil, nil, fmt.Errorf("未找到额外选择的磁盘: %s", du)
		}
		if !rv.Online || !rv.Enabled {
			return model.ConsolidatePlanPreview{}, nil, nil, fmt.Errorf("额外选择的磁盘「%s」离线或未启用", rv.Label)
		}
		if _, activeRunName, busy := m.FindActiveDownloadRunUsingDisk("", rv.DiskUUID); busy {
			return model.ConsolidatePlanPreview{}, nil, nil, fmt.Errorf("额外磁盘「%s」正被运行中的下载批次「%s」占用，请先暂停或等待完成后再归类", rv.Label, activeRunName)
		}
		mk := normalizeMountKey(rv.MountPoint)
		if prevLbl, dup := seenMount[mk]; dup {
			return model.ConsolidatePlanPreview{}, nil, nil, fmt.Errorf("额外磁盘「%s」与「%s」挂载点重复", rv.Label, prevLbl)
		}
		seenMount[mk] = rv.Label
		if canCleanStaging && rv.DataRoot != "" {
			_ = os.RemoveAll(disk.ToOSSafePath(filepath.Join(rv.DataRoot, consolidateStageDirName)))
		}
		sp, sErr := disk.GetDiskSpace(rv.MountPoint)
		freeB, totalB := rv.FreeBytes, rv.TotalBytes
		if sErr == nil {
			freeB, totalB = sp.FreeBytes, sp.TotalBytes
		}
		info := consolidateDiskInfo{
			diskUUID:     rv.DiskUUID,
			label:        rv.Label,
			mountPoint:   rv.MountPoint,
			dataRoot:     rv.DataRoot,
			mediaType:    rv.MediaType,
			isExtraDisk:  true,
			totalBytes:   totalB,
			freeBytes:    freeB,
			reserveBytes: rv.ReserveBytes,
		}
		diskByUUID[info.diskUUID] = info
		diskInfos = append(diskInfos, info)
	}

	stats, err := m.store.ListCompletedGroupStatsByDisk(ctx, req.RunID)
	if err != nil {
		return model.ConsolidatePlanPreview{}, nil, nil, err
	}
	sharedStats, _ := m.store.ListSharedCompletedGroupStatsByDisk(ctx, req.RunID)
	pendingStats, _ := m.store.ListPendingGroupStatsByDisk(ctx, req.RunID)

	type diskGroupKey struct {
		diskUUID  string
		taskGroup string
	}
	sharedBytesMap := make(map[diskGroupKey]int64, len(sharedStats))
	for _, ss := range sharedStats {
		sharedBytesMap[diskGroupKey{diskUUID: ss.DiskUUID, taskGroup: ss.TaskGroup}] = ss.SharedBytes
	}
	pendingByDisk := make(map[string]int64, len(diskInfos))
	pendingByDiskGroup := make(map[diskGroupKey]sqlite.PendingDiskGroupStat, len(pendingStats))
	for _, ps := range pendingStats {
		if _, online := diskByUUID[ps.DiskUUID]; !online {
			continue
		}
		pendingByDisk[ps.DiskUUID] += ps.ExpectedBytes
		pendingByDiskGroup[diskGroupKey{diskUUID: ps.DiskUUID, taskGroup: ps.TaskGroup}] = ps
	}

	type groupDiskSlice struct {
		diskUUID        string
		items           int64
		bytes           int64
		sharedBytes     int64
		releasableBytes int64
	}
	type groupAgg struct {
		taskGroup  string
		slices     map[string]*groupDiskSlice
		totalItems int64
		totalBytes int64
	}
	groupMap := make(map[string]*groupAgg)
	groupsBeforeByDisk := make(map[string]map[string]struct{}, len(diskInfos))
	for _, d := range diskInfos {
		groupsBeforeByDisk[d.diskUUID] = make(map[string]struct{})
	}
	for _, st := range stats {
		if _, online := diskByUUID[st.DiskUUID]; !online {
			continue
		}
		g, exists := groupMap[st.TaskGroup]
		if !exists {
			g = &groupAgg{
				taskGroup: st.TaskGroup,
				slices:    make(map[string]*groupDiskSlice),
			}
			groupMap[st.TaskGroup] = g
		}
		sharedB := sharedBytesMap[diskGroupKey{diskUUID: st.DiskUUID, taskGroup: st.TaskGroup}]
		if sharedB > st.TotalBytes {
			sharedB = st.TotalBytes
		}
		g.slices[st.DiskUUID] = &groupDiskSlice{
			diskUUID:        st.DiskUUID,
			items:           st.ItemCount,
			bytes:           st.TotalBytes,
			sharedBytes:     sharedB,
			releasableBytes: maxInt64Zero(st.TotalBytes - sharedB),
		}
		g.totalItems += st.ItemCount
		g.totalBytes += st.TotalBytes
		groupsBeforeByDisk[st.DiskUUID][st.TaskGroup] = struct{}{}
	}

	selectedSet := make(map[string]struct{}, len(selectedFilter))
	for _, tg := range selectedFilter {
		selectedSet[tg] = struct{}{}
	}
	hasFilter := len(selectedSet) > 0

	// 双变量模拟水位：物理可用余量（未钳制，可为负）与本批次待下预留空间（独立计数）
	simPhysUsable := make(map[string]int64, len(diskInfos))
	simPending := make(map[string]int64, len(diskInfos))
	availBudget := func(du string) int64 {
		return simPhysUsable[du] - maxInt64Zero(simPending[du])
	}
	for i := range diskInfos {
		du := diskInfos[i].diskUUID
		simPhysUsable[du] = diskInfos[i].freeBytes - diskInfos[i].reserveBytes
		simPending[du] = pendingByDisk[du]
		diskInfos[i].pendingBytes = pendingByDisk[du]
		diskInfos[i].usableBytes = maxInt64Zero(availBudget(du))
		diskByUUID[du] = diskInfos[i]
	}

	totalOnlineGroups := len(groupMap)
	splitBefore := 0
	pendingGroups := make([]*groupAgg, 0)
	for _, g := range groupMap {
		if len(g.slices) > 1 {
			splitBefore++
			if !hasFilter {
				pendingGroups = append(pendingGroups, g)
			} else if _, ok := selectedSet[g.taskGroup]; ok {
				pendingGroups = append(pendingGroups, g)
			}
		}
	}

	plannedGroups := make([]model.ConsolidateGroupPlan, 0, len(pendingGroups))
	moveSteps := make([]consolidateMoveStep, 0)
	usedGroups := make(map[string]struct{})
	sharedOutByDisk := make(map[string]int64)
	releasableOutByDisk := make(map[string]int64)

	// 记录单个分片从源盘搬至目标盘时的物理空间释放（扣除共享目录）与同组 PENDING 预留迁移
	commitSliceMove := func(taskGroup, targetUUID string, sl *groupDiskSlice) (int64, int64) {
		moveSteps = append(moveSteps, consolidateMoveStep{
			taskGroup:   taskGroup,
			srcDiskUUID: sl.diskUUID,
			dstDiskUUID: targetUUID,
			itemCount:   sl.items,
			totalBytes:  sl.bytes,
		})
		simPhysUsable[targetUUID] -= sl.bytes
		simPhysUsable[sl.diskUUID] += sl.releasableBytes
		sharedOutByDisk[sl.diskUUID] += sl.sharedBytes
		releasableOutByDisk[sl.diskUUID] += sl.releasableBytes

		var movePendItems, movePendBytes int64
		if pStat, hasPend := pendingByDiskGroup[diskGroupKey{diskUUID: sl.diskUUID, taskGroup: taskGroup}]; hasPend && pStat.ItemCount > 0 {
			if availBudget(targetUUID) >= pStat.ExpectedBytes {
				simPending[targetUUID] += pStat.ExpectedBytes
				simPending[sl.diskUUID] = maxInt64Zero(simPending[sl.diskUUID] - pStat.ExpectedBytes)
				movePendItems = pStat.ItemCount
				movePendBytes = pStat.ExpectedBytes
			}
		}
		return movePendItems, movePendBytes
	}

	// 第一阶段：每一轮全局挑选「所需搬移字节数最少」且能 100% 整组同盘放下的拆分组（优先处理小任务）
	for {
		var bestGroup *groupAgg
		var bestTarget string
		var bestMoveBytes int64
		var bestMoveItems int64

		for _, g := range pendingGroups {
			if _, done := usedGroups[g.taskGroup]; done {
				continue
			}
			for _, d := range diskInfos {
				existing := int64(0)
				existingItems := int64(0)
				if sl, ok := g.slices[d.diskUUID]; ok {
					existing = sl.bytes
					existingItems = sl.items
				}
				needMove := g.totalBytes - existing
				if needMove <= 0 {
					continue
				}
				if availBudget(d.diskUUID) < needMove {
					continue
				}
				if bestGroup == nil || needMove < bestMoveBytes || (needMove == bestMoveBytes && g.totalBytes < bestGroup.totalBytes) {
					bestGroup = g
					bestTarget = d.diskUUID
					bestMoveBytes = needMove
					bestMoveItems = g.totalItems - existingItems
				}
			}
		}
		if bestGroup == nil {
			break
		}
		usedGroups[bestGroup.taskGroup] = struct{}{}

		// 按源盘碎片字节量升序生成移动步骤，并在模拟水位中仅释放非共享源盘空间
		srcList := make([]*groupDiskSlice, 0, len(bestGroup.slices))
		for du, sl := range bestGroup.slices {
			if du != bestTarget && sl.items > 0 {
				srcList = append(srcList, sl)
			}
		}
		sort.Slice(srcList, func(i, j int) bool {
			return srcList[i].bytes < srcList[j].bytes
		})

		planSources := make([]model.ConsolidateGroupSourceSlice, 0, len(srcList))
		var totalPendItems, totalPendBytes int64
		for _, sl := range srcList {
			planSources = append(planSources, model.ConsolidateGroupSourceSlice{
				SrcDiskUUID:  sl.diskUUID,
				SrcDiskLabel: diskByUUID[sl.diskUUID].label,
				ItemCount:    sl.items,
				TotalBytes:   sl.bytes,
			})
			pi, pb := commitSliceMove(bestGroup.taskGroup, bestTarget, sl)
			totalPendItems += pi
			totalPendBytes += pb
			delete(bestGroup.slices, sl.diskUUID)
		}
		bestGroup.slices[bestTarget] = &groupDiskSlice{
			diskUUID: bestTarget,
			items:    bestGroup.totalItems,
			bytes:    bestGroup.totalBytes,
		}
		plannedGroups = append(plannedGroups, model.ConsolidateGroupPlan{
			TaskGroup:            bestGroup.taskGroup,
			TotalItems:           bestGroup.totalItems,
			TotalBytes:           bestGroup.totalBytes,
			OriginalDisks:        len(srcList) + 1,
			TargetDiskUUID:       bestTarget,
			TargetLabel:          diskByUUID[bestTarget].label,
			MoveItems:            bestMoveItems,
			MoveBytes:            bestMoveBytes,
			FullyMerged:          true,
			ReassignPendingItems: totalPendItems,
			ReassignPendingBytes: totalPendBytes,
			Sources:              planSources,
		})
	}

	// 第二阶段：对受单盘容量上限无法 100% 合一的超大拆分组，遍历全部在线候选盘（含次大有余量盘与新加空盘），最大化缩减跨盘数
	remaining := make([]*groupAgg, 0)
	for _, g := range pendingGroups {
		if _, done := usedGroups[g.taskGroup]; !done {
			remaining = append(remaining, g)
		}
	}
	sort.Slice(remaining, func(i, j int) bool {
		return remaining[i].totalBytes < remaining[j].totalBytes
	})
	for _, g := range remaining {
		origDisks := len(g.slices)
		var (
			bestTarget    string
			bestAbsorbed  []*groupDiskSlice
			bestReduced   int
			bestExisting  int64
			bestMoveBytes int64
		)

		for _, cand := range diskInfos {
			candUUID := cand.diskUUID
			candBudget := availBudget(candUUID)
			if candBudget <= 0 {
				continue
			}
			_, holdsSlice := g.slices[candUUID]
			var existingB int64
			if holdsSlice {
				existingB = g.slices[candUUID].bytes
			}

			others := make([]*groupDiskSlice, 0, len(g.slices))
			for du, sl := range g.slices {
				if du != candUUID && sl.items > 0 {
					others = append(others, sl)
				}
			}
			sort.Slice(others, func(i, j int) bool {
				return others[i].bytes < others[j].bytes
			})

			var absorbed []*groupDiskSlice
			var simMoved int64
			remBudget := candBudget
			for _, sl := range others {
				if remBudget >= sl.bytes {
					absorbed = append(absorbed, sl)
					remBudget -= sl.bytes
					simMoved += sl.bytes
				}
			}
			if len(absorbed) == 0 {
				continue
			}
			reduced := len(absorbed)
			if !holdsSlice {
				reduced = len(absorbed) - 1
			}
			if reduced < 1 {
				continue
			}
			better := bestTarget == "" ||
				reduced > bestReduced ||
				(reduced == bestReduced && existingB > bestExisting) ||
				(reduced == bestReduced && existingB == bestExisting && simMoved < bestMoveBytes)
			if better {
				bestTarget = candUUID
				bestAbsorbed = absorbed
				bestReduced = reduced
				bestExisting = existingB
				bestMoveBytes = simMoved
			}
		}

		if bestTarget == "" || len(bestAbsorbed) == 0 {
			continue
		}

		var movedBytes, movedItems, totalPendItems, totalPendBytes int64
		planSources := make([]model.ConsolidateGroupSourceSlice, 0, len(bestAbsorbed))
		targetSlice := g.slices[bestTarget]
		if targetSlice == nil {
			targetSlice = &groupDiskSlice{diskUUID: bestTarget}
			g.slices[bestTarget] = targetSlice
		}
		for _, sl := range bestAbsorbed {
			planSources = append(planSources, model.ConsolidateGroupSourceSlice{
				SrcDiskUUID:  sl.diskUUID,
				SrcDiskLabel: diskByUUID[sl.diskUUID].label,
				ItemCount:    sl.items,
				TotalBytes:   sl.bytes,
			})
			pi, pb := commitSliceMove(g.taskGroup, bestTarget, sl)
			totalPendItems += pi
			totalPendBytes += pb
			movedBytes += sl.bytes
			movedItems += sl.items
			targetSlice.items += sl.items
			targetSlice.bytes += sl.bytes
			delete(g.slices, sl.diskUUID)
		}
		if movedItems > 0 {
			plannedGroups = append(plannedGroups, model.ConsolidateGroupPlan{
				TaskGroup:            g.taskGroup,
				TotalItems:           g.totalItems,
				TotalBytes:           g.totalBytes,
				OriginalDisks:        origDisks,
				TargetDiskUUID:       bestTarget,
				TargetLabel:          diskByUUID[bestTarget].label,
				MoveItems:            movedItems,
				MoveBytes:            movedBytes,
				FullyMerged:          len(g.slices) == 1,
				ReassignPendingItems: totalPendItems,
				ReassignPendingBytes: totalPendBytes,
				Sources:              planSources,
			})
		}
	}

	// 计算归类前后各盘任务数与空间变化对比（ProjectedFree 严格扣除跨批次共享不删源字节）
	groupsAfterByDisk := make(map[string]map[string]struct{}, len(diskInfos))
	for _, d := range diskInfos {
		groupsAfterByDisk[d.diskUUID] = make(map[string]struct{})
	}
	splitAfter := 0
	for _, g := range groupMap {
		if len(g.slices) > 1 {
			splitAfter++
		}
		for du := range g.slices {
			groupsAfterByDisk[du][g.taskGroup] = struct{}{}
		}
	}

	moveInItems := make(map[string]int64)
	moveInBytes := make(map[string]int64)
	moveOutItems := make(map[string]int64)
	moveOutBytes := make(map[string]int64)
	var totalMoveItems, totalMoveBytes int64
	for _, st := range moveSteps {
		moveInItems[st.dstDiskUUID] += st.itemCount
		moveInBytes[st.dstDiskUUID] += st.totalBytes
		moveOutItems[st.srcDiskUUID] += st.itemCount
		moveOutBytes[st.srcDiskUUID] += st.totalBytes
		totalMoveItems += st.itemCount
		totalMoveBytes += st.totalBytes
	}

	diskSummaries := make([]model.ConsolidateDiskPlanSummary, 0, len(diskInfos))
	for _, d := range diskInfos {
		projFree := maxInt64Zero(d.freeBytes + releasableOutByDisk[d.diskUUID] - moveInBytes[d.diskUUID])
		diskSummaries = append(diskSummaries, model.ConsolidateDiskPlanSummary{
			DiskUUID:       d.diskUUID,
			Label:          d.label,
			MountPoint:     d.mountPoint,
			DataRoot:       d.dataRoot,
			MediaType:      d.mediaType,
			IsExtraDisk:    d.isExtraDisk,
			FreeBytes:      d.freeBytes,
			ReserveBytes:   d.reserveBytes,
			PendingBytes:   d.pendingBytes,
			UsableBytes:    d.usableBytes,
			MoveInItems:    moveInItems[d.diskUUID],
			MoveInBytes:    moveInBytes[d.diskUUID],
			MoveOutItems:   moveOutItems[d.diskUUID],
			MoveOutBytes:   moveOutBytes[d.diskUUID],
			SharedOutBytes: sharedOutByDisk[d.diskUUID],
			ProjectedFree:  projFree,
			GroupsBefore:   len(groupsBeforeByDisk[d.diskUUID]),
			GroupsAfter:    len(groupsAfterByDisk[d.diskUUID]),
		})
	}

	rateBefore, rateAfter := 1.0, 1.0
	if totalOnlineGroups > 0 {
		rateBefore = float64(totalOnlineGroups-splitBefore) / float64(totalOnlineGroups)
		rateAfter = float64(totalOnlineGroups-splitAfter) / float64(totalOnlineGroups)
	}

	preview := model.ConsolidatePlanPreview{
		RunID:                detail.Run.RunID,
		RunName:              detail.Run.RunName,
		RunStatus:            detail.Run.Status,
		ParallelPairs:        parallelPairs,
		MemBudgetBytes:       defaultConsolidateMemBudget(),
		TotalOnlineGroups:    totalOnlineGroups,
		SplitGroupsBefore:    splitBefore,
		SplitGroupsAfter:     splitAfter,
		TotalMoveGroups:      len(plannedGroups),
		TotalMoveItems:       totalMoveItems,
		TotalMoveBytes:       totalMoveBytes,
		SingleDiskRateBefore: rateBefore,
		SingleDiskRateAfter:  rateAfter,
		OfflineSkippedDisks:  offlineSkipped,
		Disks:                diskSummaries,
		Groups:               plannedGroups,
	}
	return preview, diskInfos, moveSteps, nil
}

// StartConsolidationJob 确认并启动跨盘任务归类作业（串行化防双启竞态并二次核验磁盘级互斥锁）。
func (m *Manager) StartConsolidationJob(ctx context.Context, req model.StartConsolidateRequest) (model.ConsolidationJobTelemetry, error) {
	if m.shuttingDown.Load() {
		return model.ConsolidationJobTelemetry{}, fmt.Errorf("服务正在安全退出，已禁止启动盘间归类")
	}
	m.consolidator.startMu.Lock()
	defer m.consolidator.startMu.Unlock()

	m.consolidator.mu.RLock()
	cur := m.consolidator.current
	m.consolidator.mu.RUnlock()
	if cur != nil {
		cur.mu.Lock()
		st := cur.status
		cur.mu.Unlock()
		if st == model.ConsolidateStatusRunning || st == model.ConsolidateStatusPaused {
			return model.ConsolidationJobTelemetry{}, fmt.Errorf("已有进行中或暂停中的归类作业（%s），请先完成或取消", cur.runName)
		}
	}

	preview, diskInfos, steps, err := m.buildConsolidationPlan(ctx, model.ConsolidatePlanRequest{
		RunID:          req.RunID,
		ExtraDiskUUIDs: req.ExtraDiskUUIDs,
		ParallelPairs:  req.ParallelPairs,
	}, req.SelectedGroups, true)
	if err != nil {
		return model.ConsolidationJobTelemetry{}, err
	}
	if len(steps) == 0 {
		return model.ConsolidationJobTelemetry{}, fmt.Errorf("当前选定范围内没有需要跨盘归类移动的任务")
	}

	// 展开全部具体 Episode 搬移项（每组每源盘按 local_rel_path 字典序读取利于机械盘顺序读）
	groupIdxByName := make(map[string]int, len(preview.Groups))
	groupRuntimes := make([]*consolidateGroupRuntime, 0, len(preview.Groups))
	for i, gp := range preview.Groups {
		groupIdxByName[gp.TaskGroup] = i
		groupRuntimes = append(groupRuntimes, &consolidateGroupRuntime{
			taskGroup:   gp.TaskGroup,
			targetLabel: gp.TargetLabel,
			state:       "PENDING",
			totalItems:  gp.MoveItems,
			totalBytes:  gp.MoveBytes,
		})
	}

	items := make([]*consolidatePlannedItem, 0, preview.TotalMoveItems)
	var totalBytes int64
	for _, step := range steps {
		cands, lErr := m.store.ListCompletedItemsForGroupMove(ctx, req.RunID, step.srcDiskUUID, step.taskGroup)
		if lErr != nil {
			return model.ConsolidationJobTelemetry{}, lErr
		}
		gIdx := groupIdxByName[step.taskGroup]
		for _, c := range cands {
			effBytes := c.ActualBytes
			if effBytes <= 0 {
				effBytes = c.ExpectedBytes
			}
			items = append(items, &consolidatePlannedItem{
				groupIdx:      gIdx,
				taskGroup:     c.TaskGroup,
				srcDiskUUID:   step.srcDiskUUID,
				dstDiskUUID:   step.dstDiskUUID,
				runItemID:     c.RunItemID,
				episodeID:     c.EpisodeID,
				localRelPath:  c.LocalRelPath,
				fileCount:     c.FileCount,
				expectedBytes: c.ExpectedBytes,
				actualBytes:   effBytes,
			})
			totalBytes += effBytes
		}
	}
	if len(items) == 0 {
		return model.ConsolidationJobTelemetry{}, fmt.Errorf("未找到符合条件的已完成待移动数据")
	}

	now := time.Now()
	disks := make(map[string]*consolidateDiskRuntime, len(diskInfos))
	diskOrder := make([]string, 0, len(diskInfos))
	for _, info := range diskInfos {
		disks[info.diskUUID] = &consolidateDiskRuntime{
			info:        info,
			role:        model.ConsolidateRoleIdle,
			speedMeter:  newSpeedMeter(defaultSpeedWindow, now, 0),
			cachedFree:  info.freeBytes,
			cachedTotal: info.totalBytes,
			spaceAt:     now,
		}
		diskOrder = append(diskOrder, info.diskUUID)
	}

	jobCtx, jobCancel := context.WithCancel(context.Background())
	job := &consolidateJob{
		mgr:           m,
		jobID:         "cjob_" + uuid.NewString(),
		runID:         preview.RunID,
		runName:       preview.RunName,
		parallelPairs: preview.ParallelPairs,
		memBudget:     preview.MemBudgetBytes,
		startedAt:     now,
		startedAtStr:  now.Format(time.RFC3339),
		status:        model.ConsolidateStatusRunning,
		currentStep:   "正在启动内存缓冲跨盘归类流水线",
		disks:         disks,
		diskOrder:     diskOrder,
		groups:        groupRuntimes,
		items:         items,
		changedDisks:  make(map[string]struct{}),
		runCtx:        jobCtx,
		runCancel:     jobCancel,
		totalBytes:    totalBytes,
		totalItems:    int64(len(items)),
		speedMeter:    newSpeedMeter(defaultSpeedWindow, now, 0),
	}
	job.memCond = sync.NewCond(&job.memMu)

	// 发布前按严格锁序 m.mu -> m.consolidator.mu 二次核验停机态与磁盘级跨批次互斥
	m.mu.RLock()
	if m.shuttingDown.Load() {
		m.mu.RUnlock()
		jobCancel()
		return model.ConsolidationJobTelemetry{}, fmt.Errorf("服务正在安全退出，已禁止启动盘间归类")
	}
	if _, active := m.activeRuns[job.runID]; active {
		m.mu.RUnlock()
		jobCancel()
		return model.ConsolidationJobTelemetry{}, fmt.Errorf("该批次正在执行下载中，请先暂停或等待完成后再进行盘间归类")
	}
	if conflictUUID, conflictRun, busy := m.findActiveDownloadConflictLocked(job.runID, diskOrder); busy {
		lbl := disks[conflictUUID].info.label
		m.mu.RUnlock()
		jobCancel()
		return model.ConsolidationJobTelemetry{}, fmt.Errorf("磁盘「%s」正被运行中的下载批次「%s」占用，请先暂停或等待完成后再归类", lbl, conflictRun)
	}
	m.consolidator.mu.Lock()
	if existing := m.consolidator.current; existing != nil {
		existing.mu.Lock()
		st := existing.status
		existing.mu.Unlock()
		if st == model.ConsolidateStatusRunning || st == model.ConsolidateStatusPaused {
			m.consolidator.mu.Unlock()
			m.mu.RUnlock()
			jobCancel()
			return model.ConsolidationJobTelemetry{}, fmt.Errorf("已有进行中或暂停中的归类作业（%s），请先完成或取消", existing.runName)
		}
	}
	m.consolidator.current = job
	m.consolidator.mu.Unlock()
	m.mu.RUnlock()

	job.wg.Add(1)
	go job.execute(jobCtx)
	return job.snapshot(now), nil
}

// PauseConsolidation 暂停当前运行中的归类作业（串行化持 startMu，待收拢与清暂存彻底完成后再切 PAUSED 防止竞态）。
func (m *Manager) PauseConsolidation(ctx context.Context, jobID string) error {
	m.consolidator.startMu.Lock()
	defer m.consolidator.startMu.Unlock()

	job, err := m.lookupConsolidationJob(jobID)
	if err != nil {
		return err
	}
	job.mu.Lock()
	if job.status != model.ConsolidateStatusRunning {
		job.mu.Unlock()
		return nil
	}
	job.currentStep = "正在暂停并清理暂存目录、同步随盘清单..."
	cancel := job.runCancel
	job.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	job.wg.Wait()
	job.cleanupAllStagingAndSyncCSVs(ctx)

	job.mu.Lock()
	job.runCancel = nil
	if job.status == model.ConsolidateStatusRunning {
		job.status = model.ConsolidateStatusPaused
		job.currentStep = "已暂停（已成功条目保留在目标盘，未完成条目仍在源盘）"
	}
	job.mu.Unlock()
	return nil
}

// ResumeConsolidation 继续执行已暂停的归类作业（重新校验停机态、批次活跃态与全部未完成涉及磁盘的身份与挂载路径）。
func (m *Manager) ResumeConsolidation(ctx context.Context, jobID string) error {
	if m.shuttingDown.Load() {
		return fmt.Errorf("服务正在安全退出，已禁止继续盘间归类")
	}
	m.consolidator.startMu.Lock()
	defer m.consolidator.startMu.Unlock()

	job, err := m.lookupConsolidationJob(jobID)
	if err != nil {
		return err
	}
	job.mu.Lock()
	if job.status != model.ConsolidateStatusPaused {
		st := job.status
		job.mu.Unlock()
		return fmt.Errorf("当前归类作业状态为 %s，仅已暂停作业支持继续执行", st)
	}
	neededSet := make(map[string]struct{})
	for _, it := range job.items {
		if it.done {
			continue
		}
		neededSet[it.srcDiskUUID] = struct{}{}
		neededSet[it.dstDiskUUID] = struct{}{}
	}
	neededDisks := make([]string, 0, len(neededSet))
	for du := range neededSet {
		neededDisks = append(neededDisks, du)
	}
	sort.Strings(neededDisks)
	job.mu.Unlock()

	// 逐盘复检在线状态与 .minio_dl_disk.json 身份，自动同步漂移后的挂载点并刷新剩余空间
	type refreshedDiskMeta struct {
		diskUUID     string
		mountPoint   string
		dataRoot     string
		reserveBytes int64
		freeBytes    int64
		totalBytes   int64
		label        string
	}
	refreshed := make([]refreshedDiskMeta, 0, len(neededDisks))
	for _, du := range neededDisks {
		job.mu.Lock()
		drt := job.disks[du]
		var snapInfo consolidateDiskInfo
		if drt != nil {
			snapInfo = drt.info
		}
		job.mu.Unlock()
		if drt == nil {
			return fmt.Errorf("归类作业缺少磁盘运行态: %s", du)
		}

		meta := refreshedDiskMeta{
			diskUUID:     du,
			mountPoint:   snapInfo.mountPoint,
			dataRoot:     snapInfo.dataRoot,
			reserveBytes: snapInfo.reserveBytes,
			freeBytes:    snapInfo.freeBytes,
			totalBytes:   snapInfo.totalBytes,
			label:        snapInfo.label,
		}
		if m.diskMgr != nil {
			online, mp, reason := m.diskMgr.ProbeDiskPresence(ctx, du, snapInfo.mountPoint)
			if !online || mp == "" {
				return fmt.Errorf("磁盘「%s」离线或身份不匹配，无法恢复归类: %s", snapInfo.label, reason)
			}
			meta.mountPoint = mp
			if reg, exists, _ := m.store.GetRegisteredDisk(ctx, du); exists {
				meta.dataRoot = disk.BuildDataRoot(mp, reg.DataSubdir)
				meta.reserveBytes = reg.ReserveBytes
				if reg.Label != "" {
					meta.label = reg.Label
				}
			} else if snapInfo.dataRoot != "" {
				meta.dataRoot = filepath.Join(mp, filepath.Base(snapInfo.dataRoot))
			}
			m.diskMgr.EnsureMountWriteOptimized(mp)
			if sp, sErr := disk.GetDiskSpace(mp); sErr == nil {
				meta.freeBytes = sp.FreeBytes
				meta.totalBytes = sp.TotalBytes
			}
		} else {
			if st, sErr := os.Stat(disk.ToOSSafePath(snapInfo.dataRoot)); sErr != nil || !st.IsDir() {
				return fmt.Errorf("磁盘「%s」数据目录不可访问，无法恢复归类: %s", snapInfo.label, snapInfo.dataRoot)
			}
		}
		refreshed = append(refreshed, meta)
	}

	// 按严格锁序 m.mu -> m.consolidator.mu -> job.mu 二次校验停机态、批次活跃态与磁盘互斥
	m.mu.RLock()
	if m.shuttingDown.Load() {
		m.mu.RUnlock()
		return fmt.Errorf("服务正在安全退出，已禁止继续盘间归类")
	}
	if _, active := m.activeRuns[job.runID]; active {
		m.mu.RUnlock()
		return fmt.Errorf("目标批次正在执行下载中，请先暂停或等待完成后再恢复归类")
	}
	if conflictUUID, conflictRun, busy := m.findActiveDownloadConflictLocked(job.runID, neededDisks); busy {
		lbl := conflictUUID
		if drt := job.disks[conflictUUID]; drt != nil {
			lbl = drt.info.label
		}
		m.mu.RUnlock()
		return fmt.Errorf("磁盘「%s」正被运行中的下载批次「%s」占用，请先暂停或等待完成后再恢复归类", lbl, conflictRun)
	}

	now := time.Now()
	m.consolidator.mu.Lock()
	job.mu.Lock()
	if job.status != model.ConsolidateStatusPaused {
		st := job.status
		job.mu.Unlock()
		m.consolidator.mu.Unlock()
		m.mu.RUnlock()
		return fmt.Errorf("当前归类作业状态为 %s，仅已暂停作业支持继续执行", st)
	}
	for _, meta := range refreshed {
		drt := job.disks[meta.diskUUID]
		if drt == nil {
			continue
		}
		drt.info.mountPoint = meta.mountPoint
		drt.info.dataRoot = meta.dataRoot
		drt.info.reserveBytes = meta.reserveBytes
		drt.info.freeBytes = meta.freeBytes
		drt.info.totalBytes = meta.totalBytes
		if meta.label != "" {
			drt.info.label = meta.label
		}
		drt.mu.Lock()
		drt.cachedFree = meta.freeBytes
		drt.cachedTotal = meta.totalBytes
		drt.spaceAt = now
		drt.mu.Unlock()
	}
	jobCtx, jobCancel := context.WithCancel(context.Background())
	job.runCtx = jobCtx
	job.runCancel = jobCancel
	job.status = model.ConsolidateStatusRunning
	job.currentStep = "正在恢复内存缓冲跨盘归类流水线"
	job.lastError = ""
	job.mu.Unlock()
	m.consolidator.mu.Unlock()
	m.mu.RUnlock()

	job.wg.Add(1)
	go job.execute(jobCtx)
	return nil
}

// CancelConsolidation 取消当前运行中或已暂停的归类作业（串行化持 startMu，待清暂存与清单同步完成后再释放锁并置 CANCELLED）。
func (m *Manager) CancelConsolidation(ctx context.Context, jobID string) error {
	m.consolidator.startMu.Lock()
	defer m.consolidator.startMu.Unlock()

	job, err := m.lookupConsolidationJob(jobID)
	if err != nil {
		return err
	}
	job.mu.Lock()
	if job.status == model.ConsolidateStatusCompleted ||
		job.status == model.ConsolidateStatusCancelled ||
		job.status == model.ConsolidateStatusFailed {
		job.mu.Unlock()
		return nil
	}
	job.currentStep = "正在取消并清理暂存目录、同步随盘清单..."
	cancel := job.runCancel
	job.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	job.wg.Wait()
	job.cleanupAllStagingAndSyncCSVs(ctx)

	job.mu.Lock()
	job.runCancel = nil
	if job.status != model.ConsolidateStatusCompleted {
		job.status = model.ConsolidateStatusCancelled
		job.finishedAtStr = time.Now().Format(time.RFC3339)
		job.currentStep = "已取消（已成功移动的条目完整保留在目标盘，无数据丢失或重复）"
	}
	job.mu.Unlock()
	return nil
}

func (m *Manager) lookupConsolidationJob(jobID string) (*consolidateJob, error) {
	m.consolidator.mu.RLock()
	job := m.consolidator.current
	m.consolidator.mu.RUnlock()
	if job == nil || (jobID != "" && job.jobID != jobID) {
		return nil, fmt.Errorf("未找到指定的归类作业: %s", jobID)
	}
	return job, nil
}

// execute 按不相交磁盘对调度待搬移批次，优先处理数据量少的任务组，并防止乱序抢跑引发空间不足。
func (j *consolidateJob) execute(ctx context.Context) {
	defer j.wg.Done()
	defer j.resetAllDiskRoles()

	execCtx, execCancel := context.WithCancel(ctx)
	defer execCancel()

	// 按 (groupIdx, srcDiskUUID, dstDiskUUID) 聚拢成连续批次，确保单盘顺序读写减少磁头跳转
	type pairBatch struct {
		batchID      int
		groupIdx     int
		taskGroup    string
		srcDiskUUID  string
		dstDiskUUID  string
		items        []*consolidatePlannedItem
		plannedBytes int64
		waitBatchIDs []int
	}
	var batches []*pairBatch
	batchMap := make(map[string]*pairBatch)
	for _, it := range j.items {
		if it.done {
			continue
		}
		key := fmt.Sprintf("%d|%s|%s", it.groupIdx, it.srcDiskUUID, it.dstDiskUUID)
		b, ok := batchMap[key]
		if !ok {
			b = &pairBatch{
				batchID:     len(batches),
				groupIdx:    it.groupIdx,
				taskGroup:   it.taskGroup,
				srcDiskUUID: it.srcDiskUUID,
				dstDiskUUID: it.dstDiskUUID,
			}
			batchMap[key] = b
			batches = append(batches, b)
		}
		b.items = append(b.items, it)
		if it.actualBytes > 0 {
			b.plannedBytes += it.actualBytes
		} else if it.expectedBytes > 0 {
			b.plannedBytes += it.expectedBytes
		}
	}

	if len(batches) == 0 {
		j.finishCompleted()
		return
	}

	// 计算批次级前置腾空依赖：若目标盘累计写入超出其初始物理可用余量，必须等待前序从该盘移出数据的批次先完成
	initPhysByDisk := make(map[string]int64, len(j.disks))
	for du, drt := range j.disks {
		initPhysByDisk[du] = maxInt64Zero(drt.info.freeBytes - drt.info.reserveBytes)
	}
	cumWrite := make(map[string]int64, len(j.disks))
	for i, b := range batches {
		if cumWrite[b.dstDiskUUID]+b.plannedBytes > initPhysByDisk[b.dstDiskUUID] {
			for p := 0; p < i; p++ {
				if batches[p].srcDiskUUID == b.dstDiskUUID {
					b.waitBatchIDs = append(b.waitBatchIDs, batches[p].batchID)
				}
			}
		}
		cumWrite[b.dstDiskUUID] += b.plannedBytes
	}

	var (
		mu         sync.Mutex
		busyDisks  = make(map[string]bool)
		doneBatch  = make(map[int]bool, len(batches))
		pending    = batches
		inFlight   = 0
		firstErr   error
		cond       = sync.NewCond(&mu)
		activeWake = true
	)
	stopWake := context.AfterFunc(execCtx, func() {
		mu.Lock()
		activeWake = false
		cond.Broadcast()
		mu.Unlock()
	})
	defer stopWake()

	for {
		mu.Lock()
		if firstErr != nil || execCtx.Err() != nil {
			for inFlight > 0 {
				cond.Wait()
			}
			mu.Unlock()
			break
		}
		if len(pending) == 0 && inFlight == 0 {
			mu.Unlock()
			j.finishCompleted()
			return
		}

		// 选择最多 parallelPairs 个物理盘互不相交、前置依赖已满足的批次并发执行
		launched := false
		for i := 0; i < len(pending) && inFlight < j.parallelPairs; {
			b := pending[i]
			if busyDisks[b.srcDiskUUID] || busyDisks[b.dstDiskUUID] {
				i++
				continue
			}
			depReady := true
			for _, depID := range b.waitBatchIDs {
				if !doneBatch[depID] {
					depReady = false
					break
				}
			}
			if !depReady {
				i++
				continue
			}
			// 若越过前序受阻批次乱序并发执行，实时确认目标盘物理余量已足够容纳当前整批，杜绝提前写爆
			if i > 0 {
				dstRT := j.disks[b.dstDiskUUID]
				if dstRT != nil && dstRT.info.mountPoint != "" {
					if sp, sErr := disk.GetDiskSpace(dstRT.info.mountPoint); sErr == nil {
						if sp.FreeBytes-dstRT.info.reserveBytes < b.plannedBytes {
							i++
							continue
						}
					}
				}
			}
			pending = append(pending[:i], pending[i+1:]...)
			busyDisks[b.srcDiskUUID] = true
			busyDisks[b.dstDiskUUID] = true
			inFlight++
			launched = true

			batchRef := b
			go func() {
				bErr := j.executePairBatch(execCtx, batchRef.groupIdx, batchRef.taskGroup, batchRef.srcDiskUUID, batchRef.dstDiskUUID, batchRef.items)
				mu.Lock()
				delete(busyDisks, batchRef.srcDiskUUID)
				delete(busyDisks, batchRef.dstDiskUUID)
				if bErr == nil {
					doneBatch[batchRef.batchID] = true
				}
				inFlight--
				if bErr != nil && firstErr == nil && ctx.Err() == nil {
					firstErr = bErr
					// 2 路并发时任一对盘报错立刻取消其余在途批次实现快速失败
					execCancel()
				}
				cond.Broadcast()
				mu.Unlock()
			}()
		}

		if !launched {
			if inFlight > 0 && activeWake {
				cond.Wait()
			} else if inFlight == 0 && len(pending) > 0 && firstErr == nil && ctx.Err() == nil {
				// 兜底防御：若因外部磁盘占用导致实时空间门控暂阻所有越序批次，安全中止以防爆盘
				firstErr = fmt.Errorf("剩余归类批次前置依赖或可用空间未满足，已安全中止以防爆盘")
				mu.Unlock()
				break
			}
		}
		mu.Unlock()
	}

	if firstErr != nil {
		j.cleanupAllStagingAndSyncCSVs(context.Background())
		j.mu.Lock()
		cancel := j.runCancel
		j.runCancel = nil
		if j.status == model.ConsolidateStatusRunning {
			j.status = model.ConsolidateStatusFailed
			j.lastError = firstErr.Error()
			j.currentStep = "归类异常中止：" + firstErr.Error()
			j.finishedAtStr = time.Now().Format(time.RFC3339)
		}
		j.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
}

func (j *consolidateJob) finishCompleted() {
	j.cleanupAllStagingAndSyncCSVs(context.Background())

	var emptied []string
	if j.mgr != nil && j.mgr.store != nil {
		if detail, err := j.mgr.store.GetDownloadRunDetail(context.Background(), j.runID); err == nil {
			for _, d := range detail.Disks {
				if d.AssignedItems != 0 {
					continue
				}
				drt := j.disks[d.DiskUUID]
				if drt != nil && drt.movedOutItems.Load() > 0 {
					emptied = append(emptied, drt.info.label)
				}
			}
		}
	}

	j.mu.Lock()
	cancel := j.runCancel
	j.runCancel = nil
	for _, g := range j.groups {
		if g.doneItems >= g.totalItems {
			g.state = "DONE"
		} else if g.doneItems > 0 {
			g.state = "DONE"
		} else {
			g.state = "SKIPPED"
		}
	}
	j.emptiedDiskLabels = emptied
	if j.status == model.ConsolidateStatusRunning {
		j.status = model.ConsolidateStatusCompleted
		if len(emptied) > 0 {
			j.currentStep = fmt.Sprintf("跨盘归类全部完成，已腾空可复用源盘：%s", strings.Join(emptied, "、"))
		} else {
			j.currentStep = "跨盘归类全部完成，随盘清单与 SQLite 已同步更新"
		}
		j.finishedAtStr = time.Now().Format(time.RFC3339)
	}
	j.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// remainingPlannedInboundBytes 统计本作业尚未完成且目标为 dstUUID 的计划搬移字节，防止协同改派 PENDING 提前吃掉后续计划空间。
func (j *consolidateJob) remainingPlannedInboundBytes(dstUUID string) int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	var remain int64
	for _, it := range j.items {
		if it.done || it.dstDiskUUID != dstUUID {
			continue
		}
		if it.actualBytes > 0 {
			remain += it.actualBytes
		} else if it.expectedBytes > 0 {
			remain += it.expectedBytes
		}
	}
	return remain
}

// episodeCommitOptions 封装单条 Episode 落盘提交所需的目标路径、共享标记与删源回调。
type episodeCommitOptions struct {
	dstFinalDir   string       // 目标盘最终落盘目录路径
	isShared      bool         // 是否被同盘其他未取消批次共享引用（true 则保留源目录）
	enqueueDelete func(string) // 原子提交后投递待删源目录的回调
}

// consolidateStreamProgressWriter 流式归类模式下按分块实时累计源/目标盘速率并响应取消信号。
type consolidateStreamProgressWriter struct {
	dst   io.Writer               // 底层文件写回包装器
	ctx   context.Context         // 批次可取消上下文
	job   *consolidateJob         // 所属归类作业
	srcRT *consolidateDiskRuntime // 源盘运行态
	dstRT *consolidateDiskRuntime // 目标盘运行态
}

// Write 先响应取消信号再写入底层文件，并实时更新源盘、目标盘与作业级速率统计。
func (w *consolidateStreamProgressWriter) Write(p []byte) (int, error) {
	if w.ctx != nil && w.ctx.Err() != nil {
		return 0, w.ctx.Err()
	}
	n, err := w.dst.Write(p)
	if n > 0 {
		nb := int64(n)
		if w.srcRT != nil {
			w.srcRT.transferBytes.Add(nb)
		}
		if w.dstRT != nil {
			w.dstRT.transferBytes.Add(nb)
		}
		if w.job != nil {
			w.job.transferBytes.Add(nb)
		}
	}
	return n, err
}

// reserveMemQuota 在全局归类内存预算内原子预留配额；紧张时阻塞等待写端释放缓冲，并响应 batchCtx 取消即刻唤醒。
// 通过 memReserved 在锁内串行化记账，杜绝 2 路并发读协程同时通过检查而突破预算上限。
func (j *consolidateJob) reserveMemQuota(ctx context.Context, needBytes int64) error {
	if needBytes <= 0 || j.memBudget <= 0 || j.memCond == nil {
		return ctx.Err()
	}
	stopWake := context.AfterFunc(ctx, func() {
		j.memMu.Lock()
		j.memCond.Broadcast()
		j.memMu.Unlock()
	})
	defer stopWake()

	j.memMu.Lock()
	defer j.memMu.Unlock()
	for j.memReserved > 0 && j.memReserved+needBytes > j.memBudget && ctx.Err() == nil {
		j.memCond.Wait()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	j.memReserved += needBytes
	return nil
}

// executePairBatch 对单对不相交的 (源盘 -> 目标盘) 执行「突发读入内存 -> 顺序暂存落盘 -> 原子重命名提交 -> 串行删源」。
func (j *consolidateJob) executePairBatch(
	ctx context.Context,
	groupIdx int,
	taskGroup string,
	srcUUID, dstUUID string,
	items []*consolidatePlannedItem,
) error {
	srcRT := j.disks[srcUUID]
	dstRT := j.disks[dstUUID]
	if srcRT == nil || dstRT == nil {
		return fmt.Errorf("未找到源或目标磁盘运行态: src=%s dst=%s", srcUUID, dstUUID)
	}

	batchCtx, batchCancel := context.WithCancel(ctx)
	defer batchCancel()

	j.mu.Lock()
	if groupIdx >= 0 && groupIdx < len(j.groups) {
		j.groups[groupIdx].state = "RUNNING"
	}
	j.currentStep = fmt.Sprintf("正在归类任务「%s」：%s -> %s", taskGroup, srcRT.info.label, dstRT.info.label)
	j.mu.Unlock()

	// 同组共享一份其他未取消批次引用集合，避免搬移时误删同盘多批次共用目录
	sharedPaths, _ := j.mgr.store.ListOtherRunCompletedRelPaths(batchCtx, j.runID, srcUUID)

	payloadCh := make(chan bufferedEpisodePayload, 2)
	deleteCh := make(chan string, 4)
	var readErr error
	var parentDirsMu sync.Mutex
	parentDirs := make(map[string]struct{})
	recordParent := func(srcDir string) {
		parentDirsMu.Lock()
		parentDirs[filepath.Dir(srcDir)] = struct{}{}
		parentDirsMu.Unlock()
	}
	enqueueDelete := func(srcDir string) {
		select {
		case deleteCh <- srcDir:
		default:
			_ = os.RemoveAll(disk.ToOSSafePath(srcDir))
			recordParent(srcDir)
		}
	}

	// 源盘独占读协程：监听局部 batchCtx，写端报错时可立即取消并防止 payloadCh 永久阻塞死锁
	var readerWG sync.WaitGroup
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		defer close(payloadCh)
		drainPendingDeletes := func() {
			for {
				select {
				case oldDir := <-deleteCh:
					_ = os.RemoveAll(disk.ToOSSafePath(oldDir))
					recordParent(oldDir)
				default:
					return
				}
			}
		}

		for _, it := range items {
			drainPendingDeletes()
			if batchCtx.Err() != nil {
				return
			}
			srcDir, pErr := resolveSafeEpisodeDir(srcRT.info.dataRoot, it.localRelPath)
			if pErr != nil {
				readErr = fmt.Errorf("源路径非法(%s): %w", it.localRelPath, pErr)
				batchCancel()
				return
			}
			srcRT.setStatus(model.ConsolidateRoleReading, taskGroup, it.localRelPath, srcDir, dstRT.info.label)
			payload, rErr := j.readEpisodeToMemory(batchCtx, it, srcDir)
			if rErr != nil {
				if batchCtx.Err() == nil {
					readErr = rErr
				}
				return
			}
			select {
			case payloadCh <- payload:
			case <-batchCtx.Done():
				j.releasePayloadMemory(&payload)
				return
			}
		}
		// 全部读取结束后冲刷待删源目录队列
		drainPendingDeletes()
	}()

	var writeErr error
	for payload := range payloadCh {
		if batchCtx.Err() != nil {
			j.releasePayloadMemory(&payload)
			continue
		}
		dstFinalDir, pErr := resolveSafeEpisodeDir(dstRT.info.dataRoot, payload.item.localRelPath)
		if pErr != nil {
			j.releasePayloadMemory(&payload)
			writeErr = fmt.Errorf("目标路径非法(%s): %w", payload.item.localRelPath, pErr)
			batchCancel()
			break
		}
		dstRT.setStatus(model.ConsolidateRoleWriting, taskGroup, payload.item.localRelPath, dstFinalDir, srcRT.info.label)

		_, isShared := sharedPaths[payload.item.localRelPath]
		writtenFiles, writtenBytes, wErr := j.writeAndCommitEpisode(batchCtx, srcRT, dstRT, &payload, episodeCommitOptions{
			dstFinalDir:   dstFinalDir,
			isShared:      isShared,
			enqueueDelete: enqueueDelete,
		})
		j.releasePayloadMemory(&payload)
		if wErr != nil {
			if batchCtx.Err() == nil {
				writeErr = wErr
			}
			batchCancel()
			break
		}

		j.mu.Lock()
		payload.item.done = true
		payload.item.fileCount = writtenFiles
		payload.item.actualBytes = writtenBytes
		j.changedDisks[srcUUID] = struct{}{}
		j.changedDisks[dstUUID] = struct{}{}
		if groupIdx >= 0 && groupIdx < len(j.groups) {
			j.groups[groupIdx].doneItems++
			j.groups[groupIdx].doneBytes += writtenBytes
		}
		j.mu.Unlock()

		j.doneItems.Add(1)
		j.doneBytes.Add(writtenBytes)
		srcRT.movedOutItems.Add(1)
		srcRT.movedOutBytes.Add(writtenBytes)
		dstRT.movedInItems.Add(1)
		dstRT.movedInBytes.Add(writtenBytes)
	}

	// 任何提前退出均先取消读协程并彻底排空 payloadCh 释放内存缓冲，杜绝死锁与内存泄漏
	batchCancel()
	for leftover := range payloadCh {
		j.releasePayloadMemory(&leftover)
	}
	readerWG.Wait()

	// 收尾冲刷任何剩余未删源目录，确保绝不留下双份重复
	for {
		select {
		case oldDir := <-deleteCh:
			_ = os.RemoveAll(disk.ToOSSafePath(oldDir))
			recordParent(oldDir)
		default:
			goto deletesDone
		}
	}
deletesDone:
	if len(parentDirs) > 0 {
		dirs := make([]string, 0, len(parentDirs))
		for d := range parentDirs {
			dirs = append(dirs, d)
		}
		sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
		for _, d := range dirs {
			cleanupEmptyParentsUpToRoot(d, srcRT.info.dataRoot)
		}
	}

	srcRT.setIdle()
	dstRT.setIdle()

	if writeErr != nil {
		return writeErr
	}
	if readErr != nil {
		return readErr
	}

	// 本组源盘已完成项全部搬空后，按目标盘真实可用预算（严格扣除本作业后续仍计划移入该盘的字节）协同改派源盘同组未下载 PENDING 条目
	if ctx.Err() == nil && j.mgr != nil && j.mgr.store != nil {
		if sp, sErr := disk.GetDiskSpace(dstRT.info.mountPoint); sErr == nil {
			activePending, _ := j.mgr.store.GetRunActivePendingStatsByDisk(ctx, j.runID)
			plannedInbound := j.remainingPlannedInboundBytes(dstUUID)
			budget := sp.FreeBytes - dstRT.info.reserveBytes - activePending[dstUUID].ExpectedBytes - plannedInbound
			if budget > 0 {
				movedPending, _, rErr := j.mgr.store.ReassignPendingGroupItemsOnConsolidate(ctx, sqlite.ReassignPendingGroupInput{
					RunID:            j.runID,
					TaskGroup:        taskGroup,
					SrcDiskUUID:      srcUUID,
					DstDiskUUID:      dstUUID,
					DstMountPoint:    dstRT.info.mountPoint,
					DstDataRoot:      dstRT.info.dataRoot,
					MaxExpectedBytes: budget,
				})
				if rErr == nil && movedPending > 0 {
					j.mu.Lock()
					j.changedDisks[srcUUID] = struct{}{}
					j.changedDisks[dstUUID] = struct{}{}
					j.mu.Unlock()
				}
			}
		}
	}

	j.mu.Lock()
	if groupIdx >= 0 && groupIdx < len(j.groups) && j.groups[groupIdx].doneItems >= j.groups[groupIdx].totalItems {
		j.groups[groupIdx].state = "DONE"
	}
	j.mu.Unlock()
	return nil
}

// readEpisodeToMemory 将源盘 Episode 目录在全局内存配额内顺序读入池化缓冲；超大单条自动切换流式传输防止 OOM。
func (j *consolidateJob) readEpisodeToMemory(
	ctx context.Context,
	it *consolidatePlannedItem,
	srcDir string,
) (bufferedEpisodePayload, error) {
	payload := bufferedEpisodePayload{
		item:   it,
		srcDir: srcDir,
	}
	safeSrc := disk.ToOSSafePath(srcDir)
	st, err := os.Stat(safeSrc)
	if err != nil || !st.IsDir() {
		return payload, fmt.Errorf("源盘未找到已完成目录(%s): %w", srcDir, err)
	}

	type fileEntry struct {
		relPath string
		absPath string
		size    int64
		mode    fs.FileMode
	}
	var entries []fileEntry
	var totalBytes int64
	if wErr := filepath.WalkDir(safeSrc, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return iErr
		}
		rel, rErr := filepath.Rel(safeSrc, p)
		if rErr != nil {
			return rErr
		}
		entries = append(entries, fileEntry{
			relPath: rel,
			absPath: p,
			size:    info.Size(),
			mode:    info.Mode(),
		})
		totalBytes += info.Size()
		return nil
	}); wErr != nil {
		return payload, wErr
	}
	payload.totalBytes = totalBytes

	// 单条 Episode 不超过归类内存预算上限时进入内存缓冲，超出上限自动降级为大块流式读写以防 OOM
	memLimit := j.memBudget
	if memLimit <= 0 {
		memLimit = consolidateMinMemBudget
	}
	if totalBytes > memLimit {
		payload.streamMode = true
		payload.streamFiles = make([]string, 0, len(entries))
		for _, e := range entries {
			payload.streamFiles = append(payload.streamFiles, e.relPath)
		}
		return payload, nil
	}

	// 全局有界内存背压预留，避免多对并发与通道缓冲叠加突破预算上限
	if totalBytes > 0 {
		if wErr := j.reserveMemQuota(ctx, totalBytes); wErr != nil {
			return payload, wErr
		}
		payload.reservedBytes = totalBytes
	}

	payload.files = make([]bufferedEpisodeFile, 0, len(entries))
	srcRT := j.disks[it.srcDiskUUID]
	for _, e := range entries {
		if ctx.Err() != nil {
			j.releasePayloadMemory(&payload)
			return payload, ctx.Err()
		}
		bf := bufferedEpisodeFile{
			relPath: e.relPath,
			size:    e.size,
			mode:    e.mode,
		}
		if e.size > 0 {
			f, oErr := os.Open(e.absPath)
			if oErr != nil {
				j.releasePayloadMemory(&payload)
				return payload, fmt.Errorf("打开源文件失败(%s): %w", e.absPath, oErr)
			}
			rem := e.size
			for rem > 0 {
				if ctx.Err() != nil {
					_ = f.Close()
					j.releasePayloadMemory(&payload)
					return payload, ctx.Err()
				}
				chunkSz := int64(consolidateStreamBufSz)
				if rem < chunkSz {
					chunkSz = rem
				}
				// 仅满 4 MiB 大块从复用池借出，小文件与尾块精确按需分配，避免几十个几 KB 元数据文件放大为数百 MiB 堆占用
				var rawPtr *[]byte
				var buf []byte
				var allocBytes int64
				if chunkSz == int64(consolidateStreamBufSz) {
					rawPtr = acquireConsolidateChunk()
					buf = (*rawPtr)[:chunkSz]
					allocBytes = int64(cap(*rawPtr))
				} else {
					buf = make([]byte, chunkSz)
					allocBytes = chunkSz
				}
				n, rErr := io.ReadFull(f, buf)
				if n > 0 {
					bf.chunks = append(bf.chunks, pooledEpisodeChunk{
						data:       buf[:n],
						raw:        rawPtr,
						allocBytes: allocBytes,
					})
					j.memUsed.Add(allocBytes)
					j.transferBytes.Add(int64(n))
					if srcRT != nil {
						srcRT.transferBytes.Add(int64(n))
					}
					rem -= int64(n)
				} else {
					releaseConsolidateChunk(rawPtr)
				}
				if rErr != nil && rErr != io.EOF && rErr != io.ErrUnexpectedEOF {
					_ = f.Close()
					j.releasePayloadMemory(&payload)
					return payload, fmt.Errorf("读取源文件失败(%s): %w", e.absPath, rErr)
				}
				if rErr == io.EOF || rErr == io.ErrUnexpectedEOF {
					break
				}
			}
			disk.FinishFileWriteback(f, e.size, false)
			_ = f.Close()
		}
		payload.files = append(payload.files, bf)
	}
	return payload, nil
}

func (j *consolidateJob) releasePayloadMemory(payload *bufferedEpisodePayload) {
	if payload == nil {
		return
	}
	var freed int64
	for i := range payload.files {
		for k := range payload.files[i].chunks {
			alloc := payload.files[i].chunks[k].allocBytes
			if alloc <= 0 {
				alloc = int64(len(payload.files[i].chunks[k].data))
			}
			freed += alloc
			releaseConsolidateChunk(payload.files[i].chunks[k].raw)
			payload.files[i].chunks[k].data = nil
			payload.files[i].chunks[k].raw = nil
			payload.files[i].chunks[k].allocBytes = 0
		}
		payload.files[i].chunks = nil
	}
	payload.files = nil
	if freed > 0 {
		addClampedAtomic(&j.memUsed, -freed)
	}
	if payload.reservedBytes > 0 || freed > 0 {
		j.memMu.Lock()
		if payload.reservedBytes > 0 {
			j.memReserved -= payload.reservedBytes
			if j.memReserved < 0 {
				j.memReserved = 0
			}
			payload.reservedBytes = 0
		}
		if j.memCond != nil {
			j.memCond.Broadcast()
		}
		j.memMu.Unlock()
	}
}

// writeAndCommitEpisode 执行「写同盘暂存+Fsync -> 不可中断原子重命名 -> SQLite 审计提交 -> 异步/串行删源」。
func (j *consolidateJob) writeAndCommitEpisode(
	ctx context.Context,
	srcRT, dstRT *consolidateDiskRuntime,
	payload *bufferedEpisodePayload,
	opts episodeCommitOptions,
) (int, int64, error) {
	dstFinalDir := opts.dstFinalDir
	sp, sErr := disk.GetDiskSpace(dstRT.info.mountPoint)
	if sErr != nil {
		return 0, 0, fmt.Errorf("检查目标盘空间失败(%s): %w", dstRT.info.label, sErr)
	}
	if sp.FreeBytes < payload.totalBytes+dstRT.info.reserveBytes {
		return 0, 0, fmt.Errorf("目标盘「%s」剩余空间不足（可用 %s，需要 %s + 预留 %s）",
			dstRT.info.label, formatHumanBytes(sp.FreeBytes), formatHumanBytes(payload.totalBytes), formatHumanBytes(dstRT.info.reserveBytes))
	}

	safeRun := disk.SanitizePathSegment(j.runID, 64)
	stageDir := filepath.Join(dstRT.info.dataRoot, consolidateStageDirName, safeRun, fmt.Sprintf("item_%d", payload.item.runItemID))
	safeStage := disk.ToOSSafePath(stageDir)
	_ = os.RemoveAll(safeStage)
	if err := os.MkdirAll(safeStage, 0o755); err != nil {
		return 0, 0, fmt.Errorf("创建目标暂存目录失败: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(safeStage)
		}
	}()

	var writtenFiles int
	var writtenBytes int64
	if payload.streamMode {
		copyBufPtr := acquireConsolidateChunk()
		defer releaseConsolidateChunk(copyBufPtr)
		copyBuf := *copyBufPtr
		for _, rel := range payload.streamFiles {
			if ctx.Err() != nil {
				return 0, 0, ctx.Err()
			}
			srcPath := disk.ToOSSafePath(filepath.Join(payload.srcDir, rel))
			dstPath := disk.ToOSSafePath(filepath.Join(stageDir, rel))
			if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
				return 0, 0, err
			}
			sf, err := os.Open(srcPath)
			if err != nil {
				return 0, 0, err
			}
			df, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				_ = sf.Close()
				return 0, 0, err
			}
			wb := disk.NewFileWriteback(df, disk.SerialWritebackWindowBytes)
			pw := &consolidateStreamProgressWriter{
				dst:   wb,
				ctx:   ctx,
				job:   j,
				srcRT: srcRT,
				dstRT: dstRT,
			}
			n, cErr := io.CopyBuffer(pw, sf, copyBuf)
			syncErr := df.Sync()
			wb.Finish(syncErr == nil)
			_ = sf.Close()
			closeErr := df.Close()
			if cErr != nil {
				return 0, 0, cErr
			}
			if syncErr != nil {
				return 0, 0, syncErr
			}
			if closeErr != nil {
				return 0, 0, closeErr
			}
			writtenFiles++
			writtenBytes += n
		}
	} else {
		for _, bf := range payload.files {
			if ctx.Err() != nil {
				return 0, 0, ctx.Err()
			}
			dstPath := disk.ToOSSafePath(filepath.Join(stageDir, bf.relPath))
			if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
				return 0, 0, err
			}
			mode := bf.mode.Perm()
			if mode == 0 {
				mode = 0o644
			}
			df, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return 0, 0, err
			}
			wb := disk.NewFileWriteback(df, disk.SerialWritebackWindowBytes)
			var fileWritten int64
			var wErr error
			for _, chunk := range bf.chunks {
				n, err := wb.Write(chunk.data)
				fileWritten += int64(n)
				if err != nil {
					wErr = err
					break
				}
				dstRT.transferBytes.Add(int64(n))
			}
			syncErr := df.Sync()
			wb.Finish(syncErr == nil)
			closeErr := df.Close()
			if wErr != nil {
				return 0, 0, wErr
			}
			if syncErr != nil {
				return 0, 0, syncErr
			}
			if closeErr != nil {
				return 0, 0, closeErr
			}
			if fileWritten != bf.size {
				return 0, 0, fmt.Errorf("写入字节不一致(%s): 预期 %d 实际 %d", bf.relPath, bf.size, fileWritten)
			}
			writtenFiles++
			writtenBytes += fileWritten
		}
	}

	if writtenBytes != payload.totalBytes {
		return 0, 0, fmt.Errorf("Episode 写入总字节校验不一致(%s): 预期 %d 实际 %d", payload.item.localRelPath, payload.totalBytes, writtenBytes)
	}

	// 进入不可分割原子提交窗口（屏蔽暂停/取消中断，耗时仅毫秒级）
	if err := os.MkdirAll(disk.ToOSSafePath(filepath.Dir(dstFinalDir)), 0o755); err != nil {
		return 0, 0, err
	}
	if st, sErr := os.Lstat(disk.ToOSSafePath(dstFinalDir)); sErr == nil {
		if st.IsDir() {
			return 0, 0, fmt.Errorf("目标盘已存在同名目录，已中止以防覆盖: %s", dstFinalDir)
		}
		return 0, 0, fmt.Errorf("目标盘目标路径已存在同名文件，已中止以防覆盖: %s", dstFinalDir)
	}
	if err := disk.RenameWithRetry(stageDir, dstFinalDir); err != nil {
		return 0, 0, fmt.Errorf("同盘原子重命名失败(%s): %w", dstFinalDir, err)
	}
	committed = true

	// 使用不可取消上下文原子更新 SQLite 归属、绑定盘统计与移动审计日志
	if err := j.mgr.store.CommitConsolidatedEpisodeMove(context.Background(), sqlite.CommitEpisodeMoveInput{
		JobID:         j.jobID,
		RunID:         j.runID,
		RunItemID:     payload.item.runItemID,
		TaskGroup:     payload.item.taskGroup,
		LocalRelPath:  payload.item.localRelPath,
		SrcDiskUUID:   srcRT.info.diskUUID,
		DstDiskUUID:   dstRT.info.diskUUID,
		DstMountPoint: dstRT.info.mountPoint,
		DstDataRoot:   dstRT.info.dataRoot,
		FileCount:     writtenFiles,
		ActualBytes:   writtenBytes,
		ExpectedBytes: payload.item.expectedBytes,
	}); err != nil {
		return 0, 0, fmt.Errorf("提交归类数据库事务失败: %w", err)
	}

	// 若未被同盘其他未取消批次共享引用，交由源盘读协程紧接下一轮串行删除源目录（队列满则同步删除并记录父目录）
	if !opts.isShared && opts.enqueueDelete != nil {
		opts.enqueueDelete(payload.srcDir)
	}
	return writtenFiles, writtenBytes, nil
}

// cleanupAllStagingAndSyncCSVs 清理全部参与盘的 .consolidate_staging 残片并原子刷新变动盘的随盘 manifest_<run_id>.csv。
func (j *consolidateJob) cleanupAllStagingAndSyncCSVs(ctx context.Context) {
	safeRun := disk.SanitizePathSegment(j.runID, 64)
	for _, du := range j.diskOrder {
		drt := j.disks[du]
		if drt == nil || drt.info.dataRoot == "" {
			continue
		}
		stageRoot := filepath.Join(drt.info.dataRoot, consolidateStageDirName)
		_ = os.RemoveAll(disk.ToOSSafePath(filepath.Join(stageRoot, safeRun)))
		_ = os.Remove(disk.ToOSSafePath(stageRoot))
	}

	j.mu.Lock()
	changed := make([]string, 0, len(j.changedDisks))
	for du := range j.changedDisks {
		changed = append(changed, du)
	}
	j.mu.Unlock()

	for _, du := range changed {
		drt := j.disks[du]
		if drt == nil || drt.info.dataRoot == "" {
			continue
		}
		writer := NewDiskCSVWriter(drt.info.dataRoot, j.runID)
		exported, err := writer.ExportAtomicFromStore(context.Background(), j.mgr.store, j.runID, du)
		if err == nil && exported == 0 {
			// 源盘数据已被彻底移空时移除旧随盘 CSV
			_ = os.Remove(disk.ToOSSafePath(writer.FilePath()))
		}
	}
	if len(changed) > 0 && j.mgr != nil && j.mgr.store != nil {
		if detail, err := j.mgr.store.GetDownloadRunDetail(ctx, j.runID); err == nil {
			_ = j.mgr.store.SyncDownloadRunStats(context.Background(), j.runID, detail.Run.Status, detail.Run.LastError, false)
		}
	}
}

func (j *consolidateJob) resetAllDiskRoles() {
	for _, du := range j.diskOrder {
		if drt := j.disks[du]; drt != nil {
			drt.setIdle()
		}
	}
}

func (d *consolidateDiskRuntime) setStatus(role, taskGroup, relPath, fullPath, peerLabel string) {
	d.mu.Lock()
	d.role = role
	d.currentTask = taskGroup
	d.currentRel = relPath
	d.currentFull = fullPath
	d.peerLabel = peerLabel
	d.mu.Unlock()
}

func (d *consolidateDiskRuntime) setIdle() {
	d.mu.Lock()
	d.role = model.ConsolidateRoleIdle
	d.currentTask = ""
	d.currentRel = ""
	d.currentFull = ""
	d.peerLabel = ""
	d.mu.Unlock()
}

func (j *consolidateJob) snapshot(now time.Time) model.ConsolidationJobTelemetry {
	j.mu.Lock()
	status := j.status
	curStep := j.currentStep
	lastErr := j.lastError
	finStr := j.finishedAtStr
	emptied := append([]string(nil), j.emptiedDiskLabels...)
	groups := make([]model.ConsolidationGroupProgress, 0, len(j.groups))
	doneGroups := 0
	for _, g := range j.groups {
		if g.state == "DONE" {
			doneGroups++
		}
		groups = append(groups, model.ConsolidationGroupProgress{
			TaskGroup:   g.taskGroup,
			TargetLabel: g.targetLabel,
			State:       g.state,
			TotalItems:  g.totalItems,
			DoneItems:   g.doneItems,
			TotalBytes:  g.totalBytes,
			DoneBytes:   g.doneBytes,
		})
	}
	order := append([]string(nil), j.diskOrder...)
	j.mu.Unlock()

	disks := make([]model.ConsolidationDiskTelemetry, 0, len(order))
	for _, du := range order {
		drt := j.disks[du]
		if drt == nil {
			continue
		}
		drt.mu.Lock()
		role := drt.role
		curTask := drt.currentTask
		curRel := drt.currentRel
		curFull := drt.currentFull
		peer := drt.peerLabel
		freeB := drt.cachedFree
		totalB := drt.cachedTotal
		needSpace := drt.spaceAt.IsZero() || now.Sub(drt.spaceAt) >= diskSpaceCacheTTL
		drt.mu.Unlock()

		if needSpace && drt.info.mountPoint != "" {
			if sp, sErr := disk.GetDiskSpace(drt.info.mountPoint); sErr == nil {
				freeB = sp.FreeBytes
				totalB = sp.TotalBytes
				drt.mu.Lock()
				drt.cachedFree = freeB
				drt.cachedTotal = totalB
				drt.spaceAt = now
				drt.mu.Unlock()
			}
		}
		spd := 0.0
		if status == model.ConsolidateStatusRunning {
			spd = drt.speedMeter.Sample(now, drt.transferBytes.Load())
		} else {
			drt.speedMeter.Reset(now, drt.transferBytes.Load())
		}
		disks = append(disks, model.ConsolidationDiskTelemetry{
			DiskUUID:        drt.info.diskUUID,
			Label:           drt.info.label,
			MountPoint:      drt.info.mountPoint,
			MediaType:       drt.info.mediaType,
			Role:            role,
			CurrentTask:     curTask,
			CurrentRelPath:  curRel,
			CurrentFullPath: curFull,
			PeerDiskLabel:   peer,
			SpeedMBps:       spd,
			MovedInItems:    drt.movedInItems.Load(),
			MovedInBytes:    drt.movedInBytes.Load(),
			MovedOutItems:   drt.movedOutItems.Load(),
			MovedOutBytes:   drt.movedOutBytes.Load(),
			FreeBytes:       freeB,
			TotalBytes:      totalB,
		})
	}

	speed := 0.0
	if status == model.ConsolidateStatusRunning {
		speed = j.speedMeter.Sample(now, j.transferBytes.Load())
	} else {
		j.speedMeter.Reset(now, j.transferBytes.Load())
	}
	doneB := j.doneBytes.Load()
	var eta int64 = -1
	if status == model.ConsolidateStatusRunning && speed > 0.1 && j.totalBytes > doneB {
		eta = int64(float64(j.totalBytes-doneB) / (1024.0 * 1024.0) / speed)
	} else if doneB >= j.totalBytes && j.totalBytes > 0 {
		eta = 0
	}

	return model.ConsolidationJobTelemetry{
		JobID:          j.jobID,
		RunID:          j.runID,
		RunName:        j.runName,
		Status:         status,
		TotalGroups:    len(groups),
		DoneGroups:     doneGroups,
		TotalItems:     j.totalItems,
		DoneItems:      j.doneItems.Load(),
		TotalBytes:     j.totalBytes,
		DoneBytes:      doneB,
		MemUsedBytes:   j.memUsed.Load(),
		MemBudgetBytes: j.memBudget,
		SpeedMBps:      speed,
		ETASeconds:     eta,
		CurrentStep:    curStep,
		LastError:      lastErr,
		StartedAt:         j.startedAtStr,
		FinishedAt:        finStr,
		EmptiedDiskLabels: emptied,
		Disks:             disks,
		Groups:            groups,
	}
}
