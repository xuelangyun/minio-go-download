package downloader

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"minio-downloader/internal/disk"
	"minio-downloader/internal/model"
)

func TestBuildCandidateDisksRejectsDuplicateMountPoint(t *testing.T) {
	_, _, _, dlMgr := setupDiskOpsTestEnv(t)
	mp := filepath.Join(t.TempDir(), "shared_mount")
	views := []model.RegisteredDiskView{
		{
			RegisteredDisk: model.RegisteredDisk{DiskUUID: "uuid-a", Label: "盘A", MountPoint: mp, Enabled: true},
			DataRoot:       filepath.Join(mp, "minio_data"),
			Online:         true,
			FreeBytes:      100 * 1024 * 1024 * 1024,
		},
		{
			RegisteredDisk: model.RegisteredDisk{DiskUUID: "uuid-b", Label: "盘B", MountPoint: mp, Enabled: true},
			DataRoot:       filepath.Join(mp, "minio_data"),
			Online:         true,
			FreeBytes:      100 * 1024 * 1024 * 1024,
		},
	}

	if _, err := dlMgr.buildCandidateDisksFromViews(views, []string{"uuid-a", "uuid-b"}, 0); err == nil {
		t.Fatal("同一挂载点的两条磁盘记录同时选入应返回冲突错误")
	} else if !strings.Contains(err.Error(), "重复挂载点") {
		t.Fatalf("错误信息应包含重复挂载点提示，实际: %v", err)
	}
}

func TestCreateAndStartRunPartialStartAndActiveDetailEnrich(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	dirA := filepath.Join(t.TempDir(), "disk_a")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatalf("注册盘A失败: %v", err)
	}

	// 将预留空间设为大于当前盘剩余空间，制造 100% 空间缺口以触发 AllowPartialStart 部分启动挂起态
	sp, err := disk.GetDiskSpace(dirA)
	if err != nil {
		t.Fatalf("读取目录空间失败: %v", err)
	}
	if _, err := diskMgr.UpdateDisk(ctx, dA.DiskUUID, model.UpdateDiskRequest{
		Label: dA.Label, DataSubdir: "minio_data", ReserveBytes: sp.FreeBytes + 1024*1024, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatalf("更新预留空间失败: %v", err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_partial_1", Name: "部分启动测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "tg_a", FolderName: "ep_1", LocalRelPath: "tg_a/ep_1", ExpectedSize: 1024},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "tg_b", FolderName: "ep_2", LocalRelPath: "tg_b/ep_2", ExpectedSize: 2048},
	})
	if err != nil {
		t.Fatalf("创建清单失败: %v", err)
	}

	created, err := dlMgr.CreateAndStartRun(ctx, model.CreateDownloadRunRequest{
		ManifestID:        man.ManifestID,
		RunName:           "部分启动批次",
		DiskUUIDs:         []string{dA.DiskUUID},
		DisconnectWaitSec: 30,
		AllowPartialStart: true,
	})
	if err != nil {
		t.Fatalf("部分启动创建批次失败: %v", err)
	}
	defer func() { _ = dlMgr.CancelRun(ctx, created.RunID) }()

	if created.Status != model.RunStatusPausedWaitDisk {
		t.Fatalf("部分启动返回的初始状态应为 PAUSED_WAIT_DISK，实际: %s", created.Status)
	}
	detail, err := store.GetDownloadRunDetail(ctx, created.RunID)
	if err != nil {
		t.Fatalf("查询批次详情失败: %v", err)
	}
	if detail.Run.Status != model.RunStatusPausedWaitDisk {
		t.Fatalf("落库初始状态应为 PAUSED_WAIT_DISK，实际: %s", detail.Run.Status)
	}
	if !dlMgr.EnrichActiveRunDetail(ctx, &detail) {
		t.Fatal("活跃批次 EnrichActiveRunDetail 应返回 true")
	}
	if detail.UnassignedItems != 2 || detail.UnassignedBytes != 3072 {
		t.Fatalf("未分配统计不符: items=%d bytes=%d", detail.UnassignedItems, detail.UnassignedBytes)
	}
}

func TestForceFailoverDiskReturnsExactReassignedCount(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmp := t.TempDir()
	dirA := filepath.Join(tmp, "disk_a")
	dirB := filepath.Join(tmp, "disk_b")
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
		t.Fatal(err)
	}
	dB, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirB, Label: "盘B", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_failover_1", Name: "立即切盘测试", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "tg_1", FolderName: "ep_1", LocalRelPath: "tg_1/ep_1", ExpectedSize: 1024},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "tg_1", FolderName: "ep_2", LocalRelPath: "tg_1/ep_2", ExpectedSize: 2048},
	})
	if err != nil {
		t.Fatal(err)
	}
	manItems, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}

	runID := "run_force_failover_1"
	runSummary := model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "同步切盘批次",
		Status: model.RunStatusRunning, TotalItems: 2, ExpectedBytes: 3072, CreatedAt: now, StartedAt: now,
	}
	runDisks := []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateWaitingReconnect, AssignedItems: 2, AssignedBytes: 3072},
		{RunID: runID, DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 0, AssignedBytes: 0},
	}
	runItems := []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: manItems.Items[0].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "tg_1/ep_1", Status: model.ItemStatusPending, ExpectedBytes: 1024, TaskGroup: "tg_1"},
		{RunID: runID, ManifestItemID: manItems.Items[1].ID, AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "tg_1/ep_2", Status: model.ItemStatusPending, ExpectedBytes: 2048, TaskGroup: "tg_1"},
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
		mgr:         dlMgr,
		runID:       runID,
		runName:     runSummary.RunName,
		totalItems:  2,
		expectedBytes: 3072,
		status:      model.RunStatusRunning,
		workers:     make(map[string]*DiskWorker),
		workerOrder: []string{dA.DiskUUID, dB.DiskUUID},
		runCtx:      runCtx,
		cancelFunc:  cancel,
	}
	ar.topoSeq.Store(1)
	wA := NewDiskWorker(ar, runDisks[0], 0, 2, itemsPage.Items)
	wB := NewDiskWorker(ar, runDisks[1], 0, 2, nil)
	ar.workers[dA.DiskUUID] = wA
	ar.workers[dB.DiskUUID] = wB
	ar.workerCount.Store(2)

	dlMgr.mu.Lock()
	dlMgr.activeRuns[runID] = ar
	dlMgr.mu.Unlock()
	defer func() {
		dlMgr.mu.Lock()
		delete(dlMgr.activeRuns, runID)
		dlMgr.mu.Unlock()
	}()

	res, err := dlMgr.ForceFailoverDisk(ctx, runID, dA.DiskUUID)
	if err != nil {
		t.Fatalf("同步切盘失败: %v", err)
	}
	if res.ReassignedCount != 2 || res.UnassignedCount != 0 {
		t.Fatalf("立即切盘应精确改派 2 条且待分配 0 条，实际: reassigned=%d unassigned=%d", res.ReassignedCount, res.UnassignedCount)
	}
	if wB.PendingCount() != 2 {
		t.Fatalf("备用盘B应接收 2 条待处理项，实际: %d", wB.PendingCount())
	}
}
