package downloader

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

// DiskWorker 负责单块 SSD 的独立下载队列与掉盘限时等待状态机（单盘故障绝不阻塞其他健康盘）。
type DiskWorker struct {
	run          *activeRun
	diskUUID     string
	label        string
	priority     int
	reserveBytes int64
	concurrency  int
	csvWriter    *DiskCSVWriter

	mu                 sync.Mutex
	mountPoint         string
	dataRoot           string
	expectedDevID      uint64
	state              string // ONLINE / WAITING_RECONNECT / OFFLINE / FULL
	lastError          string
	reconnectDeadline  time.Time
	reconnectUnlimited bool
	queue              []model.DownloadRunItemView
	inFlight           map[int64]model.DownloadRunItemView
	taskGroupSet       map[string]struct{}

	// 通知信号通道（容量 1 非阻塞唤醒）
	notifyCh       chan struct{}
	forceFailCh    chan struct{}
	retryOnlineCh  chan struct{}
	fileSem        chan struct{}

	// 热路径原子计数器（不触碰 SQLite）
	// transferBytes 单调累加实际传输流量供速率计算；writtenBytes 记录有效落盘进度（失败重试时回滚）。
	started        atomic.Bool
	transferBytes  atomic.Int64
	writtenBytes   atomic.Int64
	speedMeter     *speedMeter
	activeFiles    atomic.Int32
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
		concurrency = 3
	} else if concurrency > 6 {
		concurrency = 6
	}
	devID, _ := disk.GetMountDeviceID(diskRec.MountPoint)

	w := &DiskWorker{
		run:           run,
		diskUUID:      diskRec.DiskUUID,
		label:         diskRec.Label,
		priority:      diskRec.PriorityOrder,
		reserveBytes:  reserveBytes,
		concurrency:   concurrency,
		csvWriter:     NewDiskCSVWriter(diskRec.DataRoot, run.runID),
		mountPoint:    diskRec.MountPoint,
		dataRoot:      diskRec.DataRoot,
		expectedDevID: devID,
		state:         diskRec.RuntimeState,
		queue:         make([]model.DownloadRunItemView, 0, len(initialItems)),
		inFlight:      make(map[int64]model.DownloadRunItemView),
		taskGroupSet:  make(map[string]struct{}),
		notifyCh:      make(chan struct{}, 1),
		forceFailCh:   make(chan struct{}, 1),
		retryOnlineCh: make(chan struct{}, 1),
		fileSem:       make(chan struct{}, concurrency),
	}
	w.writtenBytes.Store(diskRec.WrittenBytes)
	w.transferBytes.Store(0)
	w.speedMeter = newSpeedMeter(defaultSpeedWindow, time.Now(), 0)
	w.assignedItems.Store(diskRec.AssignedItems)
	w.completedItems.Store(diskRec.CompletedItems)

	for _, it := range initialItems {
		w.queue = append(w.queue, it)
		w.taskGroupSet[it.TaskGroup] = struct{}{}
	}
	return w
}

// TryMarkStarted 幂等标记当前盘工作协程已启动，杜绝同一盘被重复启动双事件循环。
func (w *DiskWorker) TryMarkStarted() bool {
	return w.started.CompareAndSwap(false, true)
}

// Enqueue 追加改派或重试的 episode 到本盘队列并唤醒工作协程。
func (w *DiskWorker) Enqueue(items ...model.DownloadRunItemView) {
	if len(items) == 0 {
		return
	}
	w.mu.Lock()
	for _, it := range items {
		w.queue = append(w.queue, it)
		w.taskGroupSet[it.TaskGroup] = struct{}{}
		w.assignedItems.Add(1)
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
		w.queue = append(w.queue, it)
		w.taskGroupSet[it.TaskGroup] = struct{}{}
	}
	w.mu.Unlock()
	w.signalNotify()
}

// DecrementAssigned 扣减本盘归属条目数（用于将非在线盘的失败项改派到其他健康盘时对齐计数）。
func (w *DiskWorker) DecrementAssigned(n int64) {
	if n <= 0 {
		return
	}
	addClampedAtomic(&w.assignedItems, -n)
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

// DrainPendingItems 取出当前盘全部未完成条目（用于超时切盘或满盘改派）。
func (w *DiskWorker) DrainPendingItems() []model.DownloadRunItemView {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]model.DownloadRunItemView, 0, len(w.queue)+len(w.inFlight))
	out = append(out, w.queue...)
	w.queue = w.queue[:0]
	for id, it := range w.inFlight {
		out = append(out, it)
		delete(w.inFlight, id)
	}
	if len(out) > 0 {
		cur := w.assignedItems.Add(-int64(len(out)))
		if cur < 0 {
			w.assignedItems.Store(0)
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

// PendingCount 返回本盘剩余排队数（含在途）。
func (w *DiskWorker) PendingCount() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return int64(len(w.queue) + len(w.inFlight))
}

// StateSnapshot 返回当前单盘状态、挂载路径与错误。
func (w *DiskWorker) StateSnapshot() (state, mountPoint, dataRoot, lastErr string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state, w.mountPoint, w.dataRoot, w.lastError
}

// SampleTelemetry 计算 4 秒滑动窗口平滑速率并输出强类型 DiskTelemetry。
func (w *DiskWorker) SampleTelemetry(now time.Time) model.DiskTelemetry {
	// 先紧贴统一采样时刻读取单调传输字节与有效落盘字节，避免后续 OS 剩余空间系统调用拉偏时间跨度
	curTransfer := w.transferBytes.Load()
	curBytes := w.writtenBytes.Load()

	w.mu.Lock()
	state := w.state
	mp := w.mountPoint
	lastErr := w.lastError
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
	w.mu.Unlock()

	var speedMBps float64
	if state == model.DiskStateOnline {
		speedMBps = w.speedMeter.Sample(now, curTransfer)
	} else {
		w.speedMeter.Reset(now, curTransfer)
	}

	var freeBytes int64
	if state == model.DiskStateOnline || state == model.DiskStateFull {
		if sp, err := disk.GetDiskSpace(mp); err == nil {
			freeBytes = sp.FreeBytes
		}
	}

	return model.DiskTelemetry{
		DiskUUID:           w.diskUUID,
		Label:              w.label,
		MountPoint:         mp,
		RuntimeState:       state,
		SpeedMBps:          speedMBps,
		FreeBytes:          freeBytes,
		ReserveBytes:       w.reserveBytes,
		WrittenBytes:       curBytes,
		AssignedItems:      w.assignedItems.Load(),
		CompletedItems:     w.completedItems.Load(),
		ActiveFiles:        int(w.activeFiles.Load()),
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

// Run 启动该盘的独立事件循环（按顺序逐条推进 episode，episode 内文件并发数受 FileSem 控制）。
func (w *DiskWorker) Run(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}

		// 检查人工强制重连上线信号
		select {
		case <-w.retryOnlineCh:
			w.tryReconnectOnce(ctx)
		default:
		}

		state, _, _, _ := w.StateSnapshot()
		switch state {
		case model.DiskStateWaitingReconnect:
			w.handleReconnectWait(ctx)
			continue
		case model.DiskStateOffline, model.DiskStateFull:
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

		// ONLINE 状态：取出下一条待下载 episode
		item, ok := w.popNextItem()
		if !ok {
			w.run.checkCompletion(ctx)
			select {
			case <-ctx.Done():
				return
			case <-w.notifyCh:
			case <-w.retryOnlineCh:
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}

		w.executeItem(ctx, item)
	}
}

func (w *DiskWorker) popNextItem() (model.DownloadRunItemView, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.queue) == 0 {
		return model.DownloadRunItemView{}, false
	}
	it := w.queue[0]
	w.queue = w.queue[1:]
	w.inFlight[it.ID] = it
	return it, true
}

func (w *DiskWorker) executeItem(ctx context.Context, item model.DownloadRunItemView) {
	rawMinio, err := w.run.mgr.minioClient.Raw()
	if err != nil {
		w.finishItemFailed(ctx, item, fmt.Sprintf("MinIO 客户端未就绪: %v", err))
		return
	}

	_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
		ctx, item.ID, model.ItemStatusDownloading, w.diskUUID, item.LocalRelPath,
		0, 0, item.RetryCount, item.ReassignCount, "",
	)

	w.mu.Lock()
	mp := w.mountPoint
	dr := w.dataRoot
	devID := w.expectedDevID
	w.mu.Unlock()

	tuning := w.run.mgr.runtimeCfg.Get().DownloadTuning
	res, txErr := TransferEpisodeAtomic(ctx, item, EpisodeTransferOptions{
		MinioClient:  rawMinio,
		RunID:        w.run.runID,
		MountPoint:   mp,
		DataRoot:     dr,
		ReserveBytes: w.reserveBytes,
		ExpectedDev:  devID,
		Tuning:       tuning,
		FileSem:      w.fileSem,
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

	if txErr == nil {
		w.mu.Lock()
		delete(w.inFlight, item.ID)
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
			// 写入随盘 UTF-8 BOM manifest_<run_id>.csv
			_ = w.csvWriter.AppendCompleted(item, w.diskUUID)
		}
		w.run.checkCompletion(ctx)
		return
	}

	// 批次被主动暂停或取消：将当前项放回 PENDING，不记为失败
	if ctx.Err() != nil {
		w.mu.Lock()
		delete(w.inFlight, item.ID)
		w.mu.Unlock()
		_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
			context.Background(), item.ID, model.ItemStatusPending, w.diskUUID, item.LocalRelPath,
			0, 0, item.RetryCount, item.ReassignCount, "",
		)
		return
	}

	mountOK := disk.CheckMountIntegrity(mp, devID) == nil
	fault := ClassifyTransferError(txErr, mountOK)

	switch fault {
	case FaultDiskFull:
		// 满盘立即标记 FULL 并将本条与剩余队列改派给其他健康盘
		w.mu.Lock()
		w.state = model.DiskStateFull
		w.lastError = txErr.Error()
		w.mu.Unlock()
		_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStateFull)
		pending := w.DrainPendingItems()
		w.run.reassignItemsFromDisk(context.Background(), w.diskUUID, pending, "磁盘剩余空间不足，自动溢出改派")

	case FaultDiskOffline:
		// 掉盘/I/O 故障：进入单盘独立掉盘限时等待状态机
		w.enterDisconnectState(ctx, txErr.Error())

	default:
		// 普通网络或对象异常：重试已由单文件逻辑耗尽，标记 FAILED 不阻塞本盘其余条目
		w.finishItemFailed(ctx, item, txErr.Error())
	}
}

func (w *DiskWorker) finishItemFailed(ctx context.Context, item model.DownloadRunItemView, errMsg string) {
	w.mu.Lock()
	delete(w.inFlight, item.ID)
	w.mu.Unlock()

	w.run.failedItems.Add(1)
	_ = w.run.mgr.store.UpdateDownloadRunItemStatus(
		context.Background(), item.ID, model.ItemStatusFailed, w.diskUUID, item.LocalRelPath,
		0, 0, item.RetryCount+1, item.ReassignCount, errMsg,
	)
	w.run.checkCompletion(ctx)
}

func (w *DiskWorker) enterDisconnectState(ctx context.Context, reason string) {
	waitSec := w.run.disconnectWaitSec
	if waitSec == 0 {
		// 配置 0 秒：立即离线并切盘改派
		w.transitionToOfflineAndFailover(reason)
		return
	}

	w.mu.Lock()
	w.state = model.DiskStateWaitingReconnect
	w.lastError = fmt.Sprintf("检测到磁盘掉线或 I/O 故障: %s", reason)
	if waitSec < 0 {
		w.reconnectUnlimited = true
	} else {
		w.reconnectUnlimited = false
		w.reconnectDeadline = time.Now().Add(time.Duration(waitSec) * time.Second)
	}
	mp := w.mountPoint
	dr := w.dataRoot
	w.mu.Unlock()

	_ = w.run.mgr.store.UpdateDownloadRunDiskState(context.Background(), w.run.runID, w.diskUUID, mp, dr, model.DiskStateWaitingReconnect)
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
	w.mountPoint = newMount
	w.dataRoot = newDataRoot
	w.expectedDevID = newDevID
	w.state = model.DiskStateOnline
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
