package downloader

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"minio-downloader/internal/model"
)

func writeEpisodePayload(t *testing.T, dataRoot, relPath, filename string, size int, seed byte) int64 {
	t.Helper()
	dir := filepath.Join(dataRoot, filepath.FromSlash(relPath))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	buf := bytes.Repeat([]byte{seed}, size)
	if err := os.WriteFile(filepath.Join(dir, filename), buf, 0o644); err != nil {
		t.Fatal(err)
	}
	return int64(size)
}

func TestConsolidationPlanExecuteAndVerifyClosedLoop(t *testing.T) {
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

	// 构造两个跨盘拆分任务：task_small 仅需搬移 10KB（应排第一），task_large 需搬移 40KB
	sz1 := writeEpisodePayload(t, dA.DataRoot, "task_small/ep_s1", "a.bin", 30*1024, 1)
	sz2 := writeEpisodePayload(t, dB.DataRoot, "task_small/ep_s2", "a.bin", 10*1024, 2)
	sz3 := writeEpisodePayload(t, dB.DataRoot, "task_large/ep_l1", "b.bin", 90*1024, 3)
	sz4 := writeEpisodePayload(t, dA.DataRoot, "task_large/ep_l2", "b.bin", 40*1024, 4)

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_cons_1", Name: "归类核对闭环", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_s1", Bucket: "b", MinioPrefix: "p/s1/", TaskGroup: "task_small", FolderName: "ep_s1", LocalRelPath: "task_small/ep_s1", ExpectedSize: sz1},
		{EpisodeID: "ep_s2", Bucket: "b", MinioPrefix: "p/s2/", TaskGroup: "task_small", FolderName: "ep_s2", LocalRelPath: "task_small/ep_s2", ExpectedSize: sz2},
		{EpisodeID: "ep_l1", Bucket: "b", MinioPrefix: "p/l1/", TaskGroup: "task_large", FolderName: "ep_l1", LocalRelPath: "task_large/ep_l1", ExpectedSize: sz3},
		{EpisodeID: "ep_l2", Bucket: "b", MinioPrefix: "p/l2/", TaskGroup: "task_large", FolderName: "ep_l2", LocalRelPath: "task_large/ep_l2", ExpectedSize: sz4},
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	byEp := make(map[string]int64, len(items.Items))
	for _, it := range items.Items {
		byEp[it.EpisodeID] = it.ID
	}

	runID := "run_cons_1"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "归类测试批次",
		Status: model.RunStatusCompleted, TotalItems: 4, CompletedItems: 4, ExpectedBytes: sz1 + sz2 + sz3 + sz4, DownloadedBytes: sz1 + sz2 + sz3 + sz4, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 2, CompletedItems: 2, AssignedBytes: sz1 + sz4, WrittenBytes: sz1 + sz4},
		{RunID: runID, DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 2, CompletedItems: 2, AssignedBytes: sz2 + sz3, WrittenBytes: sz2 + sz3},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: byEp["ep_s1"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_small/ep_s1", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: sz1, ActualBytes: sz1, TaskGroup: "task_small"},
		{RunID: runID, ManifestItemID: byEp["ep_s2"], AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "task_small/ep_s2", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: sz2, ActualBytes: sz2, TaskGroup: "task_small"},
		{RunID: runID, ManifestItemID: byEp["ep_l1"], AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "task_large/ep_l1", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: sz3, ActualBytes: sz3, TaskGroup: "task_large"},
		{RunID: runID, ManifestItemID: byEp["ep_l2"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_large/ep_l2", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: sz4, ActualBytes: sz4, TaskGroup: "task_large"},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 验证归类计划优先排列数据量少的任务
	preview, err := dlMgr.PlanConsolidation(ctx, model.ConsolidatePlanRequest{RunID: runID, ParallelPairs: 1})
	if err != nil {
		t.Fatalf("生成归类计划失败: %v", err)
	}
	if len(preview.Groups) != 2 {
		t.Fatalf("应识别 2 个跨盘拆分组，实际: %d", len(preview.Groups))
	}
	if preview.Groups[0].TaskGroup != "task_small" || preview.Groups[0].TargetDiskUUID != dA.DiskUUID {
		t.Fatalf("应优先移动小任务 task_small 至盘A，实际=%+v", preview.Groups[0])
	}
	if preview.Groups[1].TaskGroup != "task_large" || preview.Groups[1].TargetDiskUUID != dB.DiskUUID {
		t.Fatalf("次序应移动 task_large 至盘B，实际=%+v", preview.Groups[1])
	}
	if preview.SingleDiskRateAfter != 1.0 {
		t.Fatalf("归类后整组同盘率应为 100%%，实际: %f", preview.SingleDiskRateAfter)
	}

	// 2. 启动并等待归类作业完成
	job, err := dlMgr.StartConsolidationJob(ctx, model.StartConsolidateRequest{RunID: runID, ParallelPairs: 1})
	if err != nil {
		t.Fatalf("启动归类失败: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snap := dlMgr.CurrentConsolidationJob()
		if snap != nil && snap.JobID == job.JobID && snap.Status == model.ConsolidateStatusCompleted {
			break
		}
		if snap != nil && snap.Status == model.ConsolidateStatusFailed {
			t.Fatalf("归类失败: %s", snap.LastError)
		}
		time.Sleep(20 * time.Millisecond)
	}
	finalSnap := dlMgr.CurrentConsolidationJob()
	if finalSnap == nil || finalSnap.Status != model.ConsolidateStatusCompleted {
		t.Fatalf("归类未按预期完成，当前状态=%+v", finalSnap)
	}

	// 3. 验证物理目录已原子迁入且旧源盘无残留重复
	if _, err := os.Stat(filepath.Join(dA.DataRoot, "task_small", "ep_s2", "a.bin")); err != nil {
		t.Fatalf("目标盘A缺少迁入文件 ep_s2: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dB.DataRoot, "task_small", "ep_s2")); !os.IsNotExist(err) {
		t.Fatalf("源盘B旧目录 ep_s2 应已删除，实际 err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dB.DataRoot, "task_large", "ep_l2", "b.bin")); err != nil {
		t.Fatalf("目标盘B缺少迁入文件 ep_l2: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dA.DataRoot, "task_large", "ep_l2")); !os.IsNotExist(err) {
		t.Fatalf("源盘A旧目录 ep_l2 应已删除，实际 err=%v", err)
	}

	// 4. 全批次深度核对：应全部通过、无缺失、无残留重复，且精准体现每盘归类移入/移出
	report, err := dlMgr.VerifyRunData(ctx, runID, model.VerifyRunDataRequest{DeepCheckSize: true})
	if err != nil {
		t.Fatalf("数据核对失败: %v", err)
	}
	if !report.AllPassed || report.VerifiedItems != 4 || report.MissingItems != 0 || report.ResidualDuplicateItems != 0 {
		t.Fatalf("归类后全批次核对异常: %+v", report)
	}
	if report.MovedTotalItems != 2 {
		t.Fatalf("应记录 2 条归类移动轨迹，实际: %d", report.MovedTotalItems)
	}

	// 5. 指定单盘核对 + 人为模拟源盘残留重复目录检测
	if err := os.MkdirAll(filepath.Join(dB.DataRoot, "task_small", "ep_s2"), 0o755); err != nil {
		t.Fatal(err)
	}
	dupReport, err := dlMgr.VerifyRunData(ctx, runID, model.VerifyRunDataRequest{DiskUUID: dB.DiskUUID})
	if err != nil {
		t.Fatal(err)
	}
	if dupReport.ResidualDuplicateItems != 1 || dupReport.AllPassed {
		t.Fatalf("应精准检出盘B残留重复目录 1 条，实际=%+v", dupReport)
	}
}
