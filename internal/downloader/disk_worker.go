package downloader

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

const (
	// diskQueuePageSize 单盘每次从 SQLite 分页拉取的 PENDING 明细条数，避免 15 万+ 条一次性占满内存。
	diskQueuePageSize = 2000
	// diskQueueRefillLowWater 单盘内存队列低于该水位时自动续拉下一页。
	diskQueueRefillLowWater = 200
	// idleMountVerifyInterval 运行中已下完队列的空闲 ONLINE 盘低频复核挂载与身份的周期，防止直接同挂载点换盘后错显新盘指标。
	idleMountVerifyInterval = 3 * time.Second
	// diskSpaceCacheTTL 遥测空间水位缓存有效期（仅影响监控展示，写盘防满盘检查仍实时执行）。
	diskSpaceCacheTTL = 2 * time.Second
)

// diskEvictRequest 人工热移出单盘并改派其未完成项的同步请求。
type diskEvictRequest struct {
	reason        string
	skipCSVExport bool
	doneCh        chan []model.DownloadRunItemView
}

// DiskWorker 负责单块 SSD 的独立下载队列、多 Episode 并发流水线与掉盘限时等待状态机（单盘故障绝不阻塞其他健康盘）。
type DiskWorker struct {
	run       *activeRun
	diskUUID  string
	label     string
	priority  int
	csvWriter *DiskCSVWriter
	csvDirty  atomic.Bool

	mu                    sync.Mutex
	mediaType             string // 磁盘介质类型（SSD/HDD，Linux 通过 sysfs rotational 自动识别）
	benchmarkSpeedMBps    float64 // 最近一次单盘顺序写基准测速值（MB/s，供前端区分 SSD 持续写入与真正满载）
	reserveBytes          int64
	concurrency           int
	mountPoint            string
	dataRoot              string
	expectedDevID         uint64
	state                 string // ONLINE / PAUSED / WAITING_RECONNECT / OFFLINE / FULL
	lastError             string
	pendingFailover       bool
	pendingFailoverReason string
	evictReq              *diskEvictRequest
	onlineCancel          context.CancelFunc
	workerCancel          context.CancelFunc
	runDone               chan struct{}
	runDoneClosed         bool
	serialWriter          *SerialDiskWriter
	reconnectDeadline     time.Time
	reconnectUnlimited    bool
	activeStartedAt       time.Time // 本盘最近一次进入 ONLINE 的起点时刻（用于单盘 ETA 均速兜底）
	activeStartBytes      int64     // 本盘最近一次进入 ONLINE 时的累计已写字节基线
	lastIdleVerifyAt      time.Time // 空闲 ONLINE / FULL / PAUSED 盘最近一次低频复核挂载完整性与身份的时刻
	lastIdleVerifyFailed  bool      // 最近一次低频复核是否失败（用于 PAUSED 盘在复核间隔内持续抑制误采新盘空间/IO）
	cachedTotalBytes      int64     // 遥测缓存的磁盘总容量字节
	cachedFreeBytes       int64     // 遥测缓存的磁盘剩余空间字节
	spaceSampledAt        time.Time // 最近一次采样空间水位的时间
	idleVerifyRunning     atomic.Bool // 空闲盘异步挂载校验防重标志
	queue                 []model.DownloadRunItemView
	inFlight              map[int64]model.DownloadRunItemView
	queuedIDs             map[int64]struct{}
	taskGroupSet          map[string]struct{}
	spaceWaiters          int
	inFlightCh            chan struct{}
	dbCursorID            int64
	dbRemainingCount      int64
	dbExhausted           bool

	// 通知信号通道（容量 1 非阻塞唤醒）
	notifyCh      chan struct{}
	forceFailCh   chan struct{}
	retryOnlineCh chan struct{}

	// 动态可热更新的并发信号量（无需暂停批次即可实时生效）
	episodeSem   *dynamicSemaphore
	largeFileSem *dynamicSemaphore
	smallFileSem *dynamicSemaphore

	// 热路径原子计数器（不触碰 SQLite）
	// transferBytes 单调累加实际传输流量供速率计算；writtenBytes 记录有效落盘进度（失败重试时回滚）。
	started        atomic.Bool
	draining       atomic.Bool // 安全退出收尾标志：停止派发新任务并等待已启动的 inFlight Episode 落盘完成
	transferBytes  atomic.Int64
	writtenBytes   atomic.Int64
	speedMeter     *speedMeter
	ioMon          *disk.IOMonitor
	activeFiles    atomic.Int32
	assignedBytes  atomic.Int64
	assignedItems  atomic.Int64
	completedItems atomic.Int64
}

// NewDiskWorker 创建单盘独立工作器。
func NewDiskWorker(
	run *activeRun,
	diskRec model.DownloadRunDisk,
	reserveBytes int64,
	concurrency int,
	initialItems []model.DownloadRunItemView,
) *DiskWorker {
	if concurrency < 1 {
		concurrency = 4
	} else if concurrency > 16 {
		concurrency = 16
	}
	epConc := 2
	smallConc := 6
	if run != nil && run.mgr != nil && run.mgr.runtimeCfg != nil {
		t := run.mgr.runtimeCfg.Get().DownloadTuning
		if t.EpisodeConcurrencyPerDisk >= 1 {
			epConc = t.EpisodeConcurrencyPerDisk
		}
		if t.SmallFileConcurrency >= 1 {
			smallConc = t.SmallFileConcurrency
		}
	}
	devID, _ := disk.GetMountDeviceID(diskRec.MountPoint)
	mediaType := disk.DetectMediaType(diskRec.MountPoint)
	now := time.Now()

	w := &DiskWorker{
		run:              run,
		diskUUID:         diskRec.DiskUUID,
		label:            diskRec.Label,
		priority:         diskRec.PriorityOrder,
		mediaType:        mediaType,
		reserveBytes:     reserveBytes,
		concurrency:      concurrency,
		csvWriter:        NewDiskCSVWriter(diskRec.DataRoot, run.runID),
		mountPoint:       diskRec.MountPoint,
		dataRoot:         diskRec.DataRoot,
		expectedDevID:    devID,
		state:            diskRec.RuntimeState,
		activeStartedAt:  now,
		activeStartBytes: diskRec.WrittenBytes,
		lastIdleVerifyAt: now,
		runDone:          make(chan struct{}),
		queue:            make([]model.DownloadRunItemView, 0, len(initialItems)),
		inFlight:      make(map[int64]model.DownloadRunItemView),
		queuedIDs:     make(map[int64]struct{}, len(initialItems)),
		taskGroupSet:  make(map[string]struct{}),
		inFlightCh:    make(chan struct{}),
		dbExhausted:   true,
		notifyCh:      make(chan struct{}, 1),
		forceFailCh:   make(chan struct{}, 1),
		retryOnlineCh: make(chan struct{}, 1),
		episodeSem:    newDynamicSemaphore(epConc),
		largeFileSem:  newDynamicSemaphore(concurrency),
		smallFileSem:  newDynamicSemaphore(smallConc),
	}
	w.writtenBytes.Store(diskRec.WrittenBytes)
	w.transferBytes.Store(0)
	w.speedMeter = newSpeedMeter(defaultSpeedWindow, now, 0)
	w.ioMon = disk.NewIOMonitor()
	w.assignedBytes.Store(diskRec.AssignedBytes)
	w.assignedItems.Store(diskRec.AssignedItems)
	w.completedItems.Store(diskRec.CompletedItems)
	if diskRec.CompletedItems > 0 {
		w.csvDirty.Store(true)
	}

	for _, it := range initialItems {
		w.queue = append(w.queue, it)
		w.queuedIDs[it.ID] = struct{}{}
		w.taskGroupSet[it.TaskGroup] = struct{}{}
	}
	return w
}

// AddTaskGroups 预热本盘已承接的 task_group 集合（分页启动时提前保留亲和性信息，供掉盘改派使用）。
func (w *DiskWorker) AddTaskGroups(groups ...string) {
	if len(groups) == 0 {
		return
	}
	w.mu.Lock()
	for _, g := range groups {
		if g != "" {
			w.taskGroupSet[g] = struct{}{}
		}
	}
	w.mu.Unlock()
}

// SetInitialDBPending 配置单盘尚在 SQLite 中待分页拉取的初始 PENDING 条目数，实现大清单低内存流式启动。
func (w *DiskWorker) SetInitialDBPending(count int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if count <= 0 {
		w.dbRemainingCount = 0
		w.dbExhausted = true
		return
	}
	w.dbCursorID = 0
	w.dbRemainingCount = count
	w.dbExhausted = false
}

// MarkDBHasMore 通知本盘 SQLite 中有新改派进来的 PENDING 条目（用于大批量改派时不撑爆内存队列）。
func (w *DiskWorker) MarkDBHasMore(addedCount int64, addedBytes int64, minItemID int64) {
	if addedCount <= 0 {
		return
	}
	w.mu.Lock()
	if minItemID > 0 && (w.dbCursorID >= minItemID || w.dbExhausted) {
		if minItemID-1 < w.dbCursorID {
			w.dbCursorID = minItemID - 1
		}
	} else if minItemID <= 0 {
		w.dbCursorID = 0
	}
	w.dbRemainingCount += addedCount
	w.dbExhausted = false
	w.mu.Unlock()
	w.assignedItems.Add(addedCount)
	if addedBytes > 0 {
		w.assignedBytes.Add(addedBytes)
	}
	w.signalNotify()
}

// InMemoryQueueLen 返回当前驻留在内存队列中的条目数（用于改派时控制内存水位）。
func (w *DiskWorker) InMemoryQueueLen() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.queue)
}

// shouldUseSerialWrite 判断当前配置与磁盘介质类型是否需要启用单盘大内存缓冲串行顺序写。
func (w *DiskWorker) shouldUseSerialWrite(t model.DownloadTuningConfig) bool {
	switch t.SerialWriteMode {
	case model.SerialWriteModeOn:
		return true
	case model.SerialWriteModeOff:
		return false
	default: // auto：机械盘自动启用，SSD 保持零开销直写
		w.mu.Lock()
		mt := w.mediaType
		w.mu.Unlock()
		return mt == disk.MediaTypeHDD
	}
}

// isActiveBufferConsumer 判断本盘当前是否仍处于在线且持有任务或串行写缓冲的状态，供内存红线分母折算。
func (w *DiskWorker) isActiveBufferConsumer() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != model.DiskStateOnline {
		return false
	}
	return len(w.queue) > 0 || len(w.inFlight) > 0 || w.dbRemainingCount > 0 || !w.dbExhausted || w.serialWriter != nil
}

// acquireSerialWriter 按当前热更新配置返回单盘串行写引擎（需要时惰性创建，关闭时返回 nil）。
func (w *DiskWorker) acquireSerialWriter(t model.DownloadTuningConfig) *SerialDiskWriter {
	if !w.shouldUseSerialWrite(t) {
		return nil
	}
	w.mu.Lock()
	if w.serialWriter != nil {
		sw := w.serialWriter
		w.mu.Unlock()
		return sw
	}
	runRef := w.run
	diskUUID := w.diskUUID
	w.mu.Unlock()

	// 先在 w.mu 外统计真实活跃消费盘数，杜绝与 ar.mu 形成锁序反转死锁
	diskCount := 1
	if runRef != nil {
		diskCount = runRef.activeBufferDiskCount(diskUUID)
	}
	budgetBytes := clampDiskBufferBytes(t.DiskMemBufferMB, diskCount)

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.serialWriter != nil {
		return w.serialWriter
	}
	w.serialWriter = NewSerialDiskWriter(NewDiskMemPool(budgetBytes))
	return w.serialWriter
}

// releaseSerialWriterIfIdle 在本盘队列与在途任务全部清空时释放空闲复用 Slab，避免写完盘长期空占内存。
func (w *DiskWorker) releaseSerialWriterIfIdle() bool {
	w.mu.Lock()
	if len(w.queue) > 0 || len(w.inFlight) > 0 || w.dbRemainingCount > 0 || !w.dbExhausted || w.serialWriter == nil {
		w.mu.Unlock()
		return false
	}
	sw := w.serialWriter
	w.serialWriter = nil
	w.mu.Unlock()
	sw.Close()
	return true
}

// stopSerialWriter 停止并释放当前盘的串行写引擎及缓存 Slab（仅在所有在途 Episode 收拢后调用）。
func (w *DiskWorker) stopSerialWriter() {
	w.mu.Lock()
	sw := w.serialWriter
	w.serialWriter = nil
	w.mu.Unlock()
	if sw != nil {
		sw.Close()
	}
}

// ApplyTuning 运行时热更新单盘 Episode 并发数与小文件并发槽位，立即唤醒调度器。
func (w *DiskWorker) ApplyTuning(t model.DownloadTuningConfig) {
	if t.EpisodeConcurrencyPerDisk >= 1 {
		w.episodeSem.SetLimit(t.EpisodeConcurrencyPerDisk)
	}
	if t.SmallFileConcurrency >= 1 {
		w.smallFileSem.SetLimit(t.SmallFileConcurrency)
	}
	w.signalNotify()
}

// ApplyDiskConfig 运行时热更新单盘备注名、大文件并发写流数与安全预留空间，立即生效无需暂停批次。
func (w *DiskWorker) ApplyDiskConfig(label string, maxConcurrency int, reserveBytes int64) {
	if maxConcurrency < 1 {
		maxConcurrency = 1
	} else if maxConcurrency > 16 {
		maxConcurrency = 16
	}
	trimmedLabel := strings.TrimSpace(label)
	w.mu.Lock()
	if trimmedLabel != "" {
		w.label = trimmedLabel
	}
	w.concurrency = maxConcurrency
	if reserveBytes >= 0 {
		w.reserveBytes = reserveBytes
	}
	w.mu.Unlock()
	w.largeFileSem.SetLimit(maxConcurrency)
	w.signalNotify()
}

// ApplyLabel 运行时热更新单盘显示备注名（改名或重启自动同步后即时反映到 SSE 遥测）。
func (w *DiskWorker) ApplyLabel(label string) {
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		return
	}
	w.mu.Lock()
	w.label = trimmed
	w.mu.Unlock()
}

// SetBenchmarkSpeed 记录最近一次单盘顺序写基准测速值（MB/s），供前端监控判读 SSD 负载参考。
func (w *DiskWorker) SetBenchmarkSpeed(speedMBps float64) {
	if speedMBps < 0 {
		speedMBps = 0
	}
	w.mu.Lock()
	w.benchmarkSpeedMBps = speedMBps
	w.mu.Unlock()
}

// ReserveBytes 线程安全返回本盘当前安全预留空间字节数。
func (w *DiskWorker) ReserveBytes() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reserveBytes
}

// Pause 手动暂停指定磁盘下载：取消该盘并发在途传输、清理 .staging 并将未完成项保留在本盘队列（不切盘），不影响其他盘运行。
func (w *DiskWorker) Pause() error {
	w.mu.Lock()
	switch w.state {
	case model.DiskStatePaused:
		w.mu.Unlock()
		return nil
	case model.DiskStateOnline:
		w.state = model.DiskStatePaused
		w.lastError = "已手动暂停该盘下载"
		mp := w.mountPoint
		dr := w.dataRoot
		cancel := w.onlineCancel
		w.mu.Unlock()

		_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStatePaused)
		if cancel != nil {
			cancel()
		}
		w.signalNotify()
		return nil
	default:
		cur := w.state
		w.mu.Unlock()
		return fmt.Errorf("当前磁盘状态为 %s，仅在线工作中的磁盘支持暂停", cur)
	}
}

// Resume 恢复已手动暂停的指定磁盘继续工作：恢复前先重新定位盘符/挂载点并刷新设备号（支持暂停期间安全拔插或盘符漂移）。
func (w *DiskWorker) Resume() error {
	w.mu.Lock()
	switch w.state {
	case model.DiskStateOnline:
		w.mu.Unlock()
		return nil
	case model.DiskStatePaused:
		mp := w.mountPoint
		dr := w.dataRoot
		w.mu.Unlock()

		// 暂停期间用户可能拔插过硬盘或发生盘符/设备号漂移：恢复前先重新定位并校验在线
		if w.run != nil && w.run.mgr != nil && w.run.mgr.diskMgr != nil {
			if newMount, newDataRoot, found := w.run.mgr.diskMgr.LocateDiskByUUID(context.Background(), w.diskUUID); found {
				mp = newMount
				dr = newDataRoot
			} else if w.run.mgr.store != nil {
				if _, regExists, _ := w.run.mgr.store.GetRegisteredDisk(context.Background(), w.diskUUID); regExists {
					return fmt.Errorf("未检测到该磁盘在线（可能已拔出或未挂载），请重新插回后再点击恢复工作")
				}
			}
		}
		newDevID, _ := disk.GetMountDeviceID(mp)
		newMedia := disk.DetectMediaType(mp)

		// 清理该盘本批次可能残留的 .staging 残片，确保恢复续写无污染
		if dr != "" && w.run != nil {
			safeRun := disk.SanitizePathSegment(w.run.runID, 64)
			_ = os.RemoveAll(disk.ToOSSafePath(filepath.Join(dr, ".staging", safeRun)))
		}

		w.mu.Lock()
		if w.state != model.DiskStatePaused {
			w.mu.Unlock()
			return nil
		}
		w.mountPoint = mp
		w.dataRoot = dr
		w.expectedDevID = newDevID
		w.mediaType = newMedia
		w.state = model.DiskStateOnline
		w.activeStartedAt = time.Now()
		w.activeStartBytes = w.writtenBytes.Load()
		w.lastIdleVerifyFailed = false
		w.spaceSampledAt = time.Time{}
		w.lastError = ""
		w.mu.Unlock()

		if w.csvWriter != nil && w.run != nil {
			w.csvWriter.UpdateDataRoot(dr, w.run.runID)
		}
		if w.run != nil && w.run.mgr != nil && w.run.mgr.store != nil {
			_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStateOnline)
		}
		w.signalNotify()
		return nil
	default:
		cur := w.state
		w.mu.Unlock()
		return fmt.Errorf("当前磁盘状态为 %s，仅已暂停的磁盘支持直接恢复工作", cur)
	}
}

// restoreInFlightToQueue 将暂停时中断的在途条目放回本盘队列头部并重置 DB 状态为 PENDING，保留同盘亲和性。
func (w *DiskWorker) restoreInFlightToQueue() {
	w.mu.Lock()
	if len(w.inFlight) == 0 {
		w.mu.Unlock()
		return
	}
	restored := make([]model.DownloadRunItemView, 0, len(w.inFlight))
	for id, it := range w.inFlight {
		it.Status = model.ItemStatusPending
		restored = append(restored, it)
		delete(w.inFlight, id)
	}
	w.queue = append(restored, w.queue...)
	w.mu.Unlock()

	for _, it := range restored {
		_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
			context.Background(), it.ID, model.ItemStatusPending, w.diskUUID, it.LocalRelPath,
			0, 0, it.RetryCount, it.ReassignCount, "",
		)
	}
}

// TryMarkStarted 幂等标记当前盘工作协程已启动，杜绝同一盘被重复启动双事件循环。
func (w *DiskWorker) TryMarkStarted() bool {
	return w.started.CompareAndSwap(false, true)
}

func (w *DiskWorker) initLifecycle(cancel context.CancelFunc) {
	w.mu.Lock()
	w.workerCancel = cancel
	if w.runDone == nil {
		w.runDone = make(chan struct{})
		w.runDoneClosed = false
	}
	w.mu.Unlock()
}

func (w *DiskWorker) markStopped() {
	w.mu.Lock()
	if w.runDone != nil && !w.runDoneClosed {
		close(w.runDone)
		w.runDoneClosed = true
	}
	w.mu.Unlock()
}

// StopWorker 仅停止本盘工作协程（用于无历史记录的空盘被彻底移出批次时释放协程，不影响批次其他盘）。
func (w *DiskWorker) StopWorker() {
	w.mu.Lock()
	cancel := w.workerCancel
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	w.signalNotify()
}

// EvictPending 同步中止本盘在途传输、清理本批次 .staging 残片并将本盘状态置为 OFFLINE，
// 返回本盘全部未完成条目供上层改派到其他健康盘（不影响本批次其他盘及其他并发批次）。
// skipCSVExport 为 true 时跳过随盘清单导出（用于紧接着删除已完成数据与清单的场景）。
func (w *DiskWorker) EvictPending(ctx context.Context, reason string, skipCSVExport bool) ([]model.DownloadRunItemView, error) {
	if reason == "" {
		reason = "人工移出本批次并改派"
	}
	w.mu.Lock()
	if w.evictReq != nil {
		w.mu.Unlock()
		return nil, fmt.Errorf("该磁盘正在执行移出改派，请稍候")
	}
	mp := w.mountPoint
	dr := w.dataRoot
	devID := w.expectedDevID
	w.state = model.DiskStateOffline
	w.lastError = reason
	w.pendingFailover = false
	w.pendingFailoverReason = ""
	cancel := w.onlineCancel
	doneCh := w.runDone
	started := w.started.Load()
	var req *diskEvictRequest
	if started {
		req = &diskEvictRequest{
			reason:        reason,
			skipCSVExport: skipCSVExport,
			doneCh:        make(chan []model.DownloadRunItemView, 1),
		}
		w.evictReq = req
	}
	w.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	if !started {
		// 尚未启动协程（如单测场景）直接同步清理与取出待处理队列
		if w.run != nil && w.run.mgr != nil && w.run.mgr.store != nil {
			_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStateOffline)
		}
		pending := w.drainPendingItems(true)
		w.exportAndCleanupOnEvict(mp, dr, devID, skipCSVExport)
		w.stopSerialWriter()
		return pending, nil
	}

	w.signalNotify()
	select {
	case pending := <-req.doneCh:
		return pending, nil
	case <-doneCh:
		return nil, fmt.Errorf("磁盘工作协程已停止")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (w *DiskWorker) takeEvictRequest() *diskEvictRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	req := w.evictReq
	w.evictReq = nil
	return req
}

func (w *DiskWorker) hasEvictRequest() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.evictReq != nil
}

// exportAndCleanupOnEvict 在移出单盘且在途写入全部收拢后，若挂载仍健康则按需原子导出已完成清单并清理本批次 .staging。
func (w *DiskWorker) exportAndCleanupOnEvict(mp, dr string, devID uint64, skipCSVExport bool) {
	if dr == "" || w.run == nil {
		return
	}
	if mp != "" {
		if err := disk.CheckMountIntegrity(mp, devID); err != nil {
			return
		}
	}
	if !skipCSVExport && w.csvDirty.Load() && w.csvWriter != nil && w.run.mgr != nil && w.run.mgr.store != nil {
		if _, err := w.csvWriter.ExportAtomicFromStore(context.Background(), w.run.mgr.store, w.run.runID, w.diskUUID); err == nil {
			w.csvDirty.Store(false)
		}
	}
	cleanupRunStagingDir(dr, w.run.runID)
	w.stopSerialWriter()
}

// Enqueue 追加改派或重试的 episode 到本盘队列并唤醒工作协程。
func (w *DiskWorker) Enqueue(items ...model.DownloadRunItemView) {
	if len(items) == 0 {
		return
	}
	w.mu.Lock()
	for _, it := range items {
		if _, dup := w.queuedIDs[it.ID]; dup {
			continue
		}
		w.queue = append(w.queue, it)
		w.queuedIDs[it.ID] = struct{}{}
		w.taskGroupSet[it.TaskGroup] = struct{}{}
		w.assignedItems.Add(1)
		if it.ExpectedBytes > 0 {
			w.assignedBytes.Add(it.ExpectedBytes)
		}
	}
	w.mu.Unlock()
	w.signalNotify()
}

// RequeueLocal 将原已归属本盘的失败项重新放回队列并唤醒，不重复增加本盘 assignedItems。
func (w *DiskWorker) RequeueLocal(items ...model.DownloadRunItemView) {
	if len(items) == 0 {
		return
	}
	w.mu.Lock()
	for _, it := range items {
		if _, dup := w.queuedIDs[it.ID]; dup {
			continue
		}
		w.queue = append(w.queue, it)
		w.queuedIDs[it.ID] = struct{}{}
		w.taskGroupSet[it.TaskGroup] = struct{}{}
	}
	w.mu.Unlock()
	w.signalNotify()
}

// DecrementAssigned 扣减本盘归属条目数与预估字节（用于将非在线盘的失败项改派到其他健康盘时对齐计数）。
func (w *DiskWorker) DecrementAssigned(n int64, expectedBytes int64) {
	if n > 0 {
		addClampedAtomic(&w.assignedItems, -n)
	}
	if expectedBytes > 0 {
		addClampedAtomic(&w.assignedBytes, -expectedBytes)
	}
}

// RollbackCompletedCounters 回滚本盘已完成条数与已写字节计数（用于核对缺失项重置为 PENDING 补下时对齐内存遥测）。
func (w *DiskWorker) RollbackCompletedCounters(n int64, writtenBytes int64) {
	if n > 0 {
		addClampedAtomic(&w.completedItems, -n)
	}
	if writtenBytes > 0 {
		addClampedAtomic(&w.writtenBytes, -writtenBytes)
	}
}

// MarkCSVExported 在外部已原子刷新本盘随盘清单后清除脏标，避免重复导出。
func (w *DiskWorker) MarkCSVExported() {
	w.csvDirty.Store(false)
}

// addClampedAtomic 对原子整型执行增量更新并将下限钳制在 0，防止并发回滚出现负值。
func addClampedAtomic(counter *atomic.Int64, delta int64) int64 {
	if delta == 0 {
		return counter.Load()
	}
	for {
		cur := counter.Load()
		next := cur + delta
		if next < 0 {
			next = 0
		}
		if counter.CompareAndSwap(cur, next) {
			return next
		}
	}
}

// DrainPendingItems 取出当前盘全部未完成条目（含内存队列、在途项及 SQLite 尚未分页拉取的剩余项，用于超时切盘或满盘改派）。
func (w *DiskWorker) DrainPendingItems() []model.DownloadRunItemView {
	return w.drainPendingItems(false)
}

func (w *DiskWorker) drainPendingItems(forceFullDBScan bool) []model.DownloadRunItemView {
	w.mu.Lock()
	out := make([]model.DownloadRunItemView, 0, len(w.queue)+len(w.inFlight))
	seen := make(map[int64]struct{}, len(w.queue)+len(w.inFlight))
	for _, it := range w.queue {
		out = append(out, it)
		seen[it.ID] = struct{}{}
	}
	w.queue = w.queue[:0]
	for id, it := range w.inFlight {
		if _, dup := seen[id]; !dup {
			out = append(out, it)
			seen[id] = struct{}{}
		}
		delete(w.inFlight, id)
	}
	clear(w.queuedIDs)
	needDBDrain := forceFullDBScan || !w.dbExhausted
	cursorID := w.dbCursorID
	if forceFullDBScan {
		cursorID = 0
	}
	w.dbExhausted = true
	w.dbRemainingCount = 0
	w.mu.Unlock()

	if needDBDrain && w.run != nil && w.run.mgr != nil && w.run.mgr.store != nil {
		if dbItems, err := w.run.mgr.store.FetchDiskPendingItemsAfter(context.Background(), w.run.runID, w.diskUUID, cursorID); err == nil {
			for _, it := range dbItems {
				if _, dup := seen[it.ID]; dup {
					continue
				}
				seen[it.ID] = struct{}{}
				out = append(out, it)
			}
		}
	}

	if len(out) > 0 {
		var drainedBytes int64
		for _, it := range out {
			if it.ExpectedBytes > 0 {
				drainedBytes += it.ExpectedBytes
			}
		}
		addClampedAtomic(&w.assignedItems, -int64(len(out)))
		if drainedBytes > 0 {
			addClampedAtomic(&w.assignedBytes, -drainedBytes)
		}
	}
	return out
}

// TriggerForceFailover 人工触发立即放弃等待重连并将队列切盘。
func (w *DiskWorker) TriggerForceFailover() {
	select {
	case w.forceFailCh <- struct{}{}:
	default:
	}
	w.signalNotify()
}

// TriggerRetryOnline 人工重插盘后触发立即探测并尝试恢复上线。
func (w *DiskWorker) TriggerRetryOnline() {
	select {
	case w.retryOnlineCh <- struct{}{}:
	default:
	}
	w.signalNotify()
}

// HasTaskGroup 判断本盘是否已承接过指定 task_group（用于动态改派保持同盘亲和性）。
func (w *DiskWorker) HasTaskGroup(taskGroup string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.taskGroupSet[taskGroup]
	return ok
}

// BeginDrain 进入安全退出收尾模式：立即停止派发新条目并唤醒主循环，仅等待已启动的在途 Episode 落盘提交。
func (w *DiskWorker) BeginDrain() {
	w.draining.Store(true)
	w.signalNotify()
}

// InFlightCount 返回本盘当前正在传输落盘的在途 Episode 条数。
func (w *DiskWorker) InFlightCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.inFlight)
}

// PendingCount 返回本盘剩余排队数（含内存队列、在途项与 SQLite 待分页拉取数）。
func (w *DiskWorker) PendingCount() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return int64(len(w.queue)+len(w.inFlight)) + w.dbRemainingCount
}

// InMemoryPendingBytes 返回本盘当前内存队列与在途项合计的预估字节数（供纯内存单测及重分配额度兜底）。
func (w *DiskWorker) InMemoryPendingBytes() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	var total int64
	for _, it := range w.queue {
		if it.ExpectedBytes > 0 {
			total += it.ExpectedBytes
		}
	}
	for _, it := range w.inFlight {
		if it.ExpectedBytes > 0 {
			total += it.ExpectedBytes
		}
	}
	return total
}

// RemoveTaskGroups 从本盘亲和集合中移除已被整组收回且无历史完成项的 task_group。
func (w *DiskWorker) RemoveTaskGroups(groups ...string) {
	if len(groups) == 0 {
		return
	}
	w.mu.Lock()
	for _, g := range groups {
		delete(w.taskGroupSet, g)
	}
	w.mu.Unlock()
}

// TrimExcessPendingItems 按当前物理可用预算（已扣安全预留）修剪本盘超配的 PENDING 队列：
//   - 保留全部正在下载的 inFlight 条目不中断；
//   - 优先整组收回本盘尚未开跑（无已完成且无在途）的 task_group（其中优先收回中途改派进来的组）；
//   - 若仍超配，再按组完成进度由浅到深收回，仅在最后一个边界组内按尾部倒序裁剪，把拆组控制在最多 1 组；
//   - 将被收回项在 SQLite 置为未分配后交回上层统一按同任务聚拢重分配。
func (w *DiskWorker) TrimExcessPendingItems(ctx context.Context, usableFreeBytes int64) []model.DownloadRunItemView {
	if usableFreeBytes < 0 {
		usableFreeBytes = 0
	}
	w.mu.Lock()
	if w.state != model.DiskStateOnline {
		w.mu.Unlock()
		return nil
	}
	var inFlightBytes int64
	inFlightIDs := make(map[int64]struct{}, len(w.inFlight))
	inFlightByGroup := make(map[string]int64)
	for id, it := range w.inFlight {
		inFlightIDs[id] = struct{}{}
		if it.TaskGroup != "" {
			inFlightByGroup[it.TaskGroup]++
		}
		if it.ExpectedBytes > 0 {
			inFlightBytes += it.ExpectedBytes
		}
	}
	hasAnyPending := len(w.queue) > 0 || w.dbRemainingCount > 0 || !w.dbExhausted
	w.mu.Unlock()

	if !hasAnyPending || w.run == nil || w.run.mgr == nil || w.run.mgr.store == nil {
		return nil
	}

	pendingBudget := usableFreeBytes - inFlightBytes
	if pendingBudget < 0 {
		pendingBudget = 0
	}

	dbItems, err := w.run.mgr.store.FetchDiskPendingItemsAfter(context.Background(), w.run.runID, w.diskUUID, 0)
	if err != nil || len(dbItems) == 0 {
		return nil
	}

	type trimGroup struct {
		taskGroup       string
		items           []model.DownloadRunItemView
		pendingBytes    int64
		completedCount  int64
		inFlightCount   int64
		reassignedCount int64
		maxID           int64
	}

	var totalPendingBytes int64
	groupMap := make(map[string]*trimGroup)
	groups := make([]*trimGroup, 0)
	for _, it := range dbItems {
		if _, active := inFlightIDs[it.ID]; active {
			continue
		}
		exp := it.ExpectedBytes
		if exp < 0 {
			exp = 0
		}
		totalPendingBytes += exp
		g, exists := groupMap[it.TaskGroup]
		if !exists {
			g = &trimGroup{
				taskGroup:     it.TaskGroup,
				inFlightCount: inFlightByGroup[it.TaskGroup],
			}
			groupMap[it.TaskGroup] = g
			groups = append(groups, g)
		}
		g.items = append(g.items, it)
		g.pendingBytes += exp
		if it.ReassignCount > 0 {
			g.reassignedCount++
		}
		if it.ID > g.maxID {
			g.maxID = it.ID
		}
	}
	if totalPendingBytes <= pendingBudget {
		return nil
	}

	needToTrim := totalPendingBytes - pendingBudget
	completedByGroup, _ := w.run.mgr.store.GetDiskCompletedCountsByTaskGroup(context.Background(), w.run.runID, w.diskUUID)
	for _, g := range groups {
		g.completedCount = completedByGroup[g.taskGroup]
	}

	// 收回优先级：
	// 1. 本盘一条都没下过且无在途的纯未开跑组（其中优先收回中途改派进来的组，再按队尾 maxID 降序）
	// 2. 已开跑的组：无在途优先于有在途，再按完成进度由浅到深，最后按 maxID 降序
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		aUntouched := a.completedCount == 0 && a.inFlightCount == 0
		bUntouched := b.completedCount == 0 && b.inFlightCount == 0
		if aUntouched != bUntouched {
			return aUntouched
		}
		if aUntouched && bUntouched {
			aReassigned := a.reassignedCount > 0
			bReassigned := b.reassignedCount > 0
			if aReassigned != bReassigned {
				return aReassigned
			}
			return a.maxID > b.maxID
		}
		aActive := a.inFlightCount > 0
		bActive := b.inFlightCount > 0
		if aActive != bActive {
			return !aActive
		}
		aTotal := a.completedCount + a.inFlightCount + int64(len(a.items))
		bTotal := b.completedCount + b.inFlightCount + int64(len(b.items))
		aProg := float64(a.completedCount+a.inFlightCount) / float64(aTotal)
		bProg := float64(b.completedCount+b.inFlightCount) / float64(bTotal)
		if aProg != bProg {
			return aProg < bProg
		}
		if a.completedCount != b.completedCount {
			return a.completedCount < b.completedCount
		}
		return a.maxID > b.maxID
	})

	candidateTrimIDs := make(map[int64]struct{})
	var selectedBytes int64
	for _, g := range groups {
		if selectedBytes >= needToTrim {
			break
		}
		if selectedBytes+g.pendingBytes <= needToTrim {
			for _, it := range g.items {
				candidateTrimIDs[it.ID] = struct{}{}
			}
			selectedBytes += g.pendingBytes
			continue
		}
		// 仅需回收当前边界组的一部分即可满足容量预算：从组内尾部倒序裁剪，把拆组控制在最多 1 组
		for idx := len(g.items) - 1; idx >= 0 && selectedBytes < needToTrim; idx-- {
			it := g.items[idx]
			candidateTrimIDs[it.ID] = struct{}{}
			if it.ExpectedBytes > 0 {
				selectedBytes += it.ExpectedBytes
			}
		}
	}
	if len(candidateTrimIDs) == 0 {
		return nil
	}

	// 在锁内二次确认最新 inFlight（防止查询窗口内刚被取走的队头条目被误收回），并临时暂停分页续拉
	w.mu.Lock()
	if w.state != model.DiskStateOnline {
		w.mu.Unlock()
		return nil
	}
	liveInFlightByGroup := make(map[string]int64, len(w.inFlight))
	for id, it := range w.inFlight {
		delete(candidateTrimIDs, id)
		if it.TaskGroup != "" {
			liveInFlightByGroup[it.TaskGroup]++
		}
	}

	trimmed := make([]model.DownloadRunItemView, 0, len(candidateTrimIDs))
	trimmedIDs := make([]int64, 0, len(candidateTrimIDs))
	trimmedGroups := make(map[string]struct{})
	keptGroupCount := make(map[string]int64)
	keptInDBCount := int64(0)
	for _, it := range dbItems {
		if _, cut := candidateTrimIDs[it.ID]; cut {
			it.AssignedDiskUUID = ""
			trimmed = append(trimmed, it)
			trimmedIDs = append(trimmedIDs, it.ID)
			if it.TaskGroup != "" {
				trimmedGroups[it.TaskGroup] = struct{}{}
			}
		} else {
			if it.TaskGroup != "" {
				keptGroupCount[it.TaskGroup]++
			}
			if _, inQ := w.queuedIDs[it.ID]; !inQ {
				if _, inF := w.inFlight[it.ID]; !inF && it.ID > w.dbCursorID {
					keptInDBCount++
				}
			}
		}
	}
	if len(trimmed) == 0 {
		w.mu.Unlock()
		return nil
	}

	keptQueue := w.queue[:0]
	for _, qit := range w.queue {
		if _, cut := candidateTrimIDs[qit.ID]; cut {
			delete(w.queuedIDs, qit.ID)
			continue
		}
		keptQueue = append(keptQueue, qit)
	}
	w.queue = keptQueue

	// 临时置为已耗尽，防止 SQLite UPDATE 完成前 refillQueueFromDB 把刚决定收回的项重新拉回内存队列
	w.dbExhausted = true
	w.dbRemainingCount = 0
	w.mu.Unlock()

	actualUnassignedIDs, uErr := w.run.mgr.store.UnassignRunItemsByIDs(context.Background(), w.run.runID, w.diskUUID, trimmedIDs)
	if uErr != nil {
		// SQLite 更新失败时保守重置游标由后续自然补拉兜底，不丢失任务
		w.mu.Lock()
		w.dbCursorID = 0
		w.dbRemainingCount = keptInDBCount + int64(len(trimmed))
		w.dbExhausted = w.dbRemainingCount == 0
		w.mu.Unlock()
		w.signalNotify()
		return nil
	}

	// 仅保留 SQLite 原子确认仍为 PENDING 且成功退回的条目，杜绝查询窗口内刚完成的条目被误重分配覆盖
	unassignedSet := make(map[int64]struct{}, len(actualUnassignedIDs))
	for _, id := range actualUnassignedIDs {
		unassignedSet[id] = struct{}{}
	}
	confirmedTrimmed := make([]model.DownloadRunItemView, 0, len(actualUnassignedIDs))
	skippedGroups := make(map[string]struct{})
	var confirmedBytes int64
	for _, it := range trimmed {
		if _, ok := unassignedSet[it.ID]; ok {
			confirmedTrimmed = append(confirmedTrimmed, it)
			if it.ExpectedBytes > 0 {
				confirmedBytes += it.ExpectedBytes
			}
		} else if it.TaskGroup != "" {
			// 该条目在查询窗口内已进入 DOWNLOADING/COMPLETED，本盘仍保有其任务组亲和
			skippedGroups[it.TaskGroup] = struct{}{}
		}
	}

	if len(confirmedTrimmed) > 0 {
		addClampedAtomic(&w.assignedItems, -int64(len(confirmedTrimmed)))
		if confirmedBytes > 0 {
			addClampedAtomic(&w.assignedBytes, -confirmedBytes)
		}
	}

	w.mu.Lock()
	// 若某未开跑组已被整组清空（无已完成、无在途、无保留待下、无窗口内并发落盘项），同步移除本盘亲和标记
	for tg := range trimmedGroups {
		if _, raced := skippedGroups[tg]; raced {
			continue
		}
		if completedByGroup[tg] == 0 && liveInFlightByGroup[tg] == 0 && keptGroupCount[tg] == 0 {
			delete(w.taskGroupSet, tg)
		}
	}
	if w.state == model.DiskStateOnline {
		w.dbRemainingCount = keptInDBCount
		w.dbExhausted = keptInDBCount == 0
	}
	w.mu.Unlock()
	w.signalNotify()
	return confirmedTrimmed
}

// HasPendingWork 判断本盘是否仍有待处理任务（含尚未确认耗尽的 SQLite 分页）。
func (w *DiskWorker) HasPendingWork() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.queue) > 0 || len(w.inFlight) > 0 || w.dbRemainingCount > 0 || !w.dbExhausted
}

// refillQueueFromDB 当内存队列低于低水位且 SQLite 尚有未加载项时，按游标分页续拉下一页（每页 2000 条）。
func (w *DiskWorker) refillQueueFromDB(ctx context.Context) {
	if w.run == nil || w.run.mgr == nil || w.run.mgr.store == nil {
		return
	}
	for {
		if ctx.Err() != nil {
			return
		}
		w.mu.Lock()
		if w.dbExhausted || len(w.queue) > diskQueueRefillLowWater {
			w.mu.Unlock()
			return
		}
		cursorID := w.dbCursorID
		w.mu.Unlock()

		// 使用不可取消上下文执行本地索引分页查询（<1ms），避免 PauseRun/CancelRun 瞬时取消 ctx
		// 触发 modernc.org/sqlite 中断导致连接池残留未释放读快照、WAL checkpoint 阻塞 10s 与句柄泄露。
		fetched, err := w.run.mgr.store.FetchDiskPendingItemsPage(context.Background(), w.run.runID, w.diskUUID, cursorID, diskQueuePageSize)
		if err != nil || ctx.Err() != nil {
			return
		}

		w.mu.Lock()
		// 若拉取期间已被 Drain/改派耗尽，则放弃本页结果
		if w.dbExhausted {
			w.mu.Unlock()
			return
		}
		added := int64(0)
		for _, it := range fetched {
			if it.ID > w.dbCursorID {
				w.dbCursorID = it.ID
			}
			if _, dup := w.queuedIDs[it.ID]; dup {
				continue
			}
			w.queue = append(w.queue, it)
			w.queuedIDs[it.ID] = struct{}{}
			w.taskGroupSet[it.TaskGroup] = struct{}{}
			added++
		}
		if len(fetched) < diskQueuePageSize {
			w.dbExhausted = true
			w.dbRemainingCount = 0
		} else {
			w.dbRemainingCount -= added
			if w.dbRemainingCount < 0 {
				w.dbRemainingCount = 0
			}
		}
		shouldContinue := !w.dbExhausted && added == 0 && len(w.queue) <= diskQueueRefillLowWater
		w.mu.Unlock()

		if !shouldContinue {
			return
		}
	}
}

// ExportManifestCSV 从 SQLite 分页读取本盘全部 COMPLETED 记录并一次性原子导出 manifest_<run_id>.csv。
// 仅在有新完成项（csvDirty=true）或 force=true 且挂载健康时执行，避免运行中额外磁盘 I/O。
func (w *DiskWorker) ExportManifestCSV(ctx context.Context, force bool) error {
	if !force && !w.csvDirty.Load() {
		return nil
	}
	if w.run == nil || w.run.mgr == nil || w.run.mgr.store == nil || w.csvWriter == nil {
		return nil
	}
	w.mu.Lock()
	state := w.state
	mp := w.mountPoint
	dr := w.dataRoot
	devID := w.expectedDevID
	w.mu.Unlock()

	if dr == "" || state == model.DiskStateOffline || state == model.DiskStateWaitingReconnect {
		return nil
	}
	if mp != "" {
		if err := disk.CheckMountIntegrity(mp, devID); err != nil {
			return err
		}
	}
	if _, err := w.csvWriter.ExportAtomicFromStore(ctx, w.run.mgr.store, w.run.runID, w.diskUUID); err != nil {
		return err
	}
	w.csvDirty.Store(false)
	return nil
}

// CleanupRunStagingDir 在本盘仍处于可访问且挂载完整状态时，清理当前批次的 .staging/<run_id> 及空 .staging 目录。
func (w *DiskWorker) CleanupRunStagingDir() {
	if w.run == nil {
		return
	}
	w.mu.Lock()
	state := w.state
	mp := w.mountPoint
	dr := w.dataRoot
	devID := w.expectedDevID
	w.mu.Unlock()

	if dr == "" || state == model.DiskStateOffline || state == model.DiskStateWaitingReconnect {
		return
	}
	if mp != "" {
		if err := disk.CheckMountIntegrity(mp, devID); err != nil {
			return
		}
	}
	cleanupRunStagingDir(dr, w.run.runID)
	w.stopSerialWriter()
}

// StateSnapshot 返回当前单盘状态、挂载路径与错误。
func (w *DiskWorker) StateSnapshot() (state, mountPoint, dataRoot, lastErr string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state, w.mountPoint, w.dataRoot, w.lastError
}

// VerifyMountAndIdentity 校验本盘当前挂载点设备号完整性（CheckMountIntegrity）及根目录 .minio_dl_disk.json 身份匹配，
// 用于重分配前识别已拔盘或同挂载点已换上新盘的旧 worker，避免误派任务并触发掉盘等待。
func (w *DiskWorker) VerifyMountAndIdentity() error {
	w.mu.Lock()
	mp := w.mountPoint
	devID := w.expectedDevID
	diskUUID := w.diskUUID
	w.mu.Unlock()

	if strings.TrimSpace(mp) == "" {
		return fmt.Errorf("磁盘挂载点为空")
	}
	if err := disk.CheckMountIntegrity(mp, devID); err != nil {
		return err
	}
	id, err := disk.ReadIdentityFile(mp)
	if err != nil {
		return fmt.Errorf("读取磁盘身份文件失败: %w", err)
	}
	if id != nil && id.DiskUUID != diskUUID {
		return fmt.Errorf("同挂载点已更换新盘(期望 %s，实际 %s)", diskUUID, id.DiskUUID)
	}
	return nil
}

// markIdleOrFullOffline 将空闲 ONLINE 盘或 FULL 满盘标记为 OFFLINE（同步落库），用于检测到同挂载点换新盘后立即停采新盘空间与 IO。
func (w *DiskWorker) markIdleOrFullOffline(reason string) bool {
	w.mu.Lock()
	if w.state != model.DiskStateOnline && w.state != model.DiskStateFull {
		w.mu.Unlock()
		return false
	}
	w.state = model.DiskStateOffline
	w.lastError = reason
	if len(w.queue) > 0 || len(w.inFlight) > 0 || w.dbRemainingCount > 0 || !w.dbExhausted {
		w.pendingFailover = true
		w.pendingFailoverReason = reason
	}
	mp := w.mountPoint
	dr := w.dataRoot
	cancel := w.onlineCancel
	w.mu.Unlock()

	if w.run != nil && w.run.mgr != nil && w.run.mgr.store != nil {
		_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStateOffline)
	}
	if cancel != nil {
		cancel()
	}
	w.signalNotify()
	return true
}

// MarkOffline 将仍处于 ONLINE 的失效 worker 立即标记为 OFFLINE（同步落库、取消在途上下文并在有待下项时触发改派）。
func (w *DiskWorker) MarkOffline(reason string) bool {
	w.mu.Lock()
	if w.state != model.DiskStateOnline {
		w.mu.Unlock()
		return false
	}
	w.state = model.DiskStateOffline
	w.lastError = reason
	if len(w.queue) > 0 || len(w.inFlight) > 0 || w.dbRemainingCount > 0 || !w.dbExhausted {
		w.pendingFailover = true
		w.pendingFailoverReason = reason
	}
	mp := w.mountPoint
	dr := w.dataRoot
	cancel := w.onlineCancel
	w.mu.Unlock()

	if w.run != nil && w.run.mgr != nil && w.run.mgr.store != nil {
		_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStateOffline)
	}
	if cancel != nil {
		cancel()
	}
	w.signalNotify()
	return true
}

// SampleTelemetry 计算 4 秒滑动窗口平滑速率并输出强类型 DiskTelemetry。
func (w *DiskWorker) SampleTelemetry(now time.Time) model.DiskTelemetry {
	// 先紧贴统一采样时刻读取单调传输字节与有效落盘字节，避免后续 OS 剩余空间系统调用拉偏时间跨度
	curTransfer := w.transferBytes.Load()
	curBytes := w.writtenBytes.Load()

	w.mu.Lock()
	label := w.label
	state := w.state
	mp := w.mountPoint
	mt := w.mediaType
	benchSpeed := w.benchmarkSpeedMBps
	reserveBytes := w.reserveBytes
	lastErr := w.lastError
	sw := w.serialWriter
	activeStartedAt := w.activeStartedAt
	activeStartBytes := w.activeStartBytes
	hasPending := len(w.queue) > 0 || len(w.inFlight) > 0 || w.dbRemainingCount > 0 || !w.dbExhausted
	needIdleVerify := false
	mountIdentityValid := !w.lastIdleVerifyFailed
	if ((state == model.DiskStateOnline && !hasPending) || state == model.DiskStateFull || state == model.DiskStatePaused) &&
		strings.TrimSpace(mp) != "" {
		if w.lastIdleVerifyAt.IsZero() || now.Sub(w.lastIdleVerifyAt) >= idleMountVerifyInterval {
			w.lastIdleVerifyAt = now
			needIdleVerify = true
		}
	}
	remainSec := 0
	if state == model.DiskStateWaitingReconnect {
		if w.reconnectUnlimited {
			remainSec = -1
		} else {
			rem := int(time.Until(w.reconnectDeadline).Seconds())
			if rem < 0 {
				rem = 0
			}
			remainSec = rem
		}
	}
	// 遥测空间水位缓存 2s，且空闲盘挂载身份复核改为异步执行，避免单个慢盘/休眠 USB 盘拖死全局 500ms SSE 推送
	cachedTotal := w.cachedTotalBytes
	cachedFree := w.cachedFreeBytes
	needSpaceRefresh := w.spaceSampledAt.IsZero() || now.Sub(w.spaceSampledAt) >= diskSpaceCacheTTL
	w.mu.Unlock()

	if needIdleVerify && w.idleVerifyRunning.CompareAndSwap(false, true) {
		verifyState := state
		go func() {
			defer w.idleVerifyRunning.Store(false)
			if vErr := w.VerifyMountAndIdentity(); vErr != nil {
				w.mu.Lock()
				w.lastIdleVerifyFailed = true
				w.mu.Unlock()
				if verifyState == model.DiskStateOnline || verifyState == model.DiskStateFull {
					offlineReason := fmt.Sprintf("检测到原盘已卸载或同挂载点已换新盘: %v", vErr)
					w.markIdleOrFullOffline(offlineReason)
				}
				return
			}
			w.mu.Lock()
			w.lastIdleVerifyFailed = false
			w.mu.Unlock()
		}()
	}

	var bufUsed, bufCap, serialPending int64
	serialActive := false
	if sw != nil {
		bufUsed, bufCap = sw.BufferStats()
		serialPending = sw.PendingJobs()
		serialActive = bufUsed > 0
		if !serialActive {
			if w.run != nil && w.run.mgr != nil && w.run.mgr.runtimeCfg != nil {
				serialActive = w.shouldUseSerialWrite(w.run.mgr.runtimeCfg.Get().DownloadTuning)
			} else {
				serialActive = true
			}
		}
	}

	var speedMBps float64
	if state == model.DiskStateOnline {
		speedMBps = w.speedMeter.Sample(now, curTransfer)
	} else {
		w.speedMeter.Reset(now, curTransfer)
	}

	var totalBytes, freeBytes int64
	var ioStats *model.DiskIOStats
	if mountIdentityValid && (state == model.DiskStateOnline || state == model.DiskStatePaused || state == model.DiskStateFull) {
		if needSpaceRefresh {
			if sp, err := disk.GetDiskSpace(mp); err == nil {
				cachedTotal = sp.TotalBytes
				cachedFree = sp.FreeBytes
				w.mu.Lock()
				w.cachedTotalBytes = sp.TotalBytes
				w.cachedFreeBytes = sp.FreeBytes
				w.spaceSampledAt = now
				w.mu.Unlock()
			}
		}
		totalBytes = cachedTotal
		freeBytes = cachedFree
		if w.ioMon != nil {
			ioStats = w.ioMon.Sample("worker:"+w.diskUUID, mp, now)
		}
	}

	assignedItems := w.assignedItems.Load()
	completedItems := w.completedItems.Load()
	assignedBytes := w.assignedBytes.Load()
	etaSec := estimateDiskETASeconds(diskETAInput{
		state:            state,
		hasPending:       hasPending,
		assignedItems:    assignedItems,
		completedItems:   completedItems,
		assignedBytes:    assignedBytes,
		writtenBytes:     curBytes,
		speedMBps:        speedMBps,
		activeStartedAt:  activeStartedAt,
		activeStartBytes: activeStartBytes,
		now:              now,
	})

	return model.DiskTelemetry{
		DiskUUID:           w.diskUUID,
		Label:              label,
		MountPoint:         mp,
		MediaType:          mt,
		BenchmarkSpeedMBps: benchSpeed,
		RuntimeState:       state,
		SpeedMBps:          speedMBps,
		TotalBytes:         totalBytes,
		FreeBytes:          freeBytes,
		ReserveBytes:       reserveBytes,
		AssignedBytes:      assignedBytes,
		WrittenBytes:       curBytes,
		ETASeconds:         etaSec,
		AssignedItems:      assignedItems,
		CompletedItems:     completedItems,
		ActiveFiles:        int(w.activeFiles.Load()),
		SerialWriteActive:  serialActive,
		SerialPendingJobs:  serialPending,
		BufferUsedBytes:    bufUsed,
		BufferCapBytes:     bufCap,
		IO:                 ioStats,
		ReconnectRemainSec: remainSec,
		LastError:          lastErr,
	}
}

func (w *DiskWorker) signalNotify() {
	select {
	case w.notifyCh <- struct{}{}:
	default:
	}
}

// Run 启动该盘的独立事件循环（支持多 Episode 并发流水线与大小文件分槽，且所有并发上限支持运行时热更新）。
func (w *DiskWorker) Run(ctx context.Context) {
	var itemWG sync.WaitGroup
	var onlineCtx context.Context
	var onlineCancel context.CancelFunc
	var prefetcher *episodePrefetcher

	cancelOnlineAndWait := func() {
		w.mu.Lock()
		c := w.onlineCancel
		w.onlineCancel = nil
		w.mu.Unlock()
		if c != nil {
			c()
		}
		if onlineCancel != nil {
			onlineCancel()
			onlineCancel = nil
		}
		onlineCtx = nil
		if prefetcher != nil {
			prefetcher.Close()
			prefetcher = nil
		}
		itemWG.Wait()
		w.stopSerialWriter()
	}
	defer cancelOnlineAndWait()

	for {
		if ctx.Err() != nil {
			return
		}

		// 安全退出收尾模式：立即停掉预列举、不再拉取或派发新条目，等待已启动的在途 Episode 落盘提交后安全退出；
		// 若外层超时或人工触发强制中止取消了 ctx，onlineCtx 会联动取消所有在途传输并由 defer 清理收拢。
		if w.draining.Load() {
			if prefetcher != nil {
				prefetcher.Close()
				prefetcher = nil
			}
			itemWG.Wait()
			w.stopSerialWriter()
			_ = w.ExportManifestCSV(context.Background(), false)
			return
		}

		// 优先响应人工热移出本盘请求：同步收拢在途写入、导出已完成清单、清理 .staging 并将全部未完成项交回上层改派
		if evictReq := w.takeEvictRequest(); evictReq != nil {
			cancelOnlineAndWait()
			w.mu.Lock()
			// 重新断言 OFFLINE 状态，防止并发重连恰好在收拢窗口将状态翻回 ONLINE
			w.state = model.DiskStateOffline
			w.lastError = evictReq.reason
			mp := w.mountPoint
			dr := w.dataRoot
			devID := w.expectedDevID
			w.mu.Unlock()
			if w.run != nil && w.run.mgr != nil && w.run.mgr.store != nil {
				_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStateOffline)
			}
			pending := w.drainPendingItems(true)
			w.exportAndCleanupOnEvict(mp, dr, devID, evictReq.skipCSVExport)
			evictReq.doneCh <- pending
			continue
		}

		// 检查人工强制重连上线信号
		select {
		case <-w.retryOnlineCh:
			st, _, _, _ := w.StateSnapshot()
			if st != model.DiskStateOnline {
				w.tryReconnectOnce(ctx)
			}
		default:
		}

		state, needFailover, failoverReason := w.controlSnapshot()
		if state != model.DiskStateOnline {
			// 先中止并等待本盘全部并发在途 Episode 安全清理 .staging 后再做状态切换或改派
			cancelOnlineAndWait()

			if needFailover {
				pending := w.DrainPendingItems()
				w.run.reassignItemsFromDisk(context.Background(), w.diskUUID, pending, failoverReason)
			}

			switch state {
			case model.DiskStatePaused:
				// 将暂停中断的在途项放回本盘队头（状态回写 PENDING），并导出当前已完成清单后静默等待恢复指令
				w.restoreInFlightToQueue()
				_ = w.ExportManifestCSV(context.Background(), false)
				select {
				case <-ctx.Done():
					return
				case <-w.notifyCh:
				case <-time.After(1 * time.Second):
				}
				continue
			case model.DiskStateWaitingReconnect:
				w.handleReconnectWait(ctx)
				continue
			case model.DiskStateOffline, model.DiskStateFull:
				if state == model.DiskStateFull {
					// 满盘（仍保留安全预留空间）时一次性从 SQLite 原子导出随盘交付清单
					_ = w.ExportManifestCSV(context.Background(), false)
				}
				// 等待人工重插恢复或批次结束
				select {
				case <-ctx.Done():
					return
				case <-w.retryOnlineCh:
					w.tryReconnectOnce(ctx)
				case <-w.notifyCh:
				case <-time.After(1 * time.Second):
				}
				continue
			}
		}

		// 确保当前 ONLINE 代次上下文有效；若旧代次上下文已被取消（例如瞬时 Pause -> Resume 切换），
		// 必须先等待旧代次全部并发在途 Episode 退出清理并将残留 inFlight 放回队头，防止条目永久孤儿卡死。
		if onlineCtx != nil && onlineCtx.Err() != nil {
			cancelOnlineAndWait()
			w.restoreInFlightToQueue()
		}
		if onlineCtx == nil {
			onlineCtx, onlineCancel = context.WithCancel(ctx)
			w.mu.Lock()
			w.onlineCancel = onlineCancel
			w.mu.Unlock()
			if w.run != nil && w.run.mgr != nil && w.run.mgr.minioClient != nil {
				mc := w.run.mgr.minioClient
				prefetcher = newEpisodePrefetcher(onlineCtx, w.prefetchWorkerCount(), 32, func(pctx context.Context, bucket, prefix string) ([]RemoteObjectInfo, error) {
					rawMinio, err := mc.Raw()
					if err != nil {
						return nil, err
					}
					return ListEpisodeRemoteObjects(pctx, rawMinio, bucket, prefix)
				})
			}
		}

		// 内存队列低水位时从 SQLite 游标分页续拉下一页（每页 2000 条）
		w.refillQueueFromDB(onlineCtx)

		if !w.hasQueuedItem() {
			if !w.HasPendingWork() {
				// 本盘队列已全部落盘完成：立即释放空闲写缓冲复用池，并一次性原子导出随盘交付清单
				w.releaseSerialWriterIfIdle()
				_ = w.ExportManifestCSV(context.Background(), false)
				w.run.checkCompletion(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-onlineCtx.Done():
			case <-w.notifyCh:
			case <-w.retryOnlineCh:
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}

		// 等待并发槽位前提前投递队头前瞻目标，使 ListObjectsV2 与当前文件传输完全重叠
		if w.draining.Load() {
			continue
		}
		w.feedPrefetcher(prefetcher)

		// 申请 1 个单盘 Episode 并发槽（支持运行时热调大立即唤醒、掉盘/满盘取消 onlineCtx 立即退出等待）
		if err := w.episodeSem.Acquire(onlineCtx); err != nil {
			continue
		}

		item, ok := w.popNextItemIfOnline()
		if !ok {
			w.episodeSem.Release()
			continue
		}
		w.feedPrefetcher(prefetcher)

		epCtx := onlineCtx
		curPrefetcher := prefetcher
		itemWG.Add(1)
		go func(it model.DownloadRunItemView) {
			defer itemWG.Done()
			defer func() {
				w.episodeSem.Release()
				w.signalNotify()
			}()
			w.executeItem(ctx, epCtx, it, curPrefetcher)
		}(item)
	}
}

// peekPrefetchTargets 只读查看队头前 limit 条待下条目并构造预列举目标（跳过空桶名，不修改队列状态）。
func (w *DiskWorker) peekPrefetchTargets(limit int) []episodePrefetchTarget {
	if limit <= 0 {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != model.DiskStateOnline || len(w.queue) == 0 {
		return nil
	}
	n := len(w.queue)
	if limit < n {
		n = limit
	}
	targets := make([]episodePrefetchTarget, 0, n)
	for i := 0; i < n; i++ {
		it := w.queue[i]
		if it.ID <= 0 || strings.TrimSpace(it.Bucket) == "" {
			continue
		}
		targets = append(targets, episodePrefetchTarget{
			ItemID:      it.ID,
			Bucket:      it.Bucket,
			MinioPrefix: it.MinioPrefix,
		})
	}
	return targets
}

// prefetchWorkerCount 按磁盘介质返回后台异步预列举并发数（SSD 4 路，HDD 收敛至 1 路以降低源盘目录寻道压力）。
func (w *DiskWorker) prefetchWorkerCount() int {
	w.mu.Lock()
	mt := w.mediaType
	w.mu.Unlock()
	if mt == disk.MediaTypeSSD {
		return 4
	}
	return 1
}

// feedPrefetcher 按当前介质与 Episode 并发度补充预列举前瞻窗口（HDD 收敛为 4~12，SSD 保持 8~24）。
func (w *DiskWorker) feedPrefetcher(p *episodePrefetcher) {
	if p == nil {
		return
	}
	w.mu.Lock()
	mt := w.mediaType
	w.mu.Unlock()
	lookahead := w.episodeSem.Limit() * 2
	if mt == disk.MediaTypeSSD {
		if lookahead < 8 {
			lookahead = 8
		} else if lookahead > 24 {
			lookahead = 24
		}
	} else {
		if lookahead < 4 {
			lookahead = 4
		} else if lookahead > 12 {
			lookahead = 12
		}
	}
	p.Submit(w.peekPrefetchTargets(lookahead))
}

func (w *DiskWorker) controlSnapshot() (state string, needFailover bool, reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	state = w.state
	if w.pendingFailover {
		needFailover = true
		reason = w.pendingFailoverReason
		w.pendingFailover = false
		w.pendingFailoverReason = ""
	}
	return state, needFailover, reason
}

func (w *DiskWorker) hasQueuedItem() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.queue) > 0
}

func (w *DiskWorker) popNextItemIfOnline() (model.DownloadRunItemView, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.draining.Load() || w.state != model.DiskStateOnline || len(w.queue) == 0 {
		return model.DownloadRunItemView{}, false
	}
	it := w.queue[0]
	w.queue = w.queue[1:]
	w.inFlight[it.ID] = it
	return it, true
}

// broadcastInFlightChangeLocked 在持有 w.mu 时广播在途 Episode 集合变化，唤醒等待并发空间复核的协程。
func (w *DiskWorker) broadcastInFlightChangeLocked() {
	if w.inFlightCh != nil {
		close(w.inFlightCh)
	}
	w.inFlightCh = make(chan struct{})
}

// waitForOtherInFlightForSpaceRecheck 当单条 Episode 预检遇 ErrInsufficientSpace 且同盘仍有其他活跃写入中的 Episode 时，
// 等待至少一条其他在途 Episode 完成（释放 .staging / 重跑旧目录）后再复检，避免并发 fallocate 瞬时占位误杀整盘为 FULL。
// 若不存在其他活跃在途 Episode（避免多条空间不足项互相死等），立即返回 false。
func (w *DiskWorker) waitForOtherInFlightForSpaceRecheck(ctx context.Context, selfID int64, maxWait time.Duration) bool {
	if maxWait <= 0 {
		maxWait = 10 * time.Second
	}
	w.mu.Lock()
	activeOthers := len(w.inFlight) - 1 - w.spaceWaiters
	if _, selfIn := w.inFlight[selfID]; !selfIn {
		activeOthers = len(w.inFlight) - w.spaceWaiters
	}
	if activeOthers <= 0 {
		w.mu.Unlock()
		return false
	}
	w.spaceWaiters++
	ch := w.inFlightCh
	if ch == nil {
		ch = make(chan struct{})
		w.inFlightCh = ch
	}
	w.mu.Unlock()

	defer func() {
		w.mu.Lock()
		if w.spaceWaiters > 0 {
			w.spaceWaiters--
		}
		w.mu.Unlock()
	}()

	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (w *DiskWorker) executeItem(runCtx, epCtx context.Context, item model.DownloadRunItemView, prefetcher *episodePrefetcher) {
	if runCtx.Err() != nil || epCtx.Err() != nil {
		return
	}
	rawMinio, err := w.run.mgr.minioClient.Raw()
	if err != nil {
		w.finishItemFailed(runCtx, item, fmt.Sprintf("MinIO 客户端未就绪: %v", err))
		return
	}

	// 使用 context.Background() 写本地 SQLite 状态，避免 Pause/Cancel 中途打断 modernc.org/sqlite 写语句
	_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
		context.Background(), item.ID, model.ItemStatusDownloading, w.diskUUID, item.LocalRelPath,
		0, 0, item.RetryCount, item.ReassignCount, "",
	)

	w.mu.Lock()
	mp := w.mountPoint
	dr := w.dataRoot
	devID := w.expectedDevID
	reserveBytes := w.reserveBytes
	w.mu.Unlock()

	var prefetchedObjs []RemoteObjectInfo
	var prefetchedOK bool
	if prefetcher != nil {
		// 仅消费一次并在空间复检重试间复用，避免重复发起 ListObjectsV2
		prefetchedObjs, prefetchedOK = prefetcher.Take(epCtx, item.ID)
	}

	getTuning := func() model.DownloadTuningConfig {
		t := w.run.mgr.runtimeCfg.Get().DownloadTuning
		if w.draining.Load() {
			// 收尾阶段遇网络抖动不再做长耗时退避重试，避免拖慢安全退出
			t.MaxRetries = 0
		}
		return t
	}
	var res EpisodeTransferResult
	var txErr error
	for spaceAttempt := 0; spaceAttempt < 2; spaceAttempt++ {
		curTuning := getTuning()
		serialWriter := w.acquireSerialWriter(curTuning)
		res, txErr = TransferEpisodeAtomic(epCtx, item, EpisodeTransferOptions{
			MinioClient:       rawMinio,
			RunID:             w.run.runID,
			MountPoint:        mp,
			DataRoot:          dr,
			ReserveBytes:      reserveBytes,
			ExpectedDev:       devID,
			Tuning:            curTuning,
			GetTuning:         getTuning,
			LargeFileSem:      w.largeFileSem,
			SmallFileSem:      w.smallFileSem,
			SerialWriter:      serialWriter,
			PrefetchedObjects: prefetchedObjs,
			PrefetchedListed:  prefetchedOK,
			OnBytes: func(delta int64) {
				if delta > 0 {
					w.transferBytes.Add(delta)
				}
				addClampedAtomic(&w.writtenBytes, delta)
				addClampedAtomic(&w.run.downloadedBytes, delta)
			},
			OnFileActive: func(delta int32) {
				w.activeFiles.Add(delta)
			},
		})
		if txErr != nil && spaceAttempt == 0 && errors.Is(txErr, ErrInsufficientSpace) && epCtx.Err() == nil && !w.draining.Load() {
			// 并发预检二次复核：若同盘仍有其他在途写入，等待至少一条落盘释放临时空间后再复检一次，防止瞬时占位误报 FULL
			if w.waitForOtherInFlightForSpaceRecheck(epCtx, item.ID, 10*time.Second) && epCtx.Err() == nil {
				continue
			}
		}
		break
	}

	if txErr == nil {
		w.mu.Lock()
		delete(w.inFlight, item.ID)
		delete(w.queuedIDs, item.ID)
		w.broadcastInFlightChangeLocked()
		w.mu.Unlock()

		status := model.ItemStatusCompleted
		if res.SkippedEmpty {
			status = model.ItemStatusSkippedEmpty
			w.run.skippedEmptyItems.Add(1)
		} else {
			w.run.completedItems.Add(1)
		}
		w.completedItems.Add(1)

		item.Status = status
		item.FileCount = res.FileCount
		item.ActualBytes = res.ActualBytes

		_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
			context.Background(), item.ID, status, w.diskUUID, item.LocalRelPath,
			res.FileCount, res.ActualBytes, item.RetryCount, item.ReassignCount, "",
		)
		if !res.SkippedEmpty {
			// 仅标记清单有新完成项，待单盘完成、FULL 满盘或批次收尾时一次性原子导出，避免下载热路径产生额外根目录随机写
			w.csvDirty.Store(true)
		}
		if !w.HasPendingWork() {
			w.run.checkCompletion(runCtx)
		}
		return
	}

	// 批次被主动暂停/取消，或安全退出收尾阶段遇异常：将当前项放回 PENDING，不记为失败
	if runCtx.Err() != nil || w.draining.Load() {
		w.mu.Lock()
		delete(w.inFlight, item.ID)
		delete(w.queuedIDs, item.ID)
		w.broadcastInFlightChangeLocked()
		w.mu.Unlock()
		_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
			context.Background(), item.ID, model.ItemStatusPending, w.diskUUID, item.LocalRelPath,
			0, 0, item.RetryCount, item.ReassignCount, "",
		)
		return
	}

	// 同盘另一条并发 Episode 已触发满盘或掉盘，取消了本代次 epCtx：保留在 inFlight 交由主循环统一改派或重连续写
	if epCtx.Err() != nil {
		return
	}

	mountOK := disk.CheckMountIntegrity(mp, devID) == nil
	fault := ClassifyTransferError(txErr, mountOK)

	switch fault {
	case FaultDiskFull:
		w.triggerDiskFault(FaultDiskFull, FormatDiskFullDiagnostic(mp, reserveBytes, txErr))
	case FaultDiskOffline:
		w.triggerDiskFault(FaultDiskOffline, txErr.Error())
	default:
		// 普通网络或对象异常：重试已由单文件逻辑耗尽，标记 FAILED 不阻塞本盘其余条目
		w.finishItemFailed(runCtx, item, txErr.Error())
	}
}

// triggerDiskFault 幂等迁移本盘至满盘/掉盘状态，并取消当前 ONLINE 代次上下文以收拢全部并发在途 Episode。
func (w *DiskWorker) triggerDiskFault(fault FaultKind, reason string) {
	w.mu.Lock()
	if w.state != model.DiskStateOnline {
		w.mu.Unlock()
		return
	}
	mp := w.mountPoint
	dr := w.dataRoot
	cancel := w.onlineCancel
	nextState := model.DiskStateOffline

	switch fault {
	case FaultDiskFull:
		w.state = model.DiskStateFull
		w.lastError = reason
		w.pendingFailover = true
		w.pendingFailoverReason = "磁盘剩余空间不足，自动溢出改派"
		nextState = model.DiskStateFull
	case FaultDiskOffline:
		waitSec := w.run.disconnectWaitSec
		if waitSec == 0 {
			w.state = model.DiskStateOffline
			w.lastError = reason
			w.pendingFailover = true
			w.pendingFailoverReason = reason
			nextState = model.DiskStateOffline
		} else {
			w.state = model.DiskStateWaitingReconnect
			w.lastError = fmt.Sprintf("检测到磁盘掉线或 I/O 故障: %s", reason)
			if waitSec < 0 {
				w.reconnectUnlimited = true
			} else {
				w.reconnectUnlimited = false
				w.reconnectDeadline = time.Now().Add(time.Duration(waitSec) * time.Second)
			}
			nextState = model.DiskStateWaitingReconnect
		}
	}
	w.mu.Unlock()

	_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, nextState)
	if cancel != nil {
		cancel()
	}
	w.signalNotify()
}

func (w *DiskWorker) finishItemFailed(ctx context.Context, item model.DownloadRunItemView, errMsg string) {
	w.mu.Lock()
	delete(w.inFlight, item.ID)
	delete(w.queuedIDs, item.ID)
	w.broadcastInFlightChangeLocked()
	w.mu.Unlock()

	w.run.failedItems.Add(1)
	_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
		context.Background(), item.ID, model.ItemStatusFailed, w.diskUUID, item.LocalRelPath,
		0, 0, item.RetryCount+1, item.ReassignCount, errMsg,
	)
	w.run.checkCompletion(ctx)
}

func (w *DiskWorker) handleReconnectWait(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-w.forceFailCh:
			w.transitionToOfflineAndFailover("人工触发立即切盘")
			return
		case <-w.notifyCh:
			if w.hasEvictRequest() || w.draining.Load() {
				return
			}
		case <-w.retryOnlineCh:
			if w.tryReconnectOnce(ctx) {
				return
			}
		case <-ticker.C:
			if w.tryReconnectOnce(ctx) {
				return
			}
			w.mu.Lock()
			expired := !w.reconnectUnlimited && time.Now().After(w.reconnectDeadline)
			lastErr := w.lastError
			w.mu.Unlock()
			if expired {
				w.transitionToOfflineAndFailover("等待原盘恢复超时: " + lastErr)
				return
			}
		}
	}
}

// ReconnectNow 同步探测并尝试将非在线盘恢复至 ONLINE（用于换盘重分配前避免异步信号竞态）。
func (w *DiskWorker) ReconnectNow(ctx context.Context) bool {
	ok := w.tryReconnectOnce(ctx)
	if ok {
		w.signalNotify()
	}
	return ok
}

// tryReconnectOnce 每秒遍历 OS 挂载卷匹配 .minio_dl_disk.json UUID；恢复时清 .staging 并续写原盘。
func (w *DiskWorker) tryReconnectOnce(ctx context.Context) bool {
	newMount, newDataRoot, found := w.run.mgr.diskMgr.LocateDiskByUUID(ctx, w.diskUUID)
	if !found {
		return false
	}
	newDevID, _ := disk.GetMountDeviceID(newMount)

	// 清理该盘本批次 .staging 残片，确保续写无污染
	safeRun := disk.SanitizePathSegment(w.run.runID, 64)
	_ = os.RemoveAll(disk.ToOSSafePath(filepath.Join(newDataRoot, ".staging", safeRun)))

	w.mu.Lock()
	if w.evictReq != nil {
		w.mu.Unlock()
		return false
	}
	w.mountPoint = newMount
	w.dataRoot = newDataRoot
	w.expectedDevID = newDevID
	w.mediaType = disk.DetectMediaType(newMount)
	w.state = model.DiskStateOnline
	w.activeStartedAt = time.Now()
	w.activeStartBytes = w.writtenBytes.Load()
	w.spaceSampledAt = time.Time{}
	w.lastError = ""
	// 将刚才中断的 inFlight 项放回队列头部优先续写，保住任务同盘亲和性
	restored := make([]model.DownloadRunItemView, 0, len(w.inFlight))
	for id, it := range w.inFlight {
		it.Status = model.ItemStatusPending
		restored = append(restored, it)
		delete(w.inFlight, id)
	}
	w.queue = append(restored, w.queue...)
	w.mu.Unlock()

	if w.completedItems.Load() > 0 {
		// 掉盘前可能尚未落盘随盘清单，重连后标记为脏以便后续收尾补齐导出
		w.csvDirty.Store(true)
	}
	w.csvWriter.UpdateDataRoot(newDataRoot, w.run.runID)
	_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, newMount, newDataRoot, model.DiskStateOnline)
	for _, it := range restored {
		_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
			context.Background(), it.ID, model.ItemStatusPending, w.diskUUID, it.LocalRelPath,
			0, 0, it.RetryCount, it.ReassignCount, "",
		)
	}
	return true
}

func (w *DiskWorker) transitionToOfflineAndFailover(reason string) {
	w.mu.Lock()
	w.state = model.DiskStateOffline
	w.lastError = reason
	mp := w.mountPoint
	dr := w.dataRoot
	w.mu.Unlock()

	_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStateOffline)
	pending := w.DrainPendingItems()
	w.run.reassignItemsFromDisk(context.Background(), w.diskUUID, pending, reason)
}
