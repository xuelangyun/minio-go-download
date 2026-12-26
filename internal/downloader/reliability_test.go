package downloader

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"minio-downloader/internal/config"
	"minio-downloader/internal/disk"
	"minio-downloader/internal/manifest"
	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

func TestBufWriterPoolRespectsConfigAndReuses(t *testing.T) {
	// 1. 8MB 配置 + 100MB 大文件应命中 8MB 档位
	var dst1 bytes.Buffer
	bw1, idx1 := acquireBufWriter(&dst1, 8*1024*1024, 100*1024*1024)
	if bw1.Size() != 8*1024*1024 {
		t.Fatalf("期望 8MB 缓冲，实际 %d", bw1.Size())
	}
	if _, err := bw1.WriteString("hello-8m"); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if err := bw1.Flush(); err != nil {
		t.Fatalf("刷新失败: %v", err)
	}
	if dst1.String() != "hello-8m" {
		t.Fatalf("内容不匹配: %q", dst1.String())
	}
	releaseBufWriter(bw1, idx1)

	// 2. 8MB 配置 + 10KB 小文件应降至 256KB 档位，避免小文件浪费大块内存
	var dst2 bytes.Buffer
	bw2, idx2 := acquireBufWriter(&dst2, 8*1024*1024, 10*1024)
	if bw2.Size() != MinWriteBufSize {
		t.Fatalf("小文件期望命中最小档位 %d，实际 %d", MinWriteBufSize, bw2.Size())
	}
	releaseBufWriter(bw2, idx2)

	// 3. 超过 16MB 配置应钳制至 16MB 档位
	var dst3 bytes.Buffer
	bw3, idx3 := acquireBufWriter(&dst3, 64*1024*1024, 200*1024*1024)
	if bw3.Size() != MaxWriteBufSize {
		t.Fatalf("超上限配置期望钳制到 %d，实际 %d", MaxWriteBufSize, bw3.Size())
	}
	releaseBufWriter(bw3, idx3)
}

func TestDiskWorkerTryMarkStartedIdempotent(t *testing.T) {
	ar := &activeRun{runID: "run_idem"}
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		DiskUUID:     "disk-1",
		Label:        "SSD-1",
		MountPoint:   t.TempDir(),
		DataRoot:     t.TempDir(),
		RuntimeState: model.DiskStateOnline,
	}, 0, 2, nil)

	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w.TryMarkStarted() {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("TryMarkStarted 应仅允许恰好 1 次成功，实际 %d 次", wins.Load())
	}
}

func TestProgressRollbackKeepsTransferMonotonic(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	ar := &activeRun{runID: "run_rb"}
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		DiskUUID:     "disk-rb",
		Label:        "SSD-RB",
		MountPoint:   t.TempDir(),
		DataRoot:     t.TempDir(),
		RuntimeState: model.DiskStateOnline,
	}, 0, 2, nil)
	w.speedMeter = newSpeedMeter(4*time.Second, t0, 0)

	report := func(delta int64) {
		if delta > 0 {
			w.transferBytes.Add(delta)
		}
		addClampedAtomic(&w.writtenBytes, delta)
		addClampedAtomic(&ar.downloadedBytes, delta)
	}

	// 模拟：写入 100 MiB -> 单次尝试失败回滚 40 MiB -> 重试成功写入 60 MiB
	report(100 * mib)
	report(-40 * mib)
	report(60 * mib)

	if got := w.writtenBytes.Load(); got != 120*mib {
		t.Fatalf("有效写入进度期望 120 MiB，实际 %d", got)
	}
	if got := ar.downloadedBytes.Load(); got != 120*mib {
		t.Fatalf("批次有效进度期望 120 MiB，实际 %d", got)
	}
	if got := w.transferBytes.Load(); got != 160*mib {
		t.Fatalf("单调传输流量期望 160 MiB，实际 %d", got)
	}

	// 速率采样应基于单调 transferBytes（160 MiB / 1s = 160 MB/s），不受回滚负值影响
	tel := w.SampleTelemetry(t0.Add(1 * time.Second))
	if tel.SpeedMBps < 159 || tel.SpeedMBps > 161 {
		t.Fatalf("期望平滑速率约 160 MB/s，实际 %.2f MB/s", tel.SpeedMBps)
	}
	if tel.WrittenBytes != 120*mib {
		t.Fatalf("遥测 WrittenBytes 期望 120 MiB，实际 %d", tel.WrittenBytes)
	}

	// 过量回滚不得产生负数
	report(-500 * mib)
	if w.writtenBytes.Load() != 0 || ar.downloadedBytes.Load() != 0 {
		t.Fatalf("过量回滚后应钳制为 0，实际 disk=%d run=%d", w.writtenBytes.Load(), ar.downloadedBytes.Load())
	}
}

func TestStartRunRelocatesOfflineDiskAndRetryFailedRequeuesActiveRun(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("打开临时 SQLite 失败: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	runtimeCfg, err := config.NewRuntimeManager(ctx, cfg, store)
	if err != nil {
		t.Fatalf("初始化 RuntimeManager 失败: %v", err)
	}

	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	minioCli := minioext.NewClient(cfg.MinIO)
	dlMgr := NewManager(store, manifestSvc, diskMgr, minioCli, runtimeCfg)
	defer dlMgr.Shutdown()

	// 创建一份含 2 条明细的清单
	now := time.Now().Format(time.RFC3339)
	man := model.ManifestSummary{
		ManifestID:  "man_test_p0",
		Name:        "P0 测试清单",
		SourceSQL:   "SELECT 1",
		TotalItems:  2,
		TotalGroups: 1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	manItems := []model.ManifestItem{
		{
			ManifestID:   man.ManifestID,
			EpisodeID:    "ep_offline_1",
			Bucket:       "rocp-data",
			MinioPrefix:  "p0/ep_1/",
			TaskGroup:    "group_a",
			FolderName:   "ep_offline_1",
			LocalRelPath: "group_a/ep_offline_1",
			ExpectedSize: 1024,
		},
		{
			ManifestID:   man.ManifestID,
			EpisodeID:    "ep_failed_2",
			Bucket:       "rocp-data",
			MinioPrefix:  "p0/ep_2/",
			TaskGroup:    "group_a",
			FolderName:   "ep_failed_2",
			LocalRelPath: "group_a/ep_failed_2",
			ExpectedSize: 2048,
		},
	}
	if _, err := store.CreateManifestWithItems(ctx, man, manItems); err != nil {
		t.Fatalf("创建清单失败: %v", err)
	}

	// 场景 1：原绑定盘离线，恢复启动时应将离线盘名下 PENDING 项抽离并挂起 PAUSED_WAIT_DISK，而非卡死在 OFFLINE worker
	runID := "run_offline_test"
	runSummary := model.DownloadRunSummary{
		RunID:             runID,
		ManifestID:        man.ManifestID,
		RunName:           "离线盘改派测试",
		Status:            model.RunStatusPaused,
		DisconnectWaitSec: 30,
		TotalItems:        2,
		ExpectedBytes:     3072,
		CreatedAt:         now,
		StartedAt:         now,
	}
	runDisks := []model.DownloadRunDisk{
		{
			RunID:         runID,
			DiskUUID:      "disk-offline-uuid",
			Label:         "离线盘",
			MountPoint:    filepath.Join(tmpDir, "missing_mount"),
			DataRoot:      filepath.Join(tmpDir, "missing_mount", "minio_data"),
			PriorityOrder: 0,
			RuntimeState:  model.DiskStateOnline,
			AssignedItems: 2,
		},
	}
	runItems := []model.DownloadRunItemView{
		{
			RunID:            runID,
			ManifestItemID:   1,
			EpisodeID:        "ep_offline_1",
			Bucket:           "rocp-data",
			MinioPrefix:      "p0/ep_1/",
			TaskGroup:        "group_a",
			AssignedDiskUUID: "disk-offline-uuid",
			LocalRelPath:     "group_a/ep_offline_1",
			Status:           model.ItemStatusPending,
			ExpectedBytes:    1024,
		},
		{
			RunID:            runID,
			ManifestItemID:   2,
			EpisodeID:        "ep_failed_2",
			Bucket:           "rocp-data",
			MinioPrefix:      "p0/ep_2/",
			TaskGroup:        "group_a",
			AssignedDiskUUID: "disk-offline-uuid",
			LocalRelPath:     "group_a/ep_failed_2",
			Status:           model.ItemStatusFailed,
			ExpectedBytes:    2048,
			ErrorMsg:         "mock network error",
		},
	}
	if err := store.CreateDownloadRun(ctx, runSummary, runDisks, runItems); err != nil {
		t.Fatalf("创建下载批次失败: %v", err)
	}

	if err := dlMgr.ResumeRun(ctx, runID); err != nil {
		t.Fatalf("ResumeRun 失败: %v", err)
	}

	dlMgr.mu.RLock()
	ar, exists := dlMgr.activeRuns[runID]
	dlMgr.mu.RUnlock()
	if !exists {
		t.Fatalf("批次应处于活跃挂起状态，但不在 activeRuns 中")
	}

	ar.mu.Lock()
	gotStatus := ar.status
	unassignedLen := ar.unassignedTotalLocked()
	offlineWorker := ar.workers["disk-offline-uuid"]
	ar.mu.Unlock()

	if offlineWorker == nil {
		t.Fatalf("离线盘 worker 未初始化")
	}
	if offlineWorker.PendingCount() != 0 {
		t.Fatalf("离线盘名下的待下载项应全部抽离，实际仍残留 %d 条", offlineWorker.PendingCount())
	}
	if gotStatus != model.RunStatusPausedWaitDisk || unassignedLen != 1 {
		t.Fatalf("无可用在线盘时应挂起 PAUSED_WAIT_DISK 且有 1 条待分配，实际 status=%s unassigned=%d", gotStatus, unassignedLen)
	}

	// 场景 2：批次仍在运行/挂起态时触发 RetryFailedItems，FAILED 项应同步从内存扣减并重新进入活跃队列
	ar.failedItems.Store(1)
	retryRes, err := dlMgr.RetryFailedItems(ctx, runID)
	if err != nil {
		t.Fatalf("RetryFailedItems 失败: %v", err)
	}
	if retryRes.RetriedCount != 1 {
		t.Fatalf("期望重试 1 条失败记录，实际 %d", retryRes.RetriedCount)
	}
	if ar.failedItems.Load() != 0 {
		t.Fatalf("活跃批次内存 failedItems 应同步扣减为 0，实际 %d", ar.failedItems.Load())
	}

	ar.mu.Lock()
	unassignedAfterRetry := ar.unassignedTotalLocked()
	ar.mu.Unlock()
	if unassignedAfterRetry != 2 {
		t.Fatalf("原盘离线时重试的失败项应进入待分配队列（期望共 2 条），实际 %d 条", unassignedAfterRetry)
	}

	// 场景 3：模拟一块在线健康盘已挂载到当前活跃批次，再次触发单条 FAILED 重试应直接重新装入该在线盘队列且不重复加 assignedItems
	onlineDir := t.TempDir()
	onlineWorker := NewDiskWorker(ar, model.DownloadRunDisk{
		RunID:         runID,
		DiskUUID:      "disk-online-uuid",
		Label:         "在线盘",
		MountPoint:    onlineDir,
		DataRoot:      filepath.Join(onlineDir, "minio_data"),
		PriorityOrder: 1,
		RuntimeState:  model.DiskStateOnline,
		AssignedItems: 1,
	}, 0, 2, nil)

	// 在 DB 中把第 2 条再次置为 FAILED 且归属到 disk-online-uuid（注意不启动该 worker 的 Run 协程，以便精准检查入队）
	runItemsPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil || len(runItemsPage.Items) < 2 {
		t.Fatalf("查询批次明细失败: %v", err)
	}
	targetItem := runItemsPage.Items[1]
	if err := store.UpdateDownloadRunItemStatus(
		ctx, targetItem.ID, model.ItemStatusFailed, "disk-online-uuid", targetItem.LocalRelPath,
		0, 0, 1, 0, "simulated error",
	); err != nil {
		t.Fatalf("模拟更新 FAILED 状态失败: %v", err)
	}

	ar.mu.Lock()
	ar.workers["disk-online-uuid"] = onlineWorker
	ar.workerOrder = append(ar.workerOrder, "disk-online-uuid")
	ar.unassignedQueue = ar.unassignedQueue[:0]
	ar.unassignedDBCount = 0
	ar.mu.Unlock()
	ar.failedItems.Store(1)

	retryRes2, err := dlMgr.RetryFailedItems(ctx, runID)
	if err != nil {
		t.Fatalf("在线盘 RetryFailedItems 失败: %v", err)
	}
	if retryRes2.RetriedCount != 1 {
		t.Fatalf("期望重试 1 条，实际 %d", retryRes2.RetriedCount)
	}
	if onlineWorker.PendingCount() != 1 {
		t.Fatalf("运行中重试的失败项应直接重新装入在线盘队列，实际 PendingCount=%d", onlineWorker.PendingCount())
	}
	if onlineWorker.assignedItems.Load() != 1 {
		t.Fatalf("原盘重新入队不应重复增加 assignedItems（期望 1），实际 %d", onlineWorker.assignedItems.Load())
	}
}

func TestDynamicSemaphoreHotResize(t *testing.T) {
	sem := newDynamicSemaphore(1)
	ctx := context.Background()

	if err := sem.Acquire(ctx); err != nil {
		t.Fatalf("首次 Acquire 失败: %v", err)
	}

	acquired := make(chan struct{})
	go func() {
		if err := sem.Acquire(ctx); err == nil {
			close(acquired)
		}
	}()

	select {
	case <-acquired:
		t.Fatalf("容量为 1 时第二个协程不应提前拿到槽位")
	case <-time.After(40 * time.Millisecond):
	}

	// 热调大至 2 应立即唤醒等待中的协程
	sem.SetLimit(2)
	select {
	case <-acquired:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("SetLimit(2) 后未唤醒阻塞中的 Acquire 协程")
	}
	if sem.InUse() != 2 {
		t.Fatalf("期望 InUse=2，实际 %d", sem.InUse())
	}

	// 热调小至 1 不影响已持有槽位，但新请求必须等待归还到 < 1
	sem.SetLimit(1)
	third := make(chan struct{})
	go func() {
		if err := sem.Acquire(ctx); err == nil {
			close(third)
		}
	}()
	sem.Release() // InUse 2 -> 1，仍等于 limit=1
	select {
	case <-third:
		t.Fatalf("InUse 仍为 1 时第三个协程不应提前拿到槽位")
	case <-time.After(40 * time.Millisecond):
	}
	sem.Release() // InUse 1 -> 0，此时唤醒第三个协程
	select {
	case <-third:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("全部归还后第三个协程未被唤醒")
	}
	sem.Release()
}

func TestDiskWorkerPauseResumeAndLiveHotUpdate(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "pause_test.db"))
	if err != nil {
		t.Fatalf("打开临时 SQLite 失败: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	runtimeCfg, err := config.NewRuntimeManager(ctx, cfg, store)
	if err != nil {
		t.Fatalf("初始化 RuntimeManager 失败: %v", err)
	}

	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	minioCli := minioext.NewClient(cfg.MinIO)
	dlMgr := NewManager(store, manifestSvc, diskMgr, minioCli, runtimeCfg)
	defer dlMgr.Shutdown()

	ar := &activeRun{
		mgr:         dlMgr,
		runID:       "run_disk_pause",
		status:      model.RunStatusRunning,
		workers:     make(map[string]*DiskWorker),
		workerOrder: []string{"disk-p1"},
	}
	diskDir := t.TempDir()
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		RunID:         ar.runID,
		DiskUUID:      "disk-p1",
		Label:         "SSD-P1",
		MountPoint:    diskDir,
		DataRoot:      filepath.Join(diskDir, "minio_data"),
		RuntimeState:  model.DiskStateOnline,
		AssignedItems: 2,
	}, 5*1024*1024*1024, 4, []model.DownloadRunItemView{
		{ID: 101, RunID: ar.runID, EpisodeID: "ep_q1", TaskGroup: "g1", AssignedDiskUUID: "disk-p1"},
	})
	// 模拟 1 条正在下载的 inFlight 条目
	w.mu.Lock()
	w.inFlight[102] = model.DownloadRunItemView{ID: 102, RunID: ar.runID, EpisodeID: "ep_inflight", TaskGroup: "g1", AssignedDiskUUID: "disk-p1"}
	w.mu.Unlock()

	ar.workers["disk-p1"] = w
	dlMgr.mu.Lock()
	dlMgr.activeRuns[ar.runID] = ar
	dlMgr.mu.Unlock()

	// 1. 热更新全局调优参数与单盘备注名、并发流数、预留空间
	dlMgr.ApplyTuningUpdate(model.DownloadTuningConfig{
		EpisodeConcurrencyPerDisk: 3,
		SmallFileConcurrency:      9,
	})
	dlMgr.ApplyDiskConfigUpdate("disk-p1", "硬盘盒1号位-4T", 8, 10*1024*1024*1024)

	if w.episodeSem.Limit() != 3 || w.smallFileSem.Limit() != 9 || w.largeFileSem.Limit() != 8 {
		t.Fatalf("热更新并发上限未生效: ep=%d small=%d large=%d",
			w.episodeSem.Limit(), w.smallFileSem.Limit(), w.largeFileSem.Limit())
	}
	if w.ReserveBytes() != 10*1024*1024*1024 {
		t.Fatalf("热更新预留空间未生效: %d", w.ReserveBytes())
	}
	if tel := w.SampleTelemetry(time.Now()); tel.Label != "硬盘盒1号位-4T" {
		t.Fatalf("热更新单盘备注名未反映到遥测: got=%q", tel.Label)
	}
	dlMgr.ApplyDiskLabelUpdate("disk-p1", "/dev/sde1 (/mnt/temdata1)")
	if tel := w.SampleTelemetry(time.Now()); tel.Label != "/dev/sde1 (/mnt/temdata1)" {
		t.Fatalf("ApplyDiskLabelUpdate 未实时反映到遥测: got=%q", tel.Label)
	}

	// 2. 指定盘暂停：应进入 PAUSED 且保留全部未完成项（不切盘），恢复后回到 ONLINE
	if err := dlMgr.PauseDisk(ctx, ar.runID, "disk-p1"); err != nil {
		t.Fatalf("PauseDisk 失败: %v", err)
	}
	st, _, _, _ := w.StateSnapshot()
	if st != model.DiskStatePaused {
		t.Fatalf("期望磁盘状态 PAUSED，实际 %s", st)
	}
	w.restoreInFlightToQueue()
	if w.PendingCount() != 2 {
		t.Fatalf("暂停后原盘队列应完整保留（期望 2 条），实际 %d 条", w.PendingCount())
	}
	if err := dlMgr.ResumeDisk(ctx, ar.runID, "disk-p1"); err != nil {
		t.Fatalf("ResumeDisk 失败: %v", err)
	}
	st2, _, _, _ := w.StateSnapshot()
	if st2 != model.DiskStateOnline {
		t.Fatalf("恢复后期望磁盘状态 ONLINE，实际 %s", st2)
	}
}

func TestDiskWorkerRapidPauseResumeRestoresInFlight(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "rapid_pause.db"))
	if err != nil {
		t.Fatalf("打开临时 SQLite 失败: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	runtimeCfg, err := config.NewRuntimeManager(ctx, cfg, store)
	if err != nil {
		t.Fatalf("初始化 RuntimeManager 失败: %v", err)
	}
	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	minioCli := minioext.NewClient(cfg.MinIO)
	dlMgr := NewManager(store, manifestSvc, diskMgr, minioCli, runtimeCfg)
	defer dlMgr.Shutdown()

	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()

	ar := &activeRun{
		mgr:         dlMgr,
		runID:       "run_rapid_pr",
		status:      model.RunStatusRunning,
		workers:     make(map[string]*DiskWorker),
		workerOrder: []string{"disk-r1"},
		runCtx:      runCtx,
		cancelFunc:  runCancel,
	}
	diskDir := t.TempDir()
	w := NewDiskWorker(ar, model.DownloadRunDisk{
		RunID:         ar.runID,
		DiskUUID:      "disk-r1",
		Label:         "SSD-R1",
		MountPoint:    diskDir,
		DataRoot:      filepath.Join(diskDir, "minio_data"),
		RuntimeState:  model.DiskStateOnline,
		AssignedItems: 1,
	}, 0, 4, nil)
	ar.workers["disk-r1"] = w

	// 模拟 1 条已处于 inFlight 的在途条目，并占住唯一的 Episode 并发槽，以便精准观察恢复回队头结果（不触发外部 MinIO 请求）
	w.episodeSem.SetLimit(1)
	if err := w.episodeSem.Acquire(ctx); err != nil {
		t.Fatalf("占用 episodeSem 失败: %v", err)
	}
	defer w.episodeSem.Release()

	w.mu.Lock()
	w.inFlight[201] = model.DownloadRunItemView{
		ID: 201, RunID: ar.runID, EpisodeID: "ep_orphan_check", TaskGroup: "g1", AssignedDiskUUID: "disk-r1",
	}
	w.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(runCtx)
	}()

	// 等待 Run 初始化第一代 onlineCancel
	deadline := time.Now().Add(1 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		w.mu.Lock()
		ready = w.onlineCancel != nil
		w.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("DiskWorker.Run 未按预期初始化 onlineCancel")
	}

	// 连续瞬时调用 Pause -> Resume，触发 onlineCtx 取消但 state 迅速回到 ONLINE 的竞态窗口
	if err := w.Pause(); err != nil {
		t.Fatalf("Pause 失败: %v", err)
	}
	if err := w.Resume(); err != nil {
		t.Fatalf("Resume 失败: %v", err)
	}

	// 验证 Run 检测到旧 onlineCtx 取消后会自动将残留 inFlight 恢复回 queue 头部（不会孤儿滞留在 inFlight）
	waitRestored := time.Now().Add(1 * time.Second)
	restoredOK := false
	for time.Now().Before(waitRestored) {
		w.mu.Lock()
		inFlightLen := len(w.inFlight)
		queueLen := len(w.queue)
		firstID := int64(0)
		if queueLen > 0 {
			firstID = w.queue[0].ID
		}
		w.mu.Unlock()
		if inFlightLen == 0 && queueLen == 1 && firstID == 201 {
			restoredOK = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	runCancel()
	<-done

	if !restoredOK {
		w.mu.Lock()
		t.Fatalf("瞬时 Pause->Resume 后期望 inFlight=0 且 queue=[201]，实际 inFlight=%d queue=%d", len(w.inFlight), len(w.queue))
		w.mu.Unlock()
	}
}

func TestCreateAndStartRunDoesNotAttachUnselectedDisks(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "unselected_disk.db"))
	if err != nil {
		t.Fatalf("打开临时 SQLite 失败: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultConfig()
	cfg.MinIO.Endpoint = "127.0.0.1:1"
	cfg.DownloadTuning.MaxRetries = 0
	runtimeCfg, err := config.NewRuntimeManager(ctx, cfg, store)
	if err != nil {
		t.Fatalf("初始化 RuntimeManager 失败: %v", err)
	}

	manifestSvc := manifest.NewService(store)
	diskMgr := disk.NewManager(store)
	minioCli := minioext.NewClient(cfg.MinIO)
	dlMgr := NewManager(store, manifestSvc, diskMgr, minioCli, runtimeCfg)
	defer dlMgr.Shutdown()

	dirSel := filepath.Join(tmpDir, "disk_selected")
	dirUnsel := filepath.Join(tmpDir, "disk_unselected")
	for _, d := range []string{dirSel, dirUnsel} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("创建测试盘目录失败: %v", err)
		}
	}

	sp, err := disk.GetDiskSpace(dirSel)
	if err != nil {
		t.Fatalf("读取磁盘剩余空间失败: %v", err)
	}
	// 让已选盘刚好仅容得下 item1 (16MiB)，容不下 item2 (512MiB)，留足裕量抵消 CI Runner 并发释放几 MB 临时文件的空间波动
	selReserve := sp.FreeBytes - 64*1024*1024
	if selReserve < 0 {
		t.Fatalf("测试盘可用空间不足: %d", sp.FreeBytes)
	}

	selView, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     dirSel,
		Label:          "已选盘",
		DataSubdir:     "minio_data",
		ReserveBytes:   selReserve,
		MaxConcurrency: 2,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册已选盘失败: %v", err)
	}
	unselView, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint:     dirUnsel,
		Label:          "未选盘",
		DataSubdir:     "minio_data",
		ReserveBytes:   0,
		MaxConcurrency: 2,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("注册未选盘失败: %v", err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_partial_sel",
		Name:       "部分启动隔离测试",
		SourceSQL:  "SELECT 1",
		CreatedAt:  now,
		UpdatedAt:  now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_1", LocalRelPath: "g1/ep_1", ExpectedSize: 16 * 1024 * 1024},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g2", FolderName: "ep_2", LocalRelPath: "g2/ep_2", ExpectedSize: 512 * 1024 * 1024},
	})
	if err != nil {
		t.Fatalf("创建测试清单失败: %v", err)
	}

	run, err := dlMgr.CreateAndStartRun(ctx, model.CreateDownloadRunRequest{
		ManifestID:        man.ManifestID,
		RunName:           "仅选单盘批次",
		DiskUUIDs:         []string{selView.DiskUUID},
		DisconnectWaitSec: 30,
		AllowPartialStart: true,
	})
	if err != nil {
		t.Fatalf("CreateAndStartRun 失败: %v", err)
	}

	// 首次部分启动后：已选盘正常绑定且无未选盘；因测试环境 MinIO 不可达，两条条目均可能回退为 unassigned/挂起，但不得包含未选盘
	assertOnlySelected := func(stage string) {
		detail, dErr := store.GetDownloadRunDetail(ctx, run.RunID)
		if dErr != nil {
			t.Fatalf("%s 读取批次详情失败: %v", stage, dErr)
		}
		if len(detail.Disks) != 1 || detail.Disks[0].DiskUUID != selView.DiskUUID {
			t.Fatalf("%s 不应绑定未选盘 %s，实际磁盘列表=%+v", stage, unselView.DiskUUID, detail.Disks)
		}
		dlMgr.mu.RLock()
		ar := dlMgr.activeRuns[run.RunID]
		dlMgr.mu.RUnlock()
		if ar == nil {
			t.Fatalf("%s 批次应仍在 activeRuns 中等待换盘", stage)
		}
		ar.mu.Lock()
		_, hasUnsel := ar.workers[unselView.DiskUUID]
		unassignedLen := ar.unassignedTotalLocked()
		status := ar.status
		ar.mu.Unlock()
		if hasUnsel {
			t.Fatalf("%s 内存 worker 不应包含未选盘", stage)
		}
		if status != model.RunStatusPausedWaitDisk || unassignedLen < 1 {
			t.Fatalf("%s 期望 status=PAUSED_WAIT_DISK 且 unassigned>=1，实际 status=%s unassigned=%d", stage, status, unassignedLen)
		}
	}

	assertOnlySelected("首次创建启动")

	// 暂停后再恢复（running=false 分支），依然不得将未选盘自动拉入
	if err := dlMgr.PauseRun(ctx, run.RunID); err != nil {
		t.Fatalf("PauseRun 失败: %v", err)
	}
	if err := dlMgr.ResumeRun(ctx, run.RunID); err != nil {
		t.Fatalf("ResumeRun 失败: %v", err)
	}
	assertOnlySelected("暂停后恢复")

	// 运行/挂起态不允许删除批次；取消后允许删除并彻底清理 SQLite 记录
	if err := dlMgr.DeleteRun(ctx, run.RunID); err == nil {
		t.Fatalf("运行中批次不应允许直接删除")
	}
	if err := dlMgr.CancelRun(ctx, run.RunID); err != nil {
		t.Fatalf("CancelRun 失败: %v", err)
	}
	if err := dlMgr.DeleteRun(ctx, run.RunID); err != nil {
		t.Fatalf("已取消批次删除失败: %v", err)
	}
	if _, err := store.GetDownloadRunDetail(ctx, run.RunID); err == nil {
		t.Fatalf("已删除批次不应再可查")
	}
}
