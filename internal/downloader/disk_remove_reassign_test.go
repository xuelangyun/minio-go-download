package downloader

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"minio-downloader/internal/config"
	"minio-downloader/internal/disk"
	"minio-downloader/internal/manifest"
	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
	"minio-downloader/internal/sqlite"
)

func setupDiskOpsTestEnv(t *testing.T) (context.Context, *sqlite.Store, *disk.Manager, *Manager) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(tmpDir, "disk_ops.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	baseCfg := config.DefaultConfig()
	baseCfg.MinIO.Endpoint = "127.0.0.1:1"
	runtimeCfg, err := config.NewRuntimeManager(ctx, baseCfg, store)
	if err != nil {
		t.Fatalf("初始化运行时配置失败: %v", err)
	}
	diskMgr := disk.NewManager(store)
	manSvc := manifest.NewService(store)
	minioClient := minioext.NewClient(runtimeCfg.Get().MinIO)
	dlMgr := NewManager(store, manSvc, diskMgr, minioClient, runtimeCfg)
	return ctx, store, diskMgr, dlMgr
}

func TestResolveSafeEpisodeDirSafety(t *testing.T) {
	root := filepath.Join(t.TempDir(), "minio_data")
	if got, err := resolveSafeEpisodeDir(root, "groupA/ep_1"); err != nil || got != filepath.Join(root, "groupA", "ep_1") {
		t.Fatalf("合法路径解析失败: got=%q err=%v", got, err)
	}
	for _, bad := range []string{"", ".", "..", "../outside", "a/../../outside", ".staging", ".staging/run_1"} {
		if got, err := resolveSafeEpisodeDir(root, bad); err == nil {
			t.Fatalf("非法路径 %q 应被拒绝，实际返回 %q", bad, got)
		}
	}
}

func TestRemoveDiskFromActiveRunReassignsAndDeletesEmptyDisk(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirA := filepath.Join(tmpDir, "disk_a")
	dirB := filepath.Join(tmpDir, "disk_b")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}

	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatalf("注册盘A失败: %v", err)
	}
	dB, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirB, Label: "盘B", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatalf("注册盘B失败: %v", err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_remove_1", Name: "移出测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_1", LocalRelPath: "g1/ep_1", ExpectedSize: 1024},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g2", FolderName: "ep_2", LocalRelPath: "g2/ep_2", ExpectedSize: 2048},
	})
	if err != nil {
		t.Fatalf("创建清单失败: %v", err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_remove_active_1"
	runSummary := model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "单盘移出测试",
		Status: model.RunStatusRunning, TotalItems: 2, ExpectedBytes: 3072, CreatedAt: now, StartedAt: now,
	}
	runDisks := []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStatePaused, AssignedItems: 1, AssignedBytes: 1024},
		{RunID: runID, DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 1, AssignedBytes: 2048},
	}
	runItems := []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_1", Status: model.ItemStatusPending, ExpectedBytes: 1024, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "g2/ep_2", Status: model.ItemStatusPending, ExpectedBytes: 2048, TaskGroup: "g2"},
	}
	if err := store.CreateDownloadRun(ctx, runSummary, runDisks, runItems); err != nil {
		t.Fatalf("创建批次失败: %v", err)
	}
	itemsPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}

	// 构造活跃批次：盘A处于 PAUSED（含 1 条待下），盘B处于 ONLINE
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:         dlMgr,
		runID:       runID,
		runName:     runSummary.RunName,
		totalItems:  2,
		status:      model.RunStatusRunning,
		workers:     make(map[string]*DiskWorker),
		workerOrder: []string{dA.DiskUUID, dB.DiskUUID},
		runCtx:      runCtx,
		cancelFunc:  cancel,
	}
	wA := NewDiskWorker(ar, runDisks[0], 0, 2, []model.DownloadRunItemView{itemsPage.Items[0]})
	wB := NewDiskWorker(ar, runDisks[1], 0, 2, []model.DownloadRunItemView{itemsPage.Items[1]})
	ar.workers[dA.DiskUUID] = wA
	ar.workers[dB.DiskUUID] = wB
	ar.workerCount.Store(2)
	dlMgr.mu.Lock()
	dlMgr.activeRuns[runID] = ar
	dlMgr.mu.Unlock()
	ar.startWorker(wA)

	stagingDir := filepath.Join(dA.DataRoot, ".staging", runID, "ep_1")
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := dlMgr.RemoveDiskFromRun(ctx, runID, dA.DiskUUID, model.RemoveDiskRequest{DeleteCompletedData: false})
	if err != nil {
		t.Fatalf("RemoveDiskFromRun 失败: %v", err)
	}
	if !res.DiskRemoved || res.ReassignedCount != 1 || res.UnassignedCount != 0 || res.RunStatus != model.RunStatusRunning {
		t.Fatalf("移出并改派结果异常: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dA.DataRoot, ".staging", runID)); !os.IsNotExist(err) {
		t.Fatalf("移出盘后不应残留 .staging/%s: err=%v", runID, err)
	}

	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Disks) != 1 || detail.Disks[0].DiskUUID != dB.DiskUUID {
		t.Fatalf("空盘A应已从批次移除，实际绑定盘=%+v", detail.Disks)
	}
	if wB.PendingCount() != 2 {
		t.Fatalf("盘B应承接改派后的 2 条待下项，实际=%d", wB.PendingCount())
	}
}

func TestRemoveDiskKeepsRecordWhenCompletedItemsExist(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirA := filepath.Join(tmpDir, "disk_a")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_remove_2", Name: "保留已完成测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_done", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_done", LocalRelPath: "g1/ep_done", ExpectedSize: 1024},
		{EpisodeID: "ep_todo", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g2", FolderName: "ep_todo", LocalRelPath: "g2/ep_todo", ExpectedSize: 2048},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_remove_keep_history"
	runSummary := model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "保留历史移出测试",
		Status: model.RunStatusRunning, TotalItems: 2, CompletedItems: 1, ExpectedBytes: 3072, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}
	runDisks := []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStatePaused, AssignedItems: 2, CompletedItems: 1, AssignedBytes: 3072, WrittenBytes: 1024},
	}
	runItems := []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_done", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g2/ep_todo", Status: model.ItemStatusPending, ExpectedBytes: 2048, TaskGroup: "g2"},
	}
	if err := store.CreateDownloadRun(ctx, runSummary, runDisks, runItems); err != nil {
		t.Fatal(err)
	}
	itemsPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Status: model.ItemStatusPending, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:         dlMgr,
		runID:       runID,
		runName:     runSummary.RunName,
		totalItems:  2,
		status:      model.RunStatusRunning,
		workers:     make(map[string]*DiskWorker),
		workerOrder: []string{dA.DiskUUID},
		runCtx:      runCtx,
		cancelFunc:  cancel,
	}
	wA := NewDiskWorker(ar, runDisks[0], 0, 2, itemsPage.Items)
	ar.workers[dA.DiskUUID] = wA
	ar.workerCount.Store(1)
	dlMgr.mu.Lock()
	dlMgr.activeRuns[runID] = ar
	dlMgr.mu.Unlock()

	res, err := dlMgr.RemoveDiskFromRun(ctx, runID, dA.DiskUUID, model.RemoveDiskRequest{DeleteCompletedData: false})
	if err != nil {
		t.Fatalf("RemoveDiskFromRun 失败: %v", err)
	}
	if res.DiskRemoved {
		t.Fatalf("包含已完成记录的盘不应删除 download_run_disks 行")
	}
	if res.ReassignedCount != 0 || res.UnassignedCount != 1 || res.RunStatus != model.RunStatusPausedWaitDisk {
		t.Fatalf("无其他可用盘时期望 1 条挂起且状态 PAUSED_WAIT_DISK，实际=%+v", res)
	}

	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Disks) != 1 || detail.Disks[0].RuntimeState != model.DiskStateOffline || detail.Disks[0].CompletedItems != 1 || detail.Disks[0].AssignedItems != 1 {
		t.Fatalf("已完成盘台账状态异常: %+v", detail.Disks)
	}
}

func TestPreviewAndRemoveDiskDeletingCompletedDataReassignsAll(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirA := filepath.Join(tmpDir, "disk_a")
	dirB := filepath.Join(tmpDir, "disk_b")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "误拉盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dB, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirB, Label: "目标盘B", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_del_completed", Name: "删除已完成并改派测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_done_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_done_1", LocalRelPath: "g1/ep_done_1", ExpectedSize: 1024},
		{EpisodeID: "ep_todo_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g2", FolderName: "ep_todo_2", LocalRelPath: "g2/ep_todo_2", ExpectedSize: 2048},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_delete_completed_1"
	runSummary := model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "批次A",
		Status: model.RunStatusRunning, TotalItems: 2, CompletedItems: 1, ExpectedBytes: 3072, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}
	runDisks := []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStatePaused, AssignedItems: 2, CompletedItems: 1, AssignedBytes: 3072, WrittenBytes: 1024},
		{RunID: runID, DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 0, AssignedBytes: 0},
	}
	runItems := []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_done_1", Status: model.ItemStatusCompleted, FileCount: 2, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g2/ep_todo_2", Status: model.ItemStatusPending, ExpectedBytes: 2048, TaskGroup: "g2"},
	}
	if err := store.CreateDownloadRun(ctx, runSummary, runDisks, runItems); err != nil {
		t.Fatal(err)
	}
	pendingPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Status: model.ItemStatusPending, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}

	// 在盘A真实写入：本批次已完成目录、本批次随盘 CSV、以及另一个批次（批次B）的数据目录
	epDoneDir := filepath.Join(dA.DataRoot, "g1", "ep_done_1")
	otherRunDir := filepath.Join(dA.DataRoot, "other_batch", "keep_me")
	if err := os.MkdirAll(epDoneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherRunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(epDoneDir, "data.bin"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherRunDir, "keep.bin"), []byte("batchB"), 0o644); err != nil {
		t.Fatal(err)
	}
	csvPath := NewDiskCSVWriter(dA.DataRoot, runID).FilePath()
	if err := os.WriteFile(csvPath, []byte("header\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:         dlMgr,
		runID:       runID,
		runName:     runSummary.RunName,
		totalItems:  2,
		status:      model.RunStatusRunning,
		workers:     make(map[string]*DiskWorker),
		workerOrder: []string{dA.DiskUUID, dB.DiskUUID},
		runCtx:      runCtx,
		cancelFunc:  cancel,
	}
	ar.completedItems.Store(1)
	ar.downloadedBytes.Store(1024)
	wA := NewDiskWorker(ar, runDisks[0], 0, 2, pendingPage.Items)
	wB := NewDiskWorker(ar, runDisks[1], 0, 2, nil)
	ar.workers[dA.DiskUUID] = wA
	ar.workers[dB.DiskUUID] = wB
	ar.workerCount.Store(2)

	// 同时模拟另一个活跃批次（批次B）也在使用盘A
	arOther := &activeRun{
		runID:   "run_batch_b",
		runName: "批次B",
		workers: map[string]*DiskWorker{dA.DiskUUID: wA},
	}
	dlMgr.mu.Lock()
	dlMgr.activeRuns[runID] = ar
	dlMgr.activeRuns[arOther.runID] = arOther
	dlMgr.mu.Unlock()

	// 1. 先验证移出前预览核对接口
	preview, err := dlMgr.PreviewRemoveDiskFromRun(ctx, runID, dA.DiskUUID)
	if err != nil {
		t.Fatalf("PreviewRemoveDiskFromRun 失败: %v", err)
	}
	if !preview.DiskOnline || preview.PendingItems != 1 || preview.CompletedItems != 1 || preview.CompletedBytes != 1024 {
		t.Fatalf("预览汇总异常: %+v", preview)
	}
	if !preview.ManifestCSVExists || len(preview.CompletedSample) != 1 || !preview.CompletedSample[0].ExistsOnDisk {
		t.Fatalf("预览样本/CSV状态异常: %+v", preview)
	}
	if len(preview.OtherActiveRunNames) != 1 || preview.OtherActiveRunNames[0] != "批次B" {
		t.Fatalf("期望提示其他活跃批次「批次B」，实际=%v", preview.OtherActiveRunNames)
	}

	// 2. 执行移出并删除已完成数据再改派
	res, err := dlMgr.RemoveDiskFromRun(ctx, runID, dA.DiskUUID, model.RemoveDiskRequest{DeleteCompletedData: true})
	if err != nil {
		t.Fatalf("RemoveDiskFromRun(DeleteCompletedData=true) 失败: %v", err)
	}
	if !res.DiskRemoved || res.DeletedCompletedItems != 1 || res.DeletedCompletedBytes != 1024 {
		t.Fatalf("删除已完成数据结果异常: %+v", res)
	}
	if res.ReassignedCount != 2 || res.UnassignedCount != 0 || res.RunStatus != model.RunStatusRunning {
		t.Fatalf("期望 2 条全部改派到盘B，实际=%+v", res)
	}

	// 3. 验证物理磁盘：本批次已完成目录与 CSV 已删除，空父目录 g1 已回收，但批次B文件完好无损
	if _, err := os.Stat(epDoneDir); !os.IsNotExist(err) {
		t.Fatalf("本批次已完成目录应已物理删除: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dA.DataRoot, "g1")); !os.IsNotExist(err) {
		t.Fatalf("空的父目录 g1 应已顺手回收: err=%v", err)
	}
	if _, err := os.Stat(csvPath); !os.IsNotExist(err) {
		t.Fatalf("本批次随盘 CSV 应已删除: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(otherRunDir, "keep.bin")); err != nil {
		t.Fatalf("批次B数据绝不能被误删: err=%v", err)
	}

	// 4. 验证内存计数与 SQLite 状态回滚一致
	if ar.completedItems.Load() != 0 || ar.downloadedBytes.Load() != 0 {
		t.Fatalf("内存完成计数应已回滚为 0，实际 completed=%d bytes=%d", ar.completedItems.Load(), ar.downloadedBytes.Load())
	}
	if wB.PendingCount() != 2 {
		t.Fatalf("盘B应承接全部 2 条（1条原PENDING + 1条删除重置），实际=%d", wB.PendingCount())
	}
	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Disks) != 1 || detail.Disks[0].DiskUUID != dB.DiskUUID || detail.Run.CompletedItems != 0 || detail.Run.DownloadedBytes != 0 {
		t.Fatalf("SQLite 批次与磁盘状态回滚异常: run=%+v disks=%+v", detail.Run, detail.Disks)
	}
}

func TestResumeRunWithExplicitDisksOnlyAttachesSelected(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirBound := filepath.Join(tmpDir, "disk_bound")
	dirWant := filepath.Join(tmpDir, "disk_want")
	dirOtherBatch := filepath.Join(tmpDir, "disk_other_batch")
	for _, d := range []string{dirBound, dirWant, dirOtherBatch} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	dBound, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirBound, Label: "原盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dWant, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirWant, Label: "目标新盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dOther, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirOtherBatch, Label: "其他批次盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_select_resume", Name: "指定选盘重分配测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_u1", Bucket: "b", MinioPrefix: "p/u1/", TaskGroup: "g1", FolderName: "ep_u1", LocalRelPath: "g1/ep_u1", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_explicit_attach"
	runSummary := model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "指定加盘测试",
		Status: model.RunStatusPausedWaitDisk, TotalItems: 1, ExpectedBytes: 1024, CreatedAt: now, StartedAt: now,
	}
	runDisks := []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dBound.DiskUUID, Label: dBound.Label, MountPoint: dBound.MountPoint, DataRoot: dBound.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateFull},
	}
	runItems := []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: "", LocalRelPath: "g1/ep_u1", Status: model.ItemStatusPending, ExpectedBytes: 1024, TaskGroup: "g1"},
	}
	if err := store.CreateDownloadRun(ctx, runSummary, runDisks, runItems); err != nil {
		t.Fatal(err)
	}
	itemsPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:             dlMgr,
		runID:           runID,
		runName:         runSummary.RunName,
		totalItems:      1,
		status:          model.RunStatusPausedWaitDisk,
		workers:         make(map[string]*DiskWorker),
		workerOrder:     []string{dBound.DiskUUID},
		unassignedQueue: itemsPage.Items,
		runCtx:          runCtx,
		cancelFunc:      cancel,
	}
	wBound := NewDiskWorker(ar, runDisks[0], 0, 2, nil)
	ar.workers[dBound.DiskUUID] = wBound
	ar.workerCount.Store(1)
	dlMgr.mu.Lock()
	dlMgr.activeRuns[runID] = ar
	dlMgr.mu.Unlock()
	defer func() {
		_ = dlMgr.PauseRun(context.Background(), runID)
	}()

	if err := dlMgr.ResumeRunWithDisks(ctx, runID, []string{dWant.DiskUUID}); err != nil {
		t.Fatalf("ResumeRunWithDisks 失败: %v", err)
	}

	ar.mu.Lock()
	_, hasWant := ar.workers[dWant.DiskUUID]
	_, hasOther := ar.workers[dOther.DiskUUID]
	ar.mu.Unlock()

	if !hasWant {
		t.Fatalf("期望目标新盘 %s 已加入活跃 workers", dWant.DiskUUID)
	}
	if hasOther {
		t.Fatalf("未勾选的其他批次在线盘 %s 不应被误拉入本批次", dOther.DiskUUID)
	}

	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range detail.Disks {
		if d.DiskUUID == dOther.DiskUUID {
			t.Fatalf("SQLite download_run_disks 中不应出现未勾选盘 %s", dOther.DiskUUID)
		}
	}
}

func TestRemoveDiskPreservesSharedRelPathReferencedByOtherRun(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirA := filepath.Join(tmpDir, "disk_shared")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "共享盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_shared_path", Name: "同盘共享目录测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_shared", Bucket: "b", MinioPrefix: "p/shared/", TaskGroup: "g1", FolderName: "ep_shared", LocalRelPath: "g1/ep_shared", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	// 批次 B 已在同一块盘完成了相同 local_rel_path
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: "run_shared_b", ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "批次B",
		Status: model.RunStatusCompleted, TotalItems: 1, CompletedItems: 1, ExpectedBytes: 1024, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: "run_shared_b", DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 1024, WrittenBytes: 1024},
	}, []model.DownloadRunItemView{
		{RunID: "run_shared_b", ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_shared", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
	}); err != nil {
		t.Fatal(err)
	}

	// 批次 A 也在同一块盘完成了相同 local_rel_path（PAUSED 状态）
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: "run_shared_a", ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "批次A",
		Status: model.RunStatusPaused, TotalItems: 1, CompletedItems: 1, ExpectedBytes: 1024, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: "run_shared_a", DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 1024, WrittenBytes: 1024},
	}, []model.DownloadRunItemView{
		{RunID: "run_shared_a", ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_shared", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
	}); err != nil {
		t.Fatal(err)
	}

	sharedDir := filepath.Join(dA.DataRoot, "g1", "ep_shared")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sharedFile := filepath.Join(sharedDir, "keep.bin")
	if err := os.WriteFile(sharedFile, []byte("shared-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	preview, err := dlMgr.PreviewRemoveDiskFromRun(ctx, "run_shared_a", dA.DiskUUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.CompletedSample) != 1 || !preview.CompletedSample[0].SharedByOtherRun {
		t.Fatalf("期望预览标记 SharedByOtherRun=true，实际=%+v", preview.CompletedSample)
	}

	res, err := dlMgr.RemoveDiskFromRun(ctx, "run_shared_a", dA.DiskUUID, model.RemoveDiskRequest{DeleteCompletedData: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DiskRemoved || res.DeletedCompletedItems != 0 || res.UnassignedCount != 1 {
		t.Fatalf("共享目录不应物理删除，但批次A条目应重置挂起且盘移除，实际=%+v", res)
	}
	if _, err := os.Stat(sharedFile); err != nil {
		t.Fatalf("同盘其他未取消批次共享文件不应被误删: %v", err)
	}
}

func TestRemovedDiskWithHistoryStaysOfflineAfterPauseResume(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirA := filepath.Join(tmpDir, "disk_removed_keep")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "已移出盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_stay_offline", Name: "移出后不复活测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_done", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_done", LocalRelPath: "g1/ep_done", ExpectedSize: 1024},
		{EpisodeID: "ep_unassigned", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g2", FolderName: "ep_unassigned", LocalRelPath: "g2/ep_unassigned", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_stay_offline"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "重启不复活测试",
		Status: model.RunStatusPaused, TotalItems: 2, CompletedItems: 1, ExpectedBytes: 2048, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOffline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 1024, WrittenBytes: 1024},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_done", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: "", LocalRelPath: "g2/ep_unassigned", Status: model.ItemStatusPending, ExpectedBytes: 1024, TaskGroup: "g2"},
	}); err != nil {
		t.Fatal(err)
	}

	// 恢复运行：虽然 dA 在系统里在线且启用，但它在当前批次已处于 OFFLINE 且名下无待下项，不应被自动复活成 ONLINE
	if err := dlMgr.ResumeRun(ctx, runID); err != nil {
		t.Fatalf("ResumeRun 失败: %v", err)
	}
	defer func() {
		_ = dlMgr.PauseRun(context.Background(), runID)
	}()

	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Disks) != 1 || detail.Disks[0].RuntimeState != model.DiskStateOffline {
		t.Fatalf("已移出的盘在恢复运行后应保持 OFFLINE，实际=%+v", detail.Disks)
	}
}

func TestReassignSkipsAndMarksOfflineStaleMountDeviceID(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirOld := filepath.Join(tmpDir, "disk_old_dev")
	dirNew := filepath.Join(tmpDir, "disk_new_dev")
	for _, d := range []string{dirOld, dirNew} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dOld, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirOld, Label: "旧盘(设备号失效)", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dNew, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirNew, Label: "新盘(正常)", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_stale_dev", Name: "挂载设备号校验测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_done", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_done", LocalRelPath: "g1/ep_done", ExpectedSize: 1024},
		{EpisodeID: "ep_u1", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g1", FolderName: "ep_u1", LocalRelPath: "g1/ep_u1", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_stale_dev"
	runDisks := []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dOld.DiskUUID, Label: dOld.Label, MountPoint: dOld.MountPoint, DataRoot: dOld.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 1024, WrittenBytes: 1024},
		{RunID: runID, DiskUUID: dNew.DiskUUID, Label: dNew.Label, MountPoint: dNew.MountPoint, DataRoot: dNew.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline},
	}
	runItems := []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dOld.DiskUUID, LocalRelPath: "g1/ep_done", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: "", LocalRelPath: "g1/ep_u1", Status: model.ItemStatusPending, ExpectedBytes: 1024, TaskGroup: "g1"},
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "设备号变更拦截测试",
		Status: model.RunStatusPausedWaitDisk, TotalItems: 2, CompletedItems: 1, ExpectedBytes: 2048, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}, runDisks, runItems); err != nil {
		t.Fatal(err)
	}
	pendingPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Status: model.ItemStatusPending, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:         dlMgr,
		runID:       runID,
		runName:     "设备号变更拦截测试",
		totalItems:  2,
		status:      model.RunStatusPausedWaitDisk,
		workers:     make(map[string]*DiskWorker),
		workerOrder: []string{dOld.DiskUUID, dNew.DiskUUID},
		runCtx:      runCtx,
		cancelFunc:  cancel,
	}
	wOld := NewDiskWorker(ar, runDisks[0], 0, 2, nil)
	wOld.AddTaskGroups("g1")
	// 模拟旧盘已卸载/换盘导致底层挂载设备号变化（即便旧盘优先级更高且命中共组亲和性）
	wOld.mu.Lock()
	if wOld.expectedDevID == 0 {
		wOld.expectedDevID = 999999991
	} else {
		wOld.expectedDevID++
	}
	wOld.mu.Unlock()
	wNew := NewDiskWorker(ar, runDisks[1], 0, 2, nil)
	ar.workers[dOld.DiskUUID] = wOld
	ar.workers[dNew.DiskUUID] = wNew
	ar.workerCount.Store(2)

	res := ar.reassignItemsFromDisk(ctx, "", pendingPage.Items, "换盘恢复重分配")
	if res.ReassignedCount != 1 || res.UnassignedCount != 0 || res.RunStatus != model.RunStatusRunning {
		t.Fatalf("期望 1 条全部改派到新盘且状态为 RUNNING，实际=%+v", res)
	}
	oldState, _, _, oldErr := wOld.StateSnapshot()
	if oldState != model.DiskStateOffline || oldErr == "" {
		t.Fatalf("设备号失效的旧 worker 应自动标记 OFFLINE 并记录原因，实际 state=%s err=%q", oldState, oldErr)
	}
	if wOld.PendingCount() != 0 || wNew.PendingCount() != 1 {
		t.Fatalf("期望旧盘 0 待下、新盘 1 待下，实际 old=%d new=%d", wOld.PendingCount(), wNew.PendingCount())
	}

	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range detail.Disks {
		if d.DiskUUID == dOld.DiskUUID && d.RuntimeState != model.DiskStateOffline {
			t.Fatalf("SQLite 中旧盘状态应同步更新为 OFFLINE，实际=%s", d.RuntimeState)
		}
	}
	afterItems, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Status: model.ItemStatusPending, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(afterItems.Items) != 1 || afterItems.Items[0].AssignedDiskUUID != dNew.DiskUUID {
		t.Fatalf("待分配条目应直接派给新盘 %s，实际=%+v", dNew.DiskUUID, afterItems.Items)
	}
}

func TestReassignSkipsOldWorkerWhenSameMountPointSwappedToNewDisk(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	// 同一个挂载点路径（模拟 /mnt/temdata1 直接拔旧盘插新盘）
	sharedSlot := filepath.Join(tmpDir, "temdata1")
	if err := os.MkdirAll(sharedSlot, 0o755); err != nil {
		t.Fatal(err)
	}

	dOld, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: sharedSlot, Label: "旧盘1", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_same_mount_swap", Name: "同挂载点直接换盘测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_done", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_done", LocalRelPath: "g1/ep_done", ExpectedSize: 1024},
		{EpisodeID: "ep_rest", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g1", FolderName: "ep_rest", LocalRelPath: "g1/ep_rest", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_same_mount_swap"
	runDisks := []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dOld.DiskUUID, Label: dOld.Label, MountPoint: sharedSlot, DataRoot: dOld.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 1024, WrittenBytes: 1024},
	}
	runItems := []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dOld.DiskUUID, LocalRelPath: "g1/ep_done", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: "", LocalRelPath: "g1/ep_rest", Status: model.ItemStatusPending, ExpectedBytes: 1024, TaskGroup: "g1"},
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "同挂载点换盘测试",
		Status: model.RunStatusPausedWaitDisk, TotalItems: 2, CompletedItems: 1, ExpectedBytes: 2048, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}, runDisks, runItems); err != nil {
		t.Fatal(err)
	}
	pendingPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Status: model.ItemStatusPending, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:             dlMgr,
		runID:           runID,
		runName:         "同挂载点换盘测试",
		totalItems:      2,
		status:          model.RunStatusPausedWaitDisk,
		workers:         make(map[string]*DiskWorker),
		workerOrder:     []string{dOld.DiskUUID},
		unassignedQueue: pendingPage.Items,
		runCtx:          runCtx,
		cancelFunc:      cancel,
	}
	wOld := NewDiskWorker(ar, runDisks[0], 0, 2, nil)
	wOld.AddTaskGroups("g1")
	ar.workers[dOld.DiskUUID] = wOld
	ar.workerCount.Store(1)
	dlMgr.mu.Lock()
	dlMgr.activeRuns[runID] = ar
	dlMgr.mu.Unlock()
	defer func() {
		_ = dlMgr.PauseRun(context.Background(), runID)
	}()

	// 模拟用户未移出旧盘，直接在同一个挂载点 /temdata1 拔旧盘换上新空白盘并注册
	if err := os.Remove(filepath.Join(sharedSlot, disk.IdentityFileName)); err != nil {
		t.Fatal(err)
	}
	dNew, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: sharedSlot, Label: "新盘2", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dNew.DiskUUID == dOld.DiskUUID {
		t.Fatalf("换上的新盘应生成独立 UUID，实际相同: %s", dNew.DiskUUID)
	}

	// 用户点击「选盘分配剩余」并勾选新盘 dNew
	if err := dlMgr.ResumeRunWithDisks(ctx, runID, []string{dNew.DiskUUID}); err != nil {
		t.Fatalf("ResumeRunWithDisks 失败: %v", err)
	}

	oldState, _, _, _ := wOld.StateSnapshot()
	if oldState != model.DiskStateOffline {
		t.Fatalf("同挂载点已换新盘后，旧 worker 应自动标记 OFFLINE，实际=%s", oldState)
	}
	if wOld.PendingCount() != 0 {
		t.Fatalf("旧 worker 不应再被派入任务，实际 pending=%d", wOld.PendingCount())
	}

	afterItems, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundNew := false
	for _, it := range afterItems.Items {
		if it.EpisodeID == "ep_rest" {
			if it.AssignedDiskUUID != dNew.DiskUUID {
				t.Fatalf("ep_rest 应直接分给新盘 %s，而不是误派给旧盘 %s", dNew.DiskUUID, it.AssignedDiskUUID)
			}
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("未找到待分配条目 ep_rest")
	}
}

func TestIdleOnlineWorkerSampleTelemetryDetectsSwappedDiskAndMarksOffline(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	slot := filepath.Join(tmpDir, "temdata_idle")
	if err := os.MkdirAll(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	dOld, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: slot, Label: "已下完旧盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_idle_swap", Name: "运行中空闲盘换盘检测测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_done", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_done", LocalRelPath: "g1/ep_done", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_idle_swap"
	runDisk := model.DownloadRunDisk{
		RunID: runID, DiskUUID: dOld.DiskUUID, Label: dOld.Label, MountPoint: slot, DataRoot: dOld.DataRoot,
		PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: 1024, WrittenBytes: 1024,
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "空闲盘换盘检测",
		Status: model.RunStatusRunning, TotalItems: 1, CompletedItems: 1, ExpectedBytes: 1024, DownloadedBytes: 1024, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{runDisk}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dOld.DiskUUID, LocalRelPath: "g1/ep_done", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1024, ActualBytes: 1024, TaskGroup: "g1"},
	}); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:         dlMgr,
		runID:       runID,
		runName:     "空闲盘换盘检测",
		totalItems:  1,
		status:      model.RunStatusRunning,
		workers:     make(map[string]*DiskWorker),
		workerOrder: []string{dOld.DiskUUID},
		runCtx:      runCtx,
		cancelFunc:  cancel,
	}
	w := NewDiskWorker(ar, runDisk, 0, 2, nil)
	ar.workers[dOld.DiskUUID] = w

	// 1. 换盘前采样：应保持 ONLINE 并正常返回空间容量
	t0 := time.Now()
	telBefore := w.SampleTelemetry(t0)
	if telBefore.RuntimeState != model.DiskStateOnline || telBefore.TotalBytes <= 0 {
		t.Fatalf("换盘前空闲盘应为 ONLINE 且带容量信息，实际=%+v", telBefore)
	}

	// 2. 同挂载点换上新盘（覆盖新 UUID）
	if err := os.Remove(filepath.Join(slot, disk.IdentityFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: slot, Label: "同槽新盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. 推进超过 3 秒空闲复核窗口后触发异步挂载身份校验，轮询等待其完成且不阻塞当前采样帧
	verifyAt := t0.Add(idleMountVerifyInterval + time.Second)
	telAfter := w.SampleTelemetry(verifyAt)
	deadline := time.Now().Add(2 * time.Second)
	for telAfter.RuntimeState != model.DiskStateOffline && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		telAfter = w.SampleTelemetry(verifyAt.Add(time.Second))
	}
	if telAfter.RuntimeState != model.DiskStateOffline {
		t.Fatalf("同挂载点换盘后空闲盘应自动转为 OFFLINE，实际=%+v", telAfter)
	}
	if telAfter.TotalBytes != 0 || telAfter.FreeBytes != 0 || telAfter.IO != nil {
		t.Fatalf("转为 OFFLINE 后不应再错显新盘空间与 IO，实际 total=%d free=%d io=%+v", telAfter.TotalBytes, telAfter.FreeBytes, telAfter.IO)
	}
	if telAfter.LastError == "" {
		t.Fatalf("转为 OFFLINE 后应记录换盘离线原因")
	}

	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Disks) != 1 || detail.Disks[0].RuntimeState != model.DiskStateOffline {
		t.Fatalf("SQLite download_run_disks 应同步更新为 OFFLINE，实际=%+v", detail.Disks)
	}
}

func TestRunSizeReconciliationWithOfflineDiskAndUnassignedBytes(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirOff := filepath.Join(tmpDir, "disk_offline_reconcile")
	if err := os.MkdirAll(dirOff, 0o755); err != nil {
		t.Fatal(err)
	}
	dOff, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirOff, Label: "停用离线盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_reconcile_bytes", Name: "总大小独立对账测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		// 已完成项：预估 1000B，实际写入 1200B（模拟 PG 预估与 MinIO 真实大小不同）
		{EpisodeID: "ep_done", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_done", LocalRelPath: "g1/ep_done", ExpectedSize: 1000},
		// 仍在离线盘上的待下项：预估 3000B，启动恢复时应退回待分配
		{EpisodeID: "ep_pend", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g1", FolderName: "ep_pend", LocalRelPath: "g1/ep_pend", ExpectedSize: 3000},
		// 原本就未分配的待下项：预估 6000B
		{EpisodeID: "ep_unassigned", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "g2", FolderName: "ep_unassigned", LocalRelPath: "g2/ep_unassigned", ExpectedSize: 6000},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_reconcile_bytes"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "对账测试批次",
		Status: model.RunStatusPaused, TotalItems: 3, CompletedItems: 1, ExpectedBytes: 10000, DownloadedBytes: 1200, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dOff.DiskUUID, Label: dOff.Label, MountPoint: dirOff, DataRoot: dOff.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 2, CompletedItems: 1, AssignedBytes: 4000, WrittenBytes: 1200},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dOff.DiskUUID, LocalRelPath: "g1/ep_done", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 1000, ActualBytes: 1200, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dOff.DiskUUID, LocalRelPath: "g1/ep_pend", Status: model.ItemStatusPending, ExpectedBytes: 3000, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[2].ID, AssignedDiskUUID: "", LocalRelPath: "g2/ep_unassigned", Status: model.ItemStatusPending, ExpectedBytes: 6000, TaskGroup: "g2"},
	}); err != nil {
		t.Fatal(err)
	}

	// 启动恢复：停用盘 dOff 的 ep_pend(3000B) 退回待分配；dOff 保留 ep_done(expected=1000B, actual=1200B)
	if err := dlMgr.ResumeRun(ctx, runID); err != nil {
		t.Fatalf("ResumeRun 失败: %v", err)
	}
	defer func() {
		_ = dlMgr.PauseRun(context.Background(), runID)
	}()

	tels := dlMgr.ActiveRunsTelemetry()
	if len(tels) != 1 {
		t.Fatalf("期望 1 条活跃遥测，实际=%d", len(tels))
	}
	tel := tels[0]
	if tel.UnassignedItems != 2 || tel.UnassignedBytes != 9000 {
		t.Fatalf("期望待分配 2 条 / 9000B，实际 items=%d bytes=%d", tel.UnassignedItems, tel.UnassignedBytes)
	}
	if len(tel.Disks) != 1 {
		t.Fatalf("期望 1 块盘遥测，实际=%d", len(tel.Disks))
	}
	// 关键断言：各盘分配预估(1000) + 待分配预估(9000) == 批次总预估(10000)，不得把 actual_bytes(1200) 混入 AssignedBytes
	if tel.Disks[0].AssignedBytes != 1000 || tel.Disks[0].WrittenBytes != 1200 {
		t.Fatalf("期望盘 AssignedBytes=1000 WrittenBytes=1200，实际 assigned=%d written=%d", tel.Disks[0].AssignedBytes, tel.Disks[0].WrittenBytes)
	}
	if tel.Disks[0].AssignedBytes+tel.UnassignedBytes != tel.ExpectedBytes {
		t.Fatalf("预估总大小对账失败: disk=%d + unassigned=%d != expected=%d",
			tel.Disks[0].AssignedBytes, tel.UnassignedBytes, tel.ExpectedBytes)
	}

	// 验证详情接口独立返回的 unassigned_items / unassigned_bytes 同样精确一致
	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.UnassignedItems != 2 || detail.UnassignedBytes != 9000 {
		t.Fatalf("详情接口期望待分配 2 条 / 9000B，实际 items=%d bytes=%d", detail.UnassignedItems, detail.UnassignedBytes)
	}
}

func TestReassignSubtractsPendingExpectedBytesToPreventOversubscription(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirA := filepath.Join(tmpDir, "disk_no_oversell")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	// 使用 100 MiB 量级避免同盘 SQLite WAL / 身份文件几十 KB 写入造成 FreeBytes 抖动
	const miB int64 = 1024 * 1024
	const budgetBytes = 300 * miB
	const existingSize = 250 * miB
	const bigSize = 100 * miB
	const smallSize = 40 * miB

	spCheck, err := disk.GetDiskSpace(dirA)
	if err != nil {
		t.Fatal(err)
	}
	if spCheck.FreeBytes < 500*miB {
		t.Skip("测试临时盘可用空间不足 500 MiB")
	}

	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "受限盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_no_oversell", Name: "防超卖重分配测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		// 盘 A 队列里已经排了 250 MiB（剩余真实可用额度仅 50 MiB）
		{EpisodeID: "ep_existing", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_existing", LocalRelPath: "g1/ep_existing", ExpectedSize: existingSize},
		// 新来一条 100 MiB 的待分配项（同组亲和 g1），因为 50 MiB < 100 MiB，绝不能再塞给盘 A
		{EpisodeID: "ep_new_big", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g1", FolderName: "ep_new_big", LocalRelPath: "g1/ep_new_big", ExpectedSize: bigSize},
		// 新来一条 40 MiB 的待分配项，40 MiB <= 50 MiB，允许分给盘 A
		{EpisodeID: "ep_new_small", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "g1", FolderName: "ep_new_small", LocalRelPath: "g1/ep_new_small", ExpectedSize: smallSize},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_no_oversell"
	runDisk := model.DownloadRunDisk{
		RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dirA, DataRoot: dA.DataRoot,
		PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, AssignedBytes: existingSize,
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "防超卖测试",
		Status: model.RunStatusPausedWaitDisk, TotalItems: 3, ExpectedBytes: existingSize + bigSize + smallSize, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{runDisk}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_existing", Status: model.ItemStatusPending, ExpectedBytes: existingSize, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: "", LocalRelPath: "g1/ep_new_big", Status: model.ItemStatusPending, ExpectedBytes: bigSize, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[2].ID, AssignedDiskUUID: "", LocalRelPath: "g1/ep_new_small", Status: model.ItemStatusPending, ExpectedBytes: smallSize, TaskGroup: "g1"},
	}); err != nil {
		t.Fatal(err)
	}
	allItems, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	var existingItem model.DownloadRunItemView
	var incoming []model.DownloadRunItemView
	for _, it := range allItems.Items {
		if it.AssignedDiskUUID == dA.DiskUUID {
			existingItem = it
		} else {
			incoming = append(incoming, it)
		}
	}

	// 在所有建表/写文件完成后读取实时 FreeBytes，精确控制剩余预算为 300 MiB
	sp, err := disk.GetDiskSpace(dirA)
	if err != nil {
		t.Fatal(err)
	}
	reserveBytes := sp.FreeBytes - budgetBytes

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:           dlMgr,
		runID:         runID,
		runName:       "防超卖测试",
		totalItems:    3,
		expectedBytes: existingSize + bigSize + smallSize,
		status:        model.RunStatusPausedWaitDisk,
		workers:       make(map[string]*DiskWorker),
		workerOrder:   []string{dA.DiskUUID},
		runCtx:        runCtx,
		cancelFunc:    cancel,
	}
	wA := NewDiskWorker(ar, runDisk, reserveBytes, 2, []model.DownloadRunItemView{existingItem})
	ar.workers[dA.DiskUUID] = wA
	ar.workerCount.Store(1)

	res := ar.reassignItemsFromDisk(ctx, "", incoming, "换盘重分配")
	if res.ReassignedCount != 1 || res.UnassignedCount != 1 || res.RunStatus != model.RunStatusPausedWaitDisk {
		t.Fatalf("期望仅分入 40 MiB(1条) 且 100 MiB(1条) 保留待分配并维持 PAUSED_WAIT_DISK，实际=%+v", res)
	}
	if gotAssigned := wA.assignedBytes.Load(); gotAssigned != existingSize+smallSize {
		t.Fatalf("盘 A 分配预估应为 290 MiB（绝不能超卖到 390 MiB），实际=%d", gotAssigned)
	}
}

func TestRebalanceOversubscribedRunningRunTrimsExcessToNewDiskOrUnassigned(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirOver := filepath.Join(tmpDir, "disk_over")
	dirNew := filepath.Join(tmpDir, "disk_fresh")
	for _, d := range []string{dirOver, dirNew} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const miB int64 = 1024 * 1024
	const itemSize = 100 * miB
	const budgetOver = 250 * miB
	const budgetNew = 150 * miB

	spCheck, err := disk.GetDiskSpace(dirOver)
	if err != nil {
		t.Fatal(err)
	}
	if spCheck.FreeBytes < 500*miB {
		t.Skip("临时盘空间不足 500 MiB")
	}

	dOver, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirOver, Label: "历史超配盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dNew, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirNew, Label: "新备盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	// 5 条各 100 MiB（共 500 MiB）全部压在只有 250 MiB 可用的 dOver 上（模拟历史超卖）
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_rebalance", Name: "运行中整理超配测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_1", LocalRelPath: "g1/ep_1", ExpectedSize: itemSize},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g1", FolderName: "ep_2", LocalRelPath: "g1/ep_2", ExpectedSize: itemSize},
		{EpisodeID: "ep_3", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "g1", FolderName: "ep_3", LocalRelPath: "g1/ep_3", ExpectedSize: itemSize},
		{EpisodeID: "ep_4", Bucket: "b", MinioPrefix: "p/4/", TaskGroup: "g1", FolderName: "ep_4", LocalRelPath: "g1/ep_4", ExpectedSize: itemSize},
		{EpisodeID: "ep_5", Bucket: "b", MinioPrefix: "p/5/", TaskGroup: "g1", FolderName: "ep_5", LocalRelPath: "g1/ep_5", ExpectedSize: itemSize},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_rebalance_live"
	runDisk := model.DownloadRunDisk{
		RunID: runID, DiskUUID: dOver.DiskUUID, Label: dOver.Label, MountPoint: dirOver, DataRoot: dOver.DataRoot,
		PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 5, AssignedBytes: 5 * itemSize,
	}
	runItems := make([]model.DownloadRunItemView, 0, len(manItems.Items))
	for _, mi := range manItems.Items {
		runItems = append(runItems, model.DownloadRunItemView{
			RunID: runID, ManifestItemID: mi.ID, AssignedDiskUUID: dOver.DiskUUID,
			LocalRelPath: mi.LocalRelPath, Status: model.ItemStatusPending, ExpectedBytes: itemSize, TaskGroup: "g1",
		})
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "整理超配批次",
		Status: model.RunStatusRunning, TotalItems: 5, ExpectedBytes: 5 * itemSize, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{runDisk}, runItems); err != nil {
		t.Fatal(err)
	}
	itemsPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}

	// 所有 DB 写入完成后再读取实时 FreeBytes 并写回两块盘的 ReserveBytes
	spOver, err := disk.GetDiskSpace(dirOver)
	if err != nil {
		t.Fatal(err)
	}
	reserveOver := spOver.FreeBytes - budgetOver
	reserveNew := spOver.FreeBytes - budgetNew
	if _, err := diskMgr.UpdateDisk(ctx, dOver.DiskUUID, model.UpdateDiskRequest{
		Label: dOver.Label, DataSubdir: "minio_data", ReserveBytes: reserveOver, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := diskMgr.UpdateDisk(ctx, dNew.DiskUUID, model.UpdateDiskRequest{
		Label: dNew.Label, DataSubdir: "minio_data", ReserveBytes: reserveNew, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:           dlMgr,
		runID:         runID,
		runName:       "整理超配批次",
		totalItems:    5,
		expectedBytes: 5 * itemSize,
		status:        model.RunStatusRunning,
		workers:       make(map[string]*DiskWorker),
		workerOrder:   []string{dOver.DiskUUID},
		runCtx:        runCtx,
		cancelFunc:    cancel,
	}
	// ep_1 在途下载中（100 MiB），ep_2~ep_5 在队列中（400 MiB）
	wOver := NewDiskWorker(ar, runDisk, reserveOver, 2, itemsPage.Items[1:])
	wOver.mu.Lock()
	wOver.inFlight[itemsPage.Items[0].ID] = itemsPage.Items[0]
	wOver.mu.Unlock()
	ar.workers[dOver.DiskUUID] = wOver
	ar.workerCount.Store(1)
	dlMgr.mu.Lock()
	dlMgr.activeRuns[runID] = ar
	dlMgr.mu.Unlock()
	defer func() {
		_ = dlMgr.PauseRun(context.Background(), runID)
	}()

	// 在 RUNNING 状态下（unassigned==0）加入新盘 dNew 并整理超配：
	// dOver 预算 250 MiB：保留在途 ep_1(100 MiB) + ep_2(100 MiB) = 200 MiB，修剪 ep_3~ep_5(300 MiB)；
	// dNew 预算 150 MiB：承接 1 条(100 MiB)；剩余 2 条(200 MiB) 退回待分配，批次切回 PAUSED_WAIT_DISK 方便继续备盘！
	if err := dlMgr.ResumeRunWithOptions(ctx, runID, model.ResumeRunRequest{
		DiskUUIDs:               []string{dNew.DiskUUID},
		RebalanceOversubscribed: true,
	}); err != nil {
		t.Fatalf("ResumeRunWithOptions 整理超配失败: %v", err)
	}

	ar.mu.Lock()
	gotStatus := ar.status
	gotUnassigned := ar.unassignedTotalLocked()
	gotUnassignedBytes := ar.unassignedBytesTotalLocked()
	wNew := ar.workers[dNew.DiskUUID]
	ar.mu.Unlock()

	if gotStatus != model.RunStatusPausedWaitDisk {
		t.Fatalf("超配整理后仍有 2 条装不下，期望状态 PAUSED_WAIT_DISK，实际=%s", gotStatus)
	}
	if gotUnassigned != 2 || gotUnassignedBytes != 2*itemSize {
		t.Fatalf("期望 2 条 / 200 MiB 退回待分配，实际 items=%d bytes=%d", gotUnassigned, gotUnassignedBytes)
	}
	if wOver.assignedItems.Load() != 2 || wOver.assignedBytes.Load() != 2*itemSize {
		t.Fatalf("原超配盘应保留 2 条 / 200 MiB（含在途 ep_1），实际 items=%d bytes=%d", wOver.assignedItems.Load(), wOver.assignedBytes.Load())
	}
	if wNew == nil || wNew.assignedItems.Load() != 1 || wNew.assignedBytes.Load() != itemSize {
		t.Fatalf("新盘应承接 1 条 / 100 MiB，实际 wNew=%v", wNew)
	}
}

func TestShutdownWithOptionsDrainStopsDispatchAndRespectsAbort(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	slot := filepath.Join(tmpDir, "disk_drain")
	if err := os.MkdirAll(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: slot, Label: "收尾盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_drain_shutdown", Name: "安全退出收尾测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "ep_1", LocalRelPath: "g1/ep_1", ExpectedSize: 1024},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g1", FolderName: "ep_2", LocalRelPath: "g1/ep_2", ExpectedSize: 1024},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_drain_shutdown"
	runDisk := model.DownloadRunDisk{
		RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: slot, DataRoot: dA.DataRoot,
		PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 2, AssignedBytes: 2048,
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "收尾测试批次",
		Status: model.RunStatusRunning, TotalItems: 2, ExpectedBytes: 2048, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{runDisk}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_1", Status: model.ItemStatusPending, ExpectedBytes: 1024, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/ep_2", Status: model.ItemStatusPending, ExpectedBytes: 1024, TaskGroup: "g1"},
	}); err != nil {
		t.Fatal(err)
	}
	itemsPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr:           dlMgr,
		runID:         runID,
		runName:       "收尾测试批次",
		totalItems:    2,
		expectedBytes: 2048,
		status:        model.RunStatusRunning,
		workers:       make(map[string]*DiskWorker),
		workerOrder:   []string{dA.DiskUUID},
		runCtx:        runCtx,
		cancelFunc:    cancel,
	}
	w := NewDiskWorker(ar, runDisk, 0, 2, itemsPage.Items)
	// 验证 BeginDrain 后 popNextItemIfOnline 立即拒绝派发任何新条目
	w.BeginDrain()
	if _, ok := w.popNextItemIfOnline(); ok {
		t.Fatalf("进入 Drain 模式后不应再派发任何新 Episode")
	}

	// 模拟一个正在落盘的在途任务（由 wg 代表其收尾耗时），验证 ShutdownWithOptions 在未收到 Abort 前保持活跃并等待其自然结束
	w.mu.Lock()
	w.inFlight[itemsPage.Items[0].ID] = itemsPage.Items[0]
	w.mu.Unlock()
	ar.workers[dA.DiskUUID] = w
	ar.workerOrder = []string{dA.DiskUUID}
	ar.workerCount.Store(1)
	dlMgr.mu.Lock()
	dlMgr.activeRuns[runID] = ar
	dlMgr.mu.Unlock()

	inFlightDone := make(chan struct{})
	ar.wg.Add(1)
	go func() {
		defer ar.wg.Done()
		select {
		case <-inFlightDone:
		case <-runCtx.Done():
		}
		w.mu.Lock()
		delete(w.inFlight, itemsPage.Items[0].ID)
		w.mu.Unlock()
	}()

	runsCnt, inFlightCnt, _ := dlMgr.InFlightSummary()
	if runsCnt != 1 || inFlightCnt != 1 {
		t.Fatalf("期望收尾前 InFlightSummary=(1,1)，实际=(%d,%d)", runsCnt, inFlightCnt)
	}

	shutDone := make(chan struct{})
	go func() {
		dlMgr.ShutdownWithOptions(ShutdownOptions{
			DrainInFlight: true,
			DrainTimeout:  5 * time.Second,
		})
		close(shutDone)
	}()

	// 收尾期间批次仍保留在 activeRuns 中以供 SSE 推送，同时禁止新启动/恢复批次
	time.Sleep(50 * time.Millisecond)
	select {
	case <-shutDone:
		t.Fatalf("在途任务尚未结束前 ShutdownWithOptions(DrainInFlight=true) 不应提前返回")
	default:
	}
	if err := dlMgr.ResumeRun(ctx, runID); err == nil {
		t.Fatalf("进入安全退出流程后应禁止恢复批次")
	}

	// 模拟在途任务自然落盘结束，ShutdownWithOptions 应立即完成并将批次持久化为 PAUSED
	close(inFlightDone)
	select {
	case <-shutDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("在途任务结束后 ShutdownWithOptions 未在 2s 内退出")
	}

	detail, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Run.Status != model.RunStatusPaused {
		t.Fatalf("安全退出收尾后未完结批次应持久化为 PAUSED，实际=%s", detail.Run.Status)
	}
}

func TestReassignGroupsByTaskGroupWithoutZigzagAcrossNewDisks(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dir1 := filepath.Join(tmpDir, "new_disk_1")
	dir2 := filepath.Join(tmpDir, "new_disk_2")
	for _, d := range []string{dir1, dir2} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const miB int64 = 1024 * 1024
	const itemSize = 100 * miB
	spCheck, err := disk.GetDiskSpace(dir1)
	if err != nil {
		t.Fatal(err)
	}
	if spCheck.FreeBytes < 500*miB {
		t.Skip("测试临时盘可用空间不足 500 MiB")
	}

	d1, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dir1, Label: "新盘1", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dir2, Label: "新盘2", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	// 故意将 g_alpha 与 g_beta 条目交错排列（每组 3 条各 100 MiB，共 300 MiB/组）
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_reassign_affinity", Name: "多新盘同任务聚拢测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "a1", Bucket: "b", MinioPrefix: "p/a1/", TaskGroup: "g_alpha", FolderName: "a1", LocalRelPath: "g_alpha/a1", ExpectedSize: itemSize},
		{EpisodeID: "b1", Bucket: "b", MinioPrefix: "p/b1/", TaskGroup: "g_beta", FolderName: "b1", LocalRelPath: "g_beta/b1", ExpectedSize: itemSize},
		{EpisodeID: "a2", Bucket: "b", MinioPrefix: "p/a2/", TaskGroup: "g_alpha", FolderName: "a2", LocalRelPath: "g_alpha/a2", ExpectedSize: itemSize},
		{EpisodeID: "b2", Bucket: "b", MinioPrefix: "p/b2/", TaskGroup: "g_beta", FolderName: "b2", LocalRelPath: "g_beta/b2", ExpectedSize: itemSize},
		{EpisodeID: "a3", Bucket: "b", MinioPrefix: "p/a3/", TaskGroup: "g_alpha", FolderName: "a3", LocalRelPath: "g_alpha/a3", ExpectedSize: itemSize},
		{EpisodeID: "b3", Bucket: "b", MinioPrefix: "p/b3/", TaskGroup: "g_beta", FolderName: "b3", LocalRelPath: "g_beta/b3", ExpectedSize: itemSize},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_reassign_affinity"
	rd1 := model.DownloadRunDisk{RunID: runID, DiskUUID: d1.DiskUUID, Label: d1.Label, MountPoint: dir1, DataRoot: d1.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline}
	rd2 := model.DownloadRunDisk{RunID: runID, DiskUUID: d2.DiskUUID, Label: d2.Label, MountPoint: dir2, DataRoot: d2.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline}
	runItems := make([]model.DownloadRunItemView, 0, len(manItems.Items))
	for _, mi := range manItems.Items {
		runItems = append(runItems, model.DownloadRunItemView{
			RunID: runID, ManifestItemID: mi.ID, AssignedDiskUUID: "", LocalRelPath: mi.LocalRelPath,
			Status: model.ItemStatusPending, ExpectedBytes: itemSize, TaskGroup: mi.TaskGroup,
		})
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "同任务聚拢测试",
		Status: model.RunStatusPausedWaitDisk, TotalItems: 6, ExpectedBytes: 6 * itemSize, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{rd1, rd2}, runItems); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}

	// 两块新盘均精确控制为 350 MiB 可用，各可完整容纳 1 组 300 MiB
	spNow, err := disk.GetDiskSpace(dir1)
	if err != nil {
		t.Fatal(err)
	}
	reserve350 := spNow.FreeBytes - 350*miB

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr: dlMgr, runID: runID, runName: "同任务聚拢测试", totalItems: 6, expectedBytes: 6 * itemSize,
		status: model.RunStatusPausedWaitDisk, workers: make(map[string]*DiskWorker),
		workerOrder: []string{d1.DiskUUID, d2.DiskUUID}, runCtx: runCtx, cancelFunc: cancel,
	}
	ar.workers[d1.DiskUUID] = NewDiskWorker(ar, rd1, reserve350, 2, nil)
	ar.workers[d2.DiskUUID] = NewDiskWorker(ar, rd2, reserve350, 2, nil)
	ar.workerCount.Store(2)

	res := ar.reassignItemsFromDisk(ctx, "", page.Items, "多新盘同任务重分配")
	if res.ReassignedCount != 6 || res.UnassignedCount != 0 {
		t.Fatalf("期望 6 条全部分配，实际=%+v", res)
	}

	afterPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	groupDisks := map[string]map[string]int{"g_alpha": {}, "g_beta": {}}
	for _, it := range afterPage.Items {
		groupDisks[it.TaskGroup][it.AssignedDiskUUID]++
	}
	if len(groupDisks["g_alpha"]) != 1 || len(groupDisks["g_beta"]) != 1 {
		t.Fatalf("同一 task_group 必须整组落在同一块新盘，不应锯齿打散，实际=%+v", groupDisks)
	}
	var alphaDisk, betaDisk string
	for du := range groupDisks["g_alpha"] {
		alphaDisk = du
	}
	for du := range groupDisks["g_beta"] {
		betaDisk = du
	}
	if alphaDisk == betaDisk {
		t.Fatalf("两组各 300 MiB 应分别落在两块 350 MiB 新盘，实际同盘=%s", alphaDisk)
	}
}

func TestTrimExcessPendingItemsPrefersUntouchedTaskGroupOverInProgress(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirOver := filepath.Join(tmpDir, "disk_trim_group")
	if err := os.MkdirAll(dirOver, 0o755); err != nil {
		t.Fatal(err)
	}
	const miB int64 = 1024 * 1024
	const itemSize = 100 * miB

	dOver, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirOver, Label: "超配盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	// 故意让未开跑的 g_untouched 主键 ID 小于已开跑 g_started 的剩余待下项，验证按同任务优先级而非简单尾部 ID 裁剪
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_trim_group", Name: "超卖同任务优先收回测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "u1", Bucket: "b", MinioPrefix: "p/u1/", TaskGroup: "g_untouched", FolderName: "u1", LocalRelPath: "g_untouched/u1", ExpectedSize: itemSize},
		{EpisodeID: "u2", Bucket: "b", MinioPrefix: "p/u2/", TaskGroup: "g_untouched", FolderName: "u2", LocalRelPath: "g_untouched/u2", ExpectedSize: itemSize},
		{EpisodeID: "s_done1", Bucket: "b", MinioPrefix: "p/s1/", TaskGroup: "g_started", FolderName: "s_done1", LocalRelPath: "g_started/s_done1", ExpectedSize: itemSize},
		{EpisodeID: "s_done2", Bucket: "b", MinioPrefix: "p/s2/", TaskGroup: "g_started", FolderName: "s_done2", LocalRelPath: "g_started/s_done2", ExpectedSize: itemSize},
		{EpisodeID: "s_pend1", Bucket: "b", MinioPrefix: "p/s3/", TaskGroup: "g_started", FolderName: "s_pend1", LocalRelPath: "g_started/s_pend1", ExpectedSize: itemSize},
		{EpisodeID: "s_pend2", Bucket: "b", MinioPrefix: "p/s4/", TaskGroup: "g_started", FolderName: "s_pend2", LocalRelPath: "g_started/s_pend2", ExpectedSize: itemSize},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_trim_group"
	runDisk := model.DownloadRunDisk{
		RunID: runID, DiskUUID: dOver.DiskUUID, Label: dOver.Label, MountPoint: dirOver, DataRoot: dOver.DataRoot,
		PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 6, CompletedItems: 2,
		AssignedBytes: 6 * itemSize, WrittenBytes: 2 * itemSize,
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "同任务收回批次",
		Status: model.RunStatusRunning, TotalItems: 6, CompletedItems: 2, ExpectedBytes: 6 * itemSize, DownloadedBytes: 2 * itemSize,
		CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{runDisk}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dOver.DiskUUID, LocalRelPath: "g_untouched/u1", Status: model.ItemStatusPending, ExpectedBytes: itemSize, TaskGroup: "g_untouched"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dOver.DiskUUID, LocalRelPath: "g_untouched/u2", Status: model.ItemStatusPending, ExpectedBytes: itemSize, TaskGroup: "g_untouched"},
		{RunID: runID, ManifestItemID: manItems.Items[2].ID, AssignedDiskUUID: dOver.DiskUUID, LocalRelPath: "g_started/s_done1", Status: model.ItemStatusCompleted, ExpectedBytes: itemSize, ActualBytes: itemSize, TaskGroup: "g_started"},
		{RunID: runID, ManifestItemID: manItems.Items[3].ID, AssignedDiskUUID: dOver.DiskUUID, LocalRelPath: "g_started/s_done2", Status: model.ItemStatusCompleted, ExpectedBytes: itemSize, ActualBytes: itemSize, TaskGroup: "g_started"},
		{RunID: runID, ManifestItemID: manItems.Items[4].ID, AssignedDiskUUID: dOver.DiskUUID, LocalRelPath: "g_started/s_pend1", Status: model.ItemStatusPending, ExpectedBytes: itemSize, TaskGroup: "g_started"},
		{RunID: runID, ManifestItemID: manItems.Items[5].ID, AssignedDiskUUID: dOver.DiskUUID, LocalRelPath: "g_started/s_pend2", Status: model.ItemStatusPending, ExpectedBytes: itemSize, TaskGroup: "g_started"},
	}); err != nil {
		t.Fatal(err)
	}
	pendingPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Status: model.ItemStatusPending, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr: dlMgr, runID: runID, runName: "同任务收回批次", totalItems: 6, expectedBytes: 6 * itemSize,
		status: model.RunStatusRunning, workers: make(map[string]*DiskWorker), workerOrder: []string{dOver.DiskUUID},
		runCtx: runCtx, cancelFunc: cancel,
	}
	wOver := NewDiskWorker(ar, runDisk, 0, 2, pendingPage.Items)
	wOver.AddTaskGroups("g_untouched", "g_started")

	// 总待下 400 MiB，预算仅 250 MiB（需收回 >= 150 MiB）-> 应整组收回未开跑的 g_untouched(200 MiB)，完整保留 g_started
	trimmed := wOver.TrimExcessPendingItems(ctx, 250*miB)
	if len(trimmed) != 2 {
		t.Fatalf("期望整组收回 2 条未开跑项，实际=%d", len(trimmed))
	}
	for _, it := range trimmed {
		if it.TaskGroup != "g_untouched" {
			t.Fatalf("应优先整组收回未开跑的 g_untouched，而不是已开跑的 %s", it.TaskGroup)
		}
	}
	if wOver.HasTaskGroup("g_untouched") {
		t.Fatalf("整组清空的未开跑任务组 g_untouched 应从本盘亲和集合中移除")
	}
	if !wOver.HasTaskGroup("g_started") {
		t.Fatalf("已开跑任务组 g_started 应保留在本盘亲和集合中")
	}
}

func TestResumeRunPreheatsTaskGroupAffinityFromSQLite(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirAff := filepath.Join(tmpDir, "disk_aff")
	dirBig := filepath.Join(tmpDir, "disk_bigger")
	for _, d := range []string{dirAff, dirBig} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const miB int64 = 1024 * 1024
	const itemSize = 100 * miB
	spCheck, err := disk.GetDiskSpace(dirAff)
	if err != nil {
		t.Fatal(err)
	}
	if spCheck.FreeBytes < 600*miB {
		t.Skip("测试临时盘可用空间不足 600 MiB")
	}

	dAff, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirAff, Label: "原亲和盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dBig, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirBig, Label: "更大空间盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_preheat_aff", Name: "重启预热亲和测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "h_done", Bucket: "b", MinioPrefix: "p/h1/", TaskGroup: "g_hot", FolderName: "h_done", LocalRelPath: "g_hot/h_done", ExpectedSize: itemSize},
		{EpisodeID: "h_unassigned", Bucket: "b", MinioPrefix: "p/h2/", TaskGroup: "g_hot", FolderName: "h_unassigned", LocalRelPath: "g_hot/h_unassigned", ExpectedSize: itemSize},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_preheat_aff"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "重启预热亲和批次",
		Status: model.RunStatusPaused, TotalItems: 2, CompletedItems: 1, ExpectedBytes: 2 * itemSize, DownloadedBytes: itemSize,
		CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dAff.DiskUUID, Label: dAff.Label, MountPoint: dirAff, DataRoot: dAff.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: itemSize, WrittenBytes: itemSize},
		{RunID: runID, DiskUUID: dBig.DiskUUID, Label: dBig.Label, MountPoint: dirBig, DataRoot: dBig.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 0, CompletedItems: 0, AssignedBytes: 0, WrittenBytes: 0},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dAff.DiskUUID, LocalRelPath: "g_hot/h_done", Status: model.ItemStatusCompleted, ExpectedBytes: itemSize, ActualBytes: itemSize, TaskGroup: "g_hot"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: "", LocalRelPath: "g_hot/h_unassigned", Status: model.ItemStatusPending, ExpectedBytes: itemSize, TaskGroup: "g_hot"},
	}); err != nil {
		t.Fatal(err)
	}

	// 让无亲和的 dBig 优先级更高且剩余空间更大（500 MiB > 300 MiB），验证预热亲和后 h_unassigned 仍优先归拢到 dAff
	spNow, err := disk.GetDiskSpace(dirAff)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := diskMgr.UpdateDisk(ctx, dAff.DiskUUID, model.UpdateDiskRequest{
		Label: dAff.Label, DataSubdir: "minio_data", ReserveBytes: spNow.FreeBytes - 300*miB, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := diskMgr.UpdateDisk(ctx, dBig.DiskUUID, model.UpdateDiskRequest{
		Label: dBig.Label, DataSubdir: "minio_data", ReserveBytes: spNow.FreeBytes - 500*miB, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 模拟重启恢复并触发待分配项重分配（空选盘切片表示按现有在线盘重分配）
	if err := dlMgr.ResumeRunWithOptions(ctx, runID, model.ResumeRunRequest{DiskUUIDs: []string{}}); err != nil {
		t.Fatalf("ResumeRunWithOptions 失败: %v", err)
	}
	defer func() {
		_ = dlMgr.PauseRun(context.Background(), runID)
	}()

	page, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Items {
		if it.EpisodeID == "h_unassigned" && it.AssignedDiskUUID != dAff.DiskUUID {
			t.Fatalf("重启预热亲和后，h_unassigned 应归拢到已有 g_hot 历史的盘 dAff(%s)，实际=%s", dAff.DiskUUID, it.AssignedDiskUUID)
		}
	}
}

func TestUnassignRunItemsByIDsOnlyReturnsActuallyPendingItems(t *testing.T) {
	ctx, store, diskMgr, _ := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dirA := filepath.Join(tmpDir, "disk_race_guard")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "防竞态盘", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_unassign_guard", Name: "防并发完成误重分配测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "r_done", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g1", FolderName: "r_done", LocalRelPath: "g1/r_done", ExpectedSize: 1000},
		{EpisodeID: "r_dl", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g1", FolderName: "r_dl", LocalRelPath: "g1/r_dl", ExpectedSize: 1000},
		{EpisodeID: "r_pend", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "g1", FolderName: "r_pend", LocalRelPath: "g1/r_pend", ExpectedSize: 1000},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	runID := "run_unassign_guard"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "防竞态测试",
		Status: model.RunStatusRunning, TotalItems: 3, CompletedItems: 1, ExpectedBytes: 3000, DownloadedBytes: 1000,
		CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dirA, DataRoot: dA.DataRoot, RuntimeState: model.DiskStateOnline, AssignedItems: 3, CompletedItems: 1, AssignedBytes: 3000, WrittenBytes: 1000},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/r_done", Status: model.ItemStatusCompleted, ExpectedBytes: 1000, ActualBytes: 1000, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/r_dl", Status: model.ItemStatusDownloading, ExpectedBytes: 1000, TaskGroup: "g1"},
		{RunID: runID, ManifestItemID: manItems.Items[2].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "g1/r_pend", Status: model.ItemStatusPending, ExpectedBytes: 1000, TaskGroup: "g1"},
	}); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	var allIDs []int64
	var pendID int64
	for _, it := range page.Items {
		allIDs = append(allIDs, it.ID)
		if it.EpisodeID == "r_pend" {
			pendID = it.ID
		}
	}

	gotIDs, err := store.UnassignRunItemsByIDs(ctx, runID, dA.DiskUUID, allIDs)
	if err != nil {
		t.Fatalf("UnassignRunItemsByIDs 失败: %v", err)
	}
	if len(gotIDs) != 1 || gotIDs[0] != pendID {
		t.Fatalf("期望仅返回真正处于 PENDING 的 1 条 ID(%d)，实际=%v", pendID, gotIDs)
	}
}

func TestReassignOverflowStickyFillsSingleAffinityDiskBeforeSpilling(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmpDir := t.TempDir()
	dir1 := filepath.Join(tmpDir, "aff_disk_1")
	dir2 := filepath.Join(tmpDir, "aff_disk_2")
	for _, d := range []string{dir1, dir2} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const miB int64 = 1024 * 1024
	const itemSize = 100 * miB
	spCheck, err := disk.GetDiskSpace(dir1)
	if err != nil {
		t.Fatal(err)
	}
	if spCheck.FreeBytes < 600*miB {
		t.Skip("测试临时盘空间不足 600 MiB")
	}

	d1, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dir1, Label: "亲和盘1", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dir2, Label: "亲和盘2", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	// 大组 g_big 共 400 MiB（4 条），大于任一单盘 300 MiB 预算，触发二级溢出；另有一组 g_small(200 MiB) 可整组落盘
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_sticky_overflow", Name: "多亲和盘黏性溢出测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "big1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g_big", FolderName: "big1", LocalRelPath: "g_big/big1", ExpectedSize: itemSize},
		{EpisodeID: "big2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g_big", FolderName: "big2", LocalRelPath: "g_big/big2", ExpectedSize: itemSize},
		{EpisodeID: "big3", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "g_big", FolderName: "big3", LocalRelPath: "g_big/big3", ExpectedSize: itemSize},
		{EpisodeID: "big4", Bucket: "b", MinioPrefix: "p/4/", TaskGroup: "g_big", FolderName: "big4", LocalRelPath: "g_big/big4", ExpectedSize: itemSize},
		{EpisodeID: "sm1", Bucket: "b", MinioPrefix: "p/5/", TaskGroup: "g_small", FolderName: "sm1", LocalRelPath: "g_small/sm1", ExpectedSize: itemSize},
		{EpisodeID: "sm2", Bucket: "b", MinioPrefix: "p/6/", TaskGroup: "g_small", FolderName: "sm2", LocalRelPath: "g_small/sm2", ExpectedSize: itemSize},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_sticky_overflow"
	rd1 := model.DownloadRunDisk{RunID: runID, DiskUUID: d1.DiskUUID, Label: d1.Label, MountPoint: dir1, DataRoot: d1.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline}
	rd2 := model.DownloadRunDisk{RunID: runID, DiskUUID: d2.DiskUUID, Label: d2.Label, MountPoint: dir2, DataRoot: d2.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline}
	runItems := make([]model.DownloadRunItemView, 0, len(manItems.Items))
	for _, mi := range manItems.Items {
		runItems = append(runItems, model.DownloadRunItemView{
			RunID: runID, ManifestItemID: mi.ID, AssignedDiskUUID: "", LocalRelPath: mi.LocalRelPath,
			Status: model.ItemStatusPending, ExpectedBytes: itemSize, TaskGroup: mi.TaskGroup,
		})
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "黏性溢出批次",
		Status: model.RunStatusPausedWaitDisk, TotalItems: 6, ExpectedBytes: 6 * itemSize, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{rd1, rd2}, runItems); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}

	// 单盘设为 340 MiB 可用（预留 40 MiB 抖动余量防止 Linux CI 同分区后台写盘导致瞬时跌破 300 MiB）：
	// 仍小于 g_big(400 MiB) 必走二级溢出；若无黏性填满 2+2 锯齿平分后两盘各剩 140 MiB < 200 MiB 仍会拆散 g_small；
	// 启用黏性填满 3+1 后 d2 剩 240 MiB >= 200 MiB 可完整容纳 g_small。
	spNow, err := disk.GetDiskSpace(dir1)
	if err != nil {
		t.Fatal(err)
	}
	reserve340 := spNow.FreeBytes - 340*miB

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ar := &activeRun{
		mgr: dlMgr, runID: runID, runName: "黏性溢出批次", totalItems: 6, expectedBytes: 6 * itemSize,
		status: model.RunStatusPausedWaitDisk, workers: make(map[string]*DiskWorker),
		workerOrder: []string{d1.DiskUUID, d2.DiskUUID}, runCtx: runCtx, cancelFunc: cancel,
	}
	w1 := NewDiskWorker(ar, rd1, reserve340, 2, nil)
	w2 := NewDiskWorker(ar, rd2, reserve340, 2, nil)
	// 两块盘均预先拥有 g_big 亲和且同为 300 MiB 空余：
	// 若无黏性填满，g_big 会被 2+2 锯齿平分，导致后续 g_small(200 MiB) 被迫拆散；
	// 启用黏性填满后，g_big 应 3+1 填满 d1，d2 留出 200 MiB 完整容纳 g_small！
	w1.AddTaskGroups("g_big")
	w2.AddTaskGroups("g_big")
	ar.workers[d1.DiskUUID] = w1
	ar.workers[d2.DiskUUID] = w2
	ar.workerCount.Store(2)

	res := ar.reassignItemsFromDisk(ctx, "", page.Items, "黏性溢出重分配")
	if res.ReassignedCount != 6 || res.UnassignedCount != 0 {
		t.Fatalf("期望 6 条全部分配，实际=%+v", res)
	}

	afterPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	smallDisks := make(map[string]int)
	for _, it := range afterPage.Items {
		if it.TaskGroup == "g_small" {
			smallDisks[it.AssignedDiskUUID]++
		}
	}
	if len(smallDisks) != 1 {
		t.Fatalf("黏性填满后 d2 应留出 200 MiB 整组容纳 g_small，不应被拆散，实际=%+v", smallDisks)
	}
}
