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
	consolidateMaxMemBudget = 1024 * 1024 * 1024
)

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
	usableBytes  int64  // 当前可用写入预算字节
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

// bufferedEpisodeFile 读入内存缓冲的单文件元数据与分块切片。
type bufferedEpisodeFile struct {
	relPath string   // 相对 Episode 目录的路径
	size    int64    // 文件总字节数
	mode    fs.FileMode // 文件权限模式
	chunks  [][]byte // 内存分块数据（流式兜底路径下为空）
}

// bufferedEpisodePayload 供源盘读协程传递给目标盘写协程的单条 Episode 载荷。
type bufferedEpisodePayload struct {
	item        *consolidatePlannedItem // 对应计划项
	srcDir      string                  // 源盘 Episode 完整目录
	files       []bufferedEpisodeFile   // 已读入内存的文件列表
	totalBytes  int64                   // 本条实际字节总量
	streamMode  bool                    // 超出半数内存预算时降级为大块流式读写
	streamFiles []string                // 流式模式相对路径列表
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
	startedAt     time.Time
	startedAtStr  string

	mu            sync.Mutex
	status        string
	currentStep   string
	lastError     string
	finishedAtStr string
	disks         map[string]*consolidateDiskRuntime
	diskOrder     []string
	groups        []*consolidateGroupRuntime
	items         []*consolidatePlannedItem
	changedDisks  map[string]struct{}
	runCtx        context.Context
	runCancel     context.CancelFunc
	wg            sync.WaitGroup
	doneBytes     atomic.Int64
	doneItems     atomic.Int64
	totalBytes    int64
	totalItems    int64
	speedMeter    *speedMeter
	transferBytes atomic.Int64
}

// consolidateCoordinator 全局归类作业协调器（同一时刻最多运行或挂起 1 个归类作业，避免磁头争抢）。
type consolidateCoordinator struct {
	mu      sync.RWMutex
	current *consolidateJob
}

func newConsolidateCoordinator() *consolidateCoordinator {
	return &consolidateCoordinator{}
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

// defaultConsolidateMemBudget 根据宿主物理内存计算归类缓冲内存预算（256 MiB ~ 1 GiB）。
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

// PlanConsolidation 基于在线盘当前已完成分布生成「优先搬移数据量最少任务」的空间安全归类计划。
func (m *Manager) PlanConsolidation(ctx context.Context, req model.ConsolidatePlanRequest) (model.ConsolidatePlanPreview, error) {
	preview, _, _, err := m.buildConsolidationPlan(ctx, req, nil)
	return preview, err
}

func (m *Manager) buildConsolidationPlan(
	ctx context.Context,
	req model.ConsolidatePlanRequest,
	selectedFilter []string,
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
		sp, sErr := disk.GetDiskSpace(loc.mountPoint)
		if sErr != nil {
			offlineSkipped = append(offlineSkipped, loc.label)
			continue
		}
		var reserve int64
		if reg, exists, _ := m.store.GetRegisteredDisk(ctx, loc.diskUUID); exists {
			reserve = reg.ReserveBytes
		}
		usable := sp.FreeBytes - reserve
		if usable < 0 {
			usable = 0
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
			usableBytes:  usable,
		}
		diskByUUID[info.diskUUID] = info
		diskInfos = append(diskInfos, info)
	}

	// 追加用户额外勾选的承接盘（防重复挂载点）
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
		mk := normalizeMountKey(rv.MountPoint)
		if prevLbl, dup := seenMount[mk]; dup {
			return model.ConsolidatePlanPreview{}, nil, nil, fmt.Errorf("额外磁盘「%s」与「%s」挂载点重复", rv.Label, prevLbl)
		}
		seenMount[mk] = rv.Label
		info := consolidateDiskInfo{
			diskUUID:     rv.DiskUUID,
			label:        rv.Label,
			mountPoint:   rv.MountPoint,
			dataRoot:     rv.DataRoot,
			mediaType:    rv.MediaType,
			isExtraDisk:  true,
			totalBytes:   rv.TotalBytes,
			freeBytes:    rv.FreeBytes,
			reserveBytes: rv.ReserveBytes,
			usableBytes:  rv.UsableBytes,
		}
		diskByUUID[info.diskUUID] = info
		diskInfos = append(diskInfos, info)
	}

	stats, err := m.store.ListCompletedGroupStatsByDisk(ctx, req.RunID)
	if err != nil {
		return model.ConsolidatePlanPreview{}, nil, nil, err
	}

	type groupDiskSlice struct {
		diskUUID string
		items    int64
		bytes    int64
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
		g.slices[st.DiskUUID] = &groupDiskSlice{
			diskUUID: st.DiskUUID,
			items:    st.ItemCount,
			bytes:    st.TotalBytes,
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

	// 初始化模拟剩余空间水位
	simFree := make(map[string]int64, len(diskInfos))
	for _, d := range diskInfos {
		simFree[d.diskUUID] = d.usableBytes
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
				if simFree[d.diskUUID] < needMove {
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

		// 按源盘碎片字节量升序生成移动步骤，并在模拟水位中逐步释放源盘空间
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
		for _, sl := range srcList {
			planSources = append(planSources, model.ConsolidateGroupSourceSlice{
				SrcDiskUUID:  sl.diskUUID,
				SrcDiskLabel: diskByUUID[sl.diskUUID].label,
				ItemCount:    sl.items,
				TotalBytes:   sl.bytes,
			})
			moveSteps = append(moveSteps, consolidateMoveStep{
				taskGroup:   bestGroup.taskGroup,
				srcDiskUUID: sl.diskUUID,
				dstDiskUUID: bestTarget,
				itemCount:   sl.items,
				totalBytes:  sl.bytes,
			})
			simFree[bestTarget] -= sl.bytes
			simFree[sl.diskUUID] += sl.bytes
			delete(bestGroup.slices, sl.diskUUID)
		}
		bestGroup.slices[bestTarget] = &groupDiskSlice{
			diskUUID: bestTarget,
			items:    bestGroup.totalItems,
			bytes:    bestGroup.totalBytes,
		}
		plannedGroups = append(plannedGroups, model.ConsolidateGroupPlan{
			TaskGroup:      bestGroup.taskGroup,
			TotalItems:     bestGroup.totalItems,
			TotalBytes:     bestGroup.totalBytes,
			OriginalDisks:  len(srcList) + 1,
			TargetDiskUUID: bestTarget,
			TargetLabel:    diskByUUID[bestTarget].label,
			MoveItems:      bestMoveItems,
			MoveBytes:      bestMoveBytes,
			FullyMerged:    true,
			Sources:        planSources,
		})
	}

	// 第二阶段：对受单盘容量上限无法 100% 合一的超大拆分组，按碎片由小到大尽力并入持有份额最多的可容纳目标盘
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
		slices := make([]*groupDiskSlice, 0, len(g.slices))
		for _, sl := range g.slices {
			slices = append(slices, sl)
		}
		sort.Slice(slices, func(i, j int) bool {
			return slices[i].bytes > slices[j].bytes
		})
		target := slices[0].diskUUID
		var movedBytes, movedItems int64
		planSources := make([]model.ConsolidateGroupSourceSlice, 0)
		// 从最小碎片开始往主盘并入
		for i := len(slices) - 1; i >= 1; i-- {
			sl := slices[i]
			if simFree[target] >= sl.bytes {
				planSources = append(planSources, model.ConsolidateGroupSourceSlice{
					SrcDiskUUID:  sl.diskUUID,
					SrcDiskLabel: diskByUUID[sl.diskUUID].label,
					ItemCount:    sl.items,
					TotalBytes:   sl.bytes,
				})
				moveSteps = append(moveSteps, consolidateMoveStep{
					taskGroup:   g.taskGroup,
					srcDiskUUID: sl.diskUUID,
					dstDiskUUID: target,
					itemCount:   sl.items,
					totalBytes:  sl.bytes,
				})
				simFree[target] -= sl.bytes
				simFree[sl.diskUUID] += sl.bytes
				movedBytes += sl.bytes
				movedItems += sl.items
				g.slices[target].items += sl.items
				g.slices[target].bytes += sl.bytes
				delete(g.slices, sl.diskUUID)
			}
		}
		if movedItems > 0 {
			plannedGroups = append(plannedGroups, model.ConsolidateGroupPlan{
				TaskGroup:      g.taskGroup,
				TotalItems:     g.totalItems,
				TotalBytes:     g.totalBytes,
				OriginalDisks:  origDisks,
				TargetDiskUUID: target,
				TargetLabel:    diskByUUID[target].label,
				MoveItems:      movedItems,
				MoveBytes:      movedBytes,
				FullyMerged:    len(g.slices) == 1,
				Sources:        planSources,
			})
		}
	}

	// 计算归类前后各盘任务数与空间变化对比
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
		projFree := d.freeBytes + moveOutBytes[d.diskUUID] - moveInBytes[d.diskUUID]
		if projFree < 0 {
			projFree = 0
		}
		diskSummaries = append(diskSummaries, model.ConsolidateDiskPlanSummary{
			DiskUUID:      d.diskUUID,
			Label:         d.label,
			MountPoint:    d.mountPoint,
			DataRoot:      d.dataRoot,
			MediaType:     d.mediaType,
			IsExtraDisk:   d.isExtraDisk,
			FreeBytes:     d.freeBytes,
			ReserveBytes:  d.reserveBytes,
			UsableBytes:   d.usableBytes,
			MoveInItems:   moveInItems[d.diskUUID],
			MoveInBytes:   moveInBytes[d.diskUUID],
			MoveOutItems:  moveOutItems[d.diskUUID],
			MoveOutBytes:  moveOutBytes[d.diskUUID],
			ProjectedFree: projFree,
			GroupsBefore:  len(groupsBeforeByDisk[d.diskUUID]),
			GroupsAfter:   len(groupsAfterByDisk[d.diskUUID]),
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

// StartConsolidationJob 确认并启动跨盘任务归类作业。
func (m *Manager) StartConsolidationJob(ctx context.Context, req model.StartConsolidateRequest) (model.ConsolidationJobTelemetry, error) {
	if m.shuttingDown.Load() {
		return model.ConsolidationJobTelemetry{}, fmt.Errorf("服务正在安全退出，已禁止启动盘间归类")
	}
	m.consolidator.mu.Lock()
	if cur := m.consolidator.current; cur != nil {
		cur.mu.Lock()
		st := cur.status
		cur.mu.Unlock()
		if st == model.ConsolidateStatusRunning || st == model.ConsolidateStatusPaused {
			m.consolidator.mu.Unlock()
			return model.ConsolidationJobTelemetry{}, fmt.Errorf("已有进行中或暂停中的归类作业（%s），请先完成或取消", cur.runName)
		}
	}
	m.consolidator.mu.Unlock()

	preview, diskInfos, steps, err := m.buildConsolidationPlan(ctx, model.ConsolidatePlanRequest{
		RunID:          req.RunID,
		ExtraDiskUUIDs: req.ExtraDiskUUIDs,
		ParallelPairs:  req.ParallelPairs,
	}, req.SelectedGroups)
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

	m.consolidator.mu.Lock()
	m.consolidator.current = job
	m.consolidator.mu.Unlock()

	job.wg.Add(1)
	go job.execute(jobCtx)
	return job.snapshot(now), nil
}

// PauseConsolidation 暂停当前运行中的归类作业（未重命名的暂存残片自动清理，已提交条目保留不动）。
func (m *Manager) PauseConsolidation(ctx context.Context, jobID string) error {
	job, err := m.lookupConsolidationJob(jobID)
	if err != nil {
		return err
	}
	job.mu.Lock()
	if job.status != model.ConsolidateStatusRunning {
		job.mu.Unlock()
		return nil
	}
	job.status = model.ConsolidateStatusPaused
	job.currentStep = "正在暂停并清理暂存目录、同步随盘清单..."
	cancel := job.runCancel
	job.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	job.wg.Wait()
	job.cleanupAllStagingAndSyncCSVs(ctx)

	job.mu.Lock()
	if job.status == model.ConsolidateStatusPaused {
		job.currentStep = "已暂停（已成功条目保留在目标盘，未完成条目仍在源盘）"
	}
	job.mu.Unlock()
	return nil
}

// ResumeConsolidation 继续执行已暂停的归类作业（仅处理未完成的计划项）。
func (m *Manager) ResumeConsolidation(ctx context.Context, jobID string) error {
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
	jobCtx, jobCancel := context.WithCancel(context.Background())
	job.runCtx = jobCtx
	job.runCancel = jobCancel
	job.status = model.ConsolidateStatusRunning
	job.currentStep = "正在恢复内存缓冲跨盘归类流水线"
	job.lastError = ""
	job.mu.Unlock()

	job.wg.Add(1)
	go job.execute(jobCtx)
	return nil
}

// CancelConsolidation 取消当前运行中或已暂停的归类作业（已成功移动的条目保留不动）。
func (m *Manager) CancelConsolidation(ctx context.Context, jobID string) error {
	job, err := m.lookupConsolidationJob(jobID)
	if err != nil {
		return err
	}
	job.mu.Lock()
	if job.status == model.ConsolidateStatusCompleted || job.status == model.ConsolidateStatusCancelled {
		job.mu.Unlock()
		return nil
	}
	job.status = model.ConsolidateStatusCancelled
	job.currentStep = "正在取消并清理暂存目录、同步随盘清单..."
	cancel := job.runCancel
	job.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	job.wg.Wait()
	job.cleanupAllStagingAndSyncCSVs(ctx)

	job.mu.Lock()
	job.finishedAtStr = time.Now().Format(time.RFC3339)
	job.currentStep = "已取消（已成功移动的条目完整保留在目标盘，无数据丢失或重复）"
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

// execute 按不相交磁盘对调度待搬移批次，优先处理数据量少的任务组。
func (j *consolidateJob) execute(ctx context.Context) {
	defer j.wg.Done()
	defer j.resetAllDiskRoles()

	// 按 (groupIdx, srcDiskUUID, dstDiskUUID) 聚拢成连续批次，确保单盘顺序读写减少磁头跳转
	type pairBatch struct {
		groupIdx    int
		taskGroup   string
		srcDiskUUID string
		dstDiskUUID string
		items       []*consolidatePlannedItem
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
				groupIdx:    it.groupIdx,
				taskGroup:   it.taskGroup,
				srcDiskUUID: it.srcDiskUUID,
				dstDiskUUID: it.dstDiskUUID,
			}
			batchMap[key] = b
			batches = append(batches, b)
		}
		b.items = append(b.items, it)
	}

	if len(batches) == 0 {
		j.finishCompleted()
		return
	}

	var (
		mu         sync.Mutex
		busyDisks  = make(map[string]bool)
		pending    = batches
		inFlight   = 0
		firstErr   error
		cond       = sync.NewCond(&mu)
		activeWake = true
	)
	go func() {
		<-ctx.Done()
		mu.Lock()
		activeWake = false
		cond.Broadcast()
		mu.Unlock()
	}()

	for {
		mu.Lock()
		if firstErr != nil || ctx.Err() != nil {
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

		// 选择最多 parallelPairs 个物理盘互不相交的批次并发执行
		launched := false
		for i := 0; i < len(pending) && inFlight < j.parallelPairs; {
			b := pending[i]
			if busyDisks[b.srcDiskUUID] || busyDisks[b.dstDiskUUID] {
				i++
				continue
			}
			pending = append(pending[:i], pending[i+1:]...)
			busyDisks[b.srcDiskUUID] = true
			busyDisks[b.dstDiskUUID] = true
			inFlight++
			launched = true

			batchRef := b
			go func() {
				bErr := j.executePairBatch(ctx, batchRef.groupIdx, batchRef.taskGroup, batchRef.srcDiskUUID, batchRef.dstDiskUUID, batchRef.items)
				mu.Lock()
				delete(busyDisks, batchRef.srcDiskUUID)
				delete(busyDisks, batchRef.dstDiskUUID)
				inFlight--
				if bErr != nil && firstErr == nil && ctx.Err() == nil {
					firstErr = bErr
				}
				cond.Broadcast()
				mu.Unlock()
			}()
		}

		if !launched && inFlight > 0 && activeWake {
			cond.Wait()
		}
		mu.Unlock()
	}

	if firstErr != nil {
		j.cleanupAllStagingAndSyncCSVs(context.Background())
		j.mu.Lock()
		if j.status == model.ConsolidateStatusRunning {
			j.status = model.ConsolidateStatusFailed
			j.lastError = firstErr.Error()
			j.currentStep = "归类异常中止：" + firstErr.Error()
			j.finishedAtStr = time.Now().Format(time.RFC3339)
		}
		j.mu.Unlock()
	}
}

func (j *consolidateJob) finishCompleted() {
	j.cleanupAllStagingAndSyncCSVs(context.Background())
	j.mu.Lock()
	for _, g := range j.groups {
		if g.doneItems >= g.totalItems {
			g.state = "DONE"
		} else if g.doneItems > 0 {
			g.state = "DONE"
		} else {
			g.state = "SKIPPED"
		}
	}
	if j.status == model.ConsolidateStatusRunning {
		j.status = model.ConsolidateStatusCompleted
		j.currentStep = "跨盘归类全部完成，随盘清单与 SQLite 已同步更新"
		j.finishedAtStr = time.Now().Format(time.RFC3339)
	}
	j.mu.Unlock()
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

	j.mu.Lock()
	if groupIdx >= 0 && groupIdx < len(j.groups) {
		j.groups[groupIdx].state = "RUNNING"
	}
	j.currentStep = fmt.Sprintf("正在归类任务「%s」：%s -> %s", taskGroup, srcRT.info.label, dstRT.info.label)
	j.mu.Unlock()

	// 同组共享一份其他未取消批次引用集合，避免搬移时误删同盘多批次共用目录
	sharedPaths, _ := j.mgr.store.ListOtherRunCompletedRelPaths(ctx, j.runID, srcUUID)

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

	// 源盘独占读协程：每轮先串行删净上一条已提交的源目录，再突发大块读入下一条 Episode 至内存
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
			if ctx.Err() != nil {
				return
			}
			srcDir, pErr := resolveSafeEpisodeDir(srcRT.info.dataRoot, it.localRelPath)
			if pErr != nil {
				readErr = fmt.Errorf("源路径非法(%s): %w", it.localRelPath, pErr)
				return
			}
			srcRT.setStatus(model.ConsolidateRoleReading, taskGroup, it.localRelPath, srcDir, dstRT.info.label)
			payload, rErr := j.readEpisodeToMemory(ctx, it, srcDir)
			if rErr != nil {
				if ctx.Err() == nil {
					readErr = rErr
				}
				return
			}
			select {
			case payloadCh <- payload:
			case <-ctx.Done():
				j.releasePayloadMemory(&payload)
				return
			}
		}
		// 全部读取结束后冲刷待删源目录队列
		drainPendingDeletes()
	}()

	var writeErr error
	for payload := range payloadCh {
		if ctx.Err() != nil {
			j.releasePayloadMemory(&payload)
			continue
		}
		dstFinalDir, pErr := resolveSafeEpisodeDir(dstRT.info.dataRoot, payload.item.localRelPath)
		if pErr != nil {
			j.releasePayloadMemory(&payload)
			writeErr = fmt.Errorf("目标路径非法(%s): %w", payload.item.localRelPath, pErr)
			break
		}
		dstRT.setStatus(model.ConsolidateRoleWriting, taskGroup, payload.item.localRelPath, dstFinalDir, srcRT.info.label)

		writtenFiles, writtenBytes, wErr := j.writeAndCommitEpisode(ctx, srcRT, dstRT, &payload, dstFinalDir, sharedPaths, deleteCh)
		j.releasePayloadMemory(&payload)
		if wErr != nil {
			if ctx.Err() == nil {
				writeErr = wErr
			}
			break
		}

		payload.item.done = true
		payload.item.fileCount = writtenFiles
		payload.item.actualBytes = writtenBytes
		j.doneItems.Add(1)
		j.doneBytes.Add(writtenBytes)
		srcRT.movedOutItems.Add(1)
		srcRT.movedOutBytes.Add(writtenBytes)
		dstRT.movedInItems.Add(1)
		dstRT.movedInBytes.Add(writtenBytes)

		j.mu.Lock()
		j.changedDisks[srcUUID] = struct{}{}
		j.changedDisks[dstUUID] = struct{}{}
		if groupIdx >= 0 && groupIdx < len(j.groups) {
			j.groups[groupIdx].doneItems++
			j.groups[groupIdx].doneBytes += writtenBytes
		}
		j.mu.Unlock()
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

	j.mu.Lock()
	if groupIdx >= 0 && groupIdx < len(j.groups) && j.groups[groupIdx].doneItems >= j.groups[groupIdx].totalItems {
		j.groups[groupIdx].state = "DONE"
	}
	j.mu.Unlock()
	return nil
}

// readEpisodeToMemory 将源盘 Episode 目录尽量一次性顺序读入内存缓冲池；超大单文件自动切换流式传输防止 OOM。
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

	// 当单条 Episode 超过可用内存预算的一半时，降级为大块流式读写模式以杜绝内存溢出
	memLimit := j.memBudget / 2
	if memLimit <= 0 {
		memLimit = consolidateMinMemBudget / 2
	}
	if totalBytes > memLimit {
		payload.streamMode = true
		payload.streamFiles = make([]string, 0, len(entries))
		for _, e := range entries {
			payload.streamFiles = append(payload.streamFiles, e.relPath)
		}
		return payload, nil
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
				buf := make([]byte, chunkSz)
				n, rErr := io.ReadFull(f, buf)
				if n > 0 {
					bf.chunks = append(bf.chunks, buf[:n])
					j.memUsed.Add(int64(n))
					j.transferBytes.Add(int64(n))
					if srcRT != nil {
						srcRT.transferBytes.Add(int64(n))
					}
					rem -= int64(n)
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
			freed += int64(len(payload.files[i].chunks[k]))
			payload.files[i].chunks[k] = nil
		}
		payload.files[i].chunks = nil
	}
	payload.files = nil
	if freed > 0 {
		addClampedAtomic(&j.memUsed, -freed)
	}
}

// writeAndCommitEpisode 执行「写同盘暂存+Fsync -> 不可中断原子重命名 -> SQLite 审计提交 -> 异步/串行删源」。
func (j *consolidateJob) writeAndCommitEpisode(
	ctx context.Context,
	srcRT, dstRT *consolidateDiskRuntime,
	payload *bufferedEpisodePayload,
	dstFinalDir string,
	sharedPaths map[string]struct{},
	deleteCh chan<- string,
) (int, int64, error) {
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
		copyBuf := make([]byte, consolidateStreamBufSz)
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
			n, cErr := io.CopyBuffer(wb, sf, copyBuf)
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
			dstRT.transferBytes.Add(n)
			j.transferBytes.Add(n)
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
				n, err := wb.Write(chunk)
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
	if st, sErr := os.Stat(disk.ToOSSafePath(dstFinalDir)); sErr == nil && st.IsDir() {
		// 目标路径已存在同目录（例如历史残留），先移走或直接覆盖前报错防静默丢数据
		return 0, 0, fmt.Errorf("目标盘已存在同名目录，已中止以防覆盖: %s", dstFinalDir)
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

	// 若未被同盘其他未取消批次共享引用，交由源盘读协程紧接下一轮串行删除源目录（队列满则同步删除）
	if _, shared := sharedPaths[payload.item.localRelPath]; !shared {
		select {
		case deleteCh <- payload.srcDir:
		default:
			_ = os.RemoveAll(disk.ToOSSafePath(payload.srcDir))
		}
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
		StartedAt:      j.startedAtStr,
		FinishedAt:     finStr,
		Disks:          disks,
		Groups:         groups,
	}
}
