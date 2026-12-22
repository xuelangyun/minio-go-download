package downloader

import (
	"bytes"
	"context"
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
			ExpectedSize: 1024,
		},
		{
			ManifestID:   man.ManifestID,
			EpisodeID:    "ep_failed_2",
			Bucket:       "rocp-data",
			MinioPrefix:  "p0/ep_2/",
			TaskGroup:    "group_a",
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
	unassignedLen := len(ar.unassignedQueue)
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
	unassignedAfterRetry := len(ar.unassignedQueue)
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
