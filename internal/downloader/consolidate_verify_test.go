package downloader

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"minio-downloader/internal/disk"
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

func TestConsolidationWriteErrorCancelsReaderWithoutDeadlock(t *testing.T) {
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
		MountPoint: dirA, Label: "目标盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dB, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirB, Label: "源盘B", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 盘A 放置 1 条大样本使其成为目标盘，盘B 放置 6 条（超过 payloadCh 容量 2）用于验证写端报错不死锁
	manifestItems := make([]model.ManifestItem, 0, 7)
	szA := writeEpisodePayload(t, dA.DataRoot, "task_dl/ep_0", "a.bin", 200*1024, 1)
	manifestItems = append(manifestItems, model.ManifestItem{
		EpisodeID: "ep_0", Bucket: "b", MinioPrefix: "p/0/", TaskGroup: "task_dl", FolderName: "ep_0", LocalRelPath: "task_dl/ep_0", ExpectedSize: szA,
	})
	bSizes := make([]int64, 6)
	for i := 1; i <= 6; i++ {
		rel := fmt.Sprintf("task_dl/ep_%d", i)
		bSizes[i-1] = writeEpisodePayload(t, dB.DataRoot, rel, "b.bin", 16*1024, byte(i+1))
		manifestItems = append(manifestItems, model.ManifestItem{
			EpisodeID: fmt.Sprintf("ep_%d", i), Bucket: "b", MinioPrefix: fmt.Sprintf("p/%d/", i),
			TaskGroup: "task_dl", FolderName: fmt.Sprintf("ep_%d", i), LocalRelPath: rel, ExpectedSize: bSizes[i-1],
		})
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_dl_1", Name: "死锁防护", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, manifestItems)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	byEp := make(map[string]int64, len(listed.Items))
	for _, it := range listed.Items {
		byEp[it.EpisodeID] = it.ID
	}

	runItems := []model.DownloadRunItemView{
		{RunID: "run_dl_1", ManifestItemID: byEp["ep_0"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_dl/ep_0", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szA, ActualBytes: szA, TaskGroup: "task_dl"},
	}
	totalBytes := szA
	for i := 1; i <= 6; i++ {
		ep := fmt.Sprintf("ep_%d", i)
		sz := bSizes[i-1]
		totalBytes += sz
		runItems = append(runItems, model.DownloadRunItemView{
			RunID: "run_dl_1", ManifestItemID: byEp[ep], AssignedDiskUUID: dB.DiskUUID,
			LocalRelPath: "task_dl/" + ep, Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: sz, ActualBytes: sz, TaskGroup: "task_dl",
		})
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: "run_dl_1", ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "死锁测试批次",
		Status: model.RunStatusCompleted, TotalItems: 7, CompletedItems: 7, ExpectedBytes: totalBytes, DownloadedBytes: totalBytes, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: "run_dl_1", DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: szA, WrittenBytes: szA},
		{RunID: "run_dl_1", DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 6, CompletedItems: 6, AssignedBytes: totalBytes - szA, WrittenBytes: totalBytes - szA},
	}, runItems); err != nil {
		t.Fatal(err)
	}

	// 在目标盘预置与第 2 条同名的普通文件，触发写端原子提交报错
	conflictFile := filepath.Join(dA.DataRoot, "task_dl", "ep_2")
	if err := os.WriteFile(conflictFile, []byte("conflict"), 0o644); err != nil {
		t.Fatal(err)
	}

	job, err := dlMgr.StartConsolidationJob(ctx, model.StartConsolidateRequest{RunID: "run_dl_1", ParallelPairs: 1})
	if err != nil {
		t.Fatalf("启动归类失败: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	var finalSnap *model.ConsolidationJobTelemetry
	for time.Now().Before(deadline) {
		snap := dlMgr.CurrentConsolidationJob()
		if snap != nil && snap.JobID == job.JobID && snap.Status == model.ConsolidateStatusFailed {
			finalSnap = snap
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalSnap == nil {
		t.Fatalf("写端报错后归类作业未在 3 秒内转 FAILED，疑似读写死锁，当前快照=%+v", dlMgr.CurrentConsolidationJob())
	}
	if !strings.Contains(finalSnap.LastError, "同名文件") {
		t.Fatalf("错误信息应包含同名文件拦截提示，实际=%s", finalSnap.LastError)
	}
	if finalSnap.MemUsedBytes != 0 {
		t.Fatalf("报错中止后内存缓冲计数必须归零，实际=%d", finalSnap.MemUsedBytes)
	}
	if _, err := os.Stat(filepath.Join(dA.DataRoot, "task_dl", "ep_1", "b.bin")); err != nil {
		t.Fatalf("第 1 条已完成提交项应保留在目标盘A: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dB.DataRoot, "task_dl", "ep_2", "b.bin")); err != nil {
		t.Fatalf("第 2 条及后续未完成项应保留在源盘B: %v", err)
	}
}

func TestConsolidationSpaceAccountingPendingMigrationAndDiskMutex(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmp := t.TempDir()
	dirA := filepath.Join(tmp, "disk_a")
	dirB := filepath.Join(tmp, "disk_b")
	dirC := filepath.Join(tmp, "disk_c")
	for _, dir := range []string{dirA, dirB, dirC} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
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
	dC, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirC, Label: "盘C", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	const miB int64 = 1024 * 1024
	// 1. 构造共享目录批次（验证 SharedOutBytes 与 ProjectedFree 不虚增且源盘共享目录保留）
	szSh1 := writeEpisodePayload(t, dA.DataRoot, "task_shared/ep_sh1", "a.bin", 30*1024, 1)
	szSh2 := writeEpisodePayload(t, dB.DataRoot, "task_shared/ep_sh2", "b.bin", 10*1024, 2)
	// 2. 构造 PAUSED 批次同组 PENDING 协同改派（验证目标盘既有 PENDING 预留不被侵占）
	szP1 := writeEpisodePayload(t, dA.DataRoot, "task_pend/ep_p1", "a.bin", 20*1024, 3)
	szP2 := writeEpisodePayload(t, dB.DataRoot, "task_pend/ep_p2", "b.bin", 10*1024, 4)

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_sp_1", Name: "空间与并发", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_sh1", Bucket: "b", MinioPrefix: "p/sh1/", TaskGroup: "task_shared", FolderName: "ep_sh1", LocalRelPath: "task_shared/ep_sh1", ExpectedSize: szSh1},
		{EpisodeID: "ep_sh2", Bucket: "b", MinioPrefix: "p/sh2/", TaskGroup: "task_shared", FolderName: "ep_sh2", LocalRelPath: "task_shared/ep_sh2", ExpectedSize: szSh2},
		{EpisodeID: "ep_p1", Bucket: "b", MinioPrefix: "p/p1/", TaskGroup: "task_pend", FolderName: "ep_p1", LocalRelPath: "task_pend/ep_p1", ExpectedSize: szP1},
		{EpisodeID: "ep_p2", Bucket: "b", MinioPrefix: "p/p2/", TaskGroup: "task_pend", FolderName: "ep_p2", LocalRelPath: "task_pend/ep_p2", ExpectedSize: szP2},
		{EpisodeID: "ep_a_other", Bucket: "b", MinioPrefix: "p/ao/", TaskGroup: "task_other", FolderName: "ep_ao", LocalRelPath: "task_other/ep_ao", ExpectedSize: 80 * miB},
		{EpisodeID: "ep_b_pend1", Bucket: "b", MinioPrefix: "p/bp1/", TaskGroup: "task_pend", FolderName: "ep_bp1", LocalRelPath: "task_pend/ep_bp1", ExpectedSize: 15 * miB},
		{EpisodeID: "ep_b_pend2", Bucket: "b", MinioPrefix: "p/bp2/", TaskGroup: "task_pend", FolderName: "ep_bp2", LocalRelPath: "task_pend/ep_bp2", ExpectedSize: 50 * miB},
	})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	byEp := make(map[string]int64, len(listed.Items))
	for _, it := range listed.Items {
		byEp[it.EpisodeID] = it.ID
	}

	// 其他未取消批次引用盘B上的 task_shared/ep_sh2
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: "run_other_ref", ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "共享引用批次",
		Status: model.RunStatusCompleted, TotalItems: 1, CompletedItems: 1, ExpectedBytes: szSh2, DownloadedBytes: szSh2, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: "run_other_ref", DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: szSh2, WrittenBytes: szSh2},
	}, []model.DownloadRunItemView{
		{RunID: "run_other_ref", ManifestItemID: byEp["ep_sh2"], AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "task_shared/ep_sh2", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szSh2, ActualBytes: szSh2, TaskGroup: "task_shared"},
	}); err != nil {
		t.Fatal(err)
	}

	runID := "run_sp_main"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "主测试批次",
		Status: model.RunStatusPaused, TotalItems: 7, CompletedItems: 4, ExpectedBytes: szSh1 + szSh2 + szP1 + szP2 + 145*miB, DownloadedBytes: szSh1 + szSh2 + szP1 + szP2, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 3, CompletedItems: 2, AssignedBytes: szSh1 + szP1 + 80*miB, WrittenBytes: szSh1 + szP1},
		{RunID: runID, DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 4, CompletedItems: 2, AssignedBytes: szSh2 + szP2 + 65*miB, WrittenBytes: szSh2 + szP2},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: byEp["ep_sh1"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_shared/ep_sh1", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szSh1, ActualBytes: szSh1, TaskGroup: "task_shared"},
		{RunID: runID, ManifestItemID: byEp["ep_sh2"], AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "task_shared/ep_sh2", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szSh2, ActualBytes: szSh2, TaskGroup: "task_shared"},
		{RunID: runID, ManifestItemID: byEp["ep_p1"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_pend/ep_p1", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szP1, ActualBytes: szP1, TaskGroup: "task_pend"},
		{RunID: runID, ManifestItemID: byEp["ep_p2"], AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "task_pend/ep_p2", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szP2, ActualBytes: szP2, TaskGroup: "task_pend"},
		{RunID: runID, ManifestItemID: byEp["ep_a_other"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_other/ep_ao", Status: model.ItemStatusPending, ExpectedBytes: 80 * miB, TaskGroup: "task_other"},
		{RunID: runID, ManifestItemID: byEp["ep_b_pend1"], AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "task_pend/ep_bp1", Status: model.ItemStatusPending, ExpectedBytes: 15 * miB, TaskGroup: "task_pend"},
		{RunID: runID, ManifestItemID: byEp["ep_b_pend2"], AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "task_pend/ep_bp2", Status: model.ItemStatusPending, ExpectedBytes: 50 * miB, TaskGroup: "task_pend"},
	}); err != nil {
		t.Fatal(err)
	}

	// 将盘A 物理可用预算控制在 120 MiB（扣除既有 PENDING 80 MiB 后仅余 40 MiB）
	spA, err := disk.GetDiskSpace(dirA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := diskMgr.UpdateDisk(ctx, dA.DiskUUID, model.UpdateDiskRequest{
		Label: dA.Label, DataSubdir: "minio_data", ReserveBytes: spA.FreeBytes - 120*miB, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	preview, err := dlMgr.PlanConsolidation(ctx, model.ConsolidatePlanRequest{RunID: runID, ParallelPairs: 1})
	if err != nil {
		t.Fatalf("规划失败: %v", err)
	}
	var sumA, sumB *model.ConsolidateDiskPlanSummary
	for i := range preview.Disks {
		if preview.Disks[i].DiskUUID == dA.DiskUUID {
			sumA = &preview.Disks[i]
		} else if preview.Disks[i].DiskUUID == dB.DiskUUID {
			sumB = &preview.Disks[i]
		}
	}
	if sumB == nil || sumB.SharedOutBytes != szSh2 {
		t.Fatalf("盘B应准确识别共享不删源字节 %d，实际=%+v", szSh2, sumB)
	}
	if sumB.ProjectedFree != sumB.FreeBytes+szP2 {
		t.Fatalf("盘B ProjectedFree 应仅加非共享释放 %d（不加共享 %d），Free=%d Projected=%d", szP2, szSh2, sumB.FreeBytes, sumB.ProjectedFree)
	}
	if sumA == nil || sumA.PendingBytes != 80*miB || sumA.UsableBytes > 41*miB {
		t.Fatalf("盘A应扣减既有待下 80MiB，实际=%+v", sumA)
	}

	var pendPlan *model.ConsolidateGroupPlan
	for i := range preview.Groups {
		if preview.Groups[i].TaskGroup == "task_pend" {
			pendPlan = &preview.Groups[i]
		}
	}
	if pendPlan == nil || pendPlan.TargetDiskUUID != dA.DiskUUID {
		t.Fatalf("task_pend 应规划聚拢至盘A，实际=%+v", pendPlan)
	}
	// 规划阶段仅按聚合总量保守预留（65MiB > 40MiB 不虚占预算）；执行期按条目精细改派 15MiB 到盘A、50MiB 留盘B
	if pendPlan.ReassignPendingItems != 0 {
		t.Fatalf("目标盘仅余 40MiB 且同组待下合计 65MiB 时，规划阶段不应整组预留，实际=%+v", pendPlan)
	}

	job, err := dlMgr.StartConsolidationJob(ctx, model.StartConsolidateRequest{RunID: runID, ParallelPairs: 1})
	if err != nil {
		t.Fatal(err)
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

	// 验证共享目录保留未删
	if _, err := os.Stat(filepath.Join(dB.DataRoot, "task_shared", "ep_sh2", "b.bin")); err != nil {
		t.Fatalf("被其他批次共享引用的源盘目录不应被删除: %v", err)
	}
	// 验证 PENDING 协同改派：15MiB 到盘A，50MiB 留在盘B
	itemsAfter, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{
		RunID:    runID,
		Page:     1,
		PageSize: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	diskOfEp := make(map[string]string, len(itemsAfter.Items))
	for _, it := range itemsAfter.Items {
		diskOfEp[it.EpisodeID] = it.AssignedDiskUUID
	}
	if diskOfEp["ep_b_pend1"] != dA.DiskUUID {
		t.Fatalf("15MiB 同组 PENDING 应已协同改派至盘A，实际=%s", diskOfEp["ep_b_pend1"])
	}
	if diskOfEp["ep_b_pend2"] != dB.DiskUUID {
		t.Fatalf("50MiB 同组 PENDING 超出目标盘剩余预算，应保留在盘B，实际=%s", diskOfEp["ep_b_pend2"])
	}

	// 3. 验证三盘超大拆分组第 2 阶段可合并进次大有余量盘 B（而非仅盯最大盘 A）
	// 规划阶段读取 DB 中的 actual_bytes，使用 MiB 量级预留 150 MiB 防抖余量杜绝 Linux CI 同分区 statfs 波动误报
	writeEpisodePayload(t, dA.DataRoot, "task_huge/ep_h1", "h.bin", 4*1024, 10)
	writeEpisodePayload(t, dB.DataRoot, "task_huge/ep_h2", "h.bin", 4*1024, 11)
	writeEpisodePayload(t, dC.DataRoot, "task_huge/ep_h3", "h.bin", 4*1024, 12)
	szH1, szH2, szH3 := 500*miB, 400*miB, 200*miB
	manH, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_huge_1", Name: "三盘合并", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_h1", Bucket: "b", MinioPrefix: "p/h1/", TaskGroup: "task_huge", FolderName: "ep_h1", LocalRelPath: "task_huge/ep_h1", ExpectedSize: szH1},
		{EpisodeID: "ep_h2", Bucket: "b", MinioPrefix: "p/h2/", TaskGroup: "task_huge", FolderName: "ep_h2", LocalRelPath: "task_huge/ep_h2", ExpectedSize: szH2},
		{EpisodeID: "ep_h3", Bucket: "b", MinioPrefix: "p/h3/", TaskGroup: "task_huge", FolderName: "ep_h3", LocalRelPath: "task_huge/ep_h3", ExpectedSize: szH3},
	})
	if err != nil {
		t.Fatal(err)
	}
	listedH, _ := store.ListManifestItems(ctx, manH.ManifestID, "", "", 1, 10)
	byEpH := make(map[string]int64, len(listedH.Items))
	for _, it := range listedH.Items {
		byEpH[it.EpisodeID] = it.ID
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: "run_huge_1", ManifestID: manH.ManifestID, ManifestName: manH.Name, RunName: "超大组测试",
		Status: model.RunStatusCompleted, TotalItems: 3, CompletedItems: 3, ExpectedBytes: szH1 + szH2 + szH3, DownloadedBytes: szH1 + szH2 + szH3, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: "run_huge_1", DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: szH1, WrittenBytes: szH1},
		{RunID: "run_huge_1", DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: szH2, WrittenBytes: szH2},
		{RunID: "run_huge_1", DiskUUID: dC.DiskUUID, Label: dC.Label, MountPoint: dC.MountPoint, DataRoot: dC.DataRoot, PriorityOrder: 2, RuntimeState: model.DiskStateOnline, AssignedItems: 1, CompletedItems: 1, AssignedBytes: szH3, WrittenBytes: szH3},
	}, []model.DownloadRunItemView{
		{RunID: "run_huge_1", ManifestItemID: byEpH["ep_h1"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_huge/ep_h1", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szH1, ActualBytes: szH1, TaskGroup: "task_huge"},
		{RunID: "run_huge_1", ManifestItemID: byEpH["ep_h2"], AssignedDiskUUID: dB.DiskUUID, LocalRelPath: "task_huge/ep_h2", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szH2, ActualBytes: szH2, TaskGroup: "task_huge"},
		{RunID: "run_huge_1", ManifestItemID: byEpH["ep_h3"], AssignedDiskUUID: dC.DiskUUID, LocalRelPath: "task_huge/ep_h3", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szH3, ActualBytes: szH3, TaskGroup: "task_huge"},
	}); err != nil {
		t.Fatal(err)
	}
	spNow, _ := disk.GetDiskSpace(dirA)
	if spNow.FreeBytes < 500*miB {
		t.Skip("测试临时盘可用空间不足 500 MiB")
	}
	_, _ = diskMgr.UpdateDisk(ctx, dA.DiskUUID, model.UpdateDiskRequest{Label: dA.Label, DataSubdir: "minio_data", ReserveBytes: spNow.FreeBytes, MaxConcurrency: 2, Enabled: true})
	_, _ = diskMgr.UpdateDisk(ctx, dB.DiskUUID, model.UpdateDiskRequest{Label: dB.Label, DataSubdir: "minio_data", ReserveBytes: spNow.FreeBytes - 350*miB, MaxConcurrency: 2, Enabled: true})
	_, _ = diskMgr.UpdateDisk(ctx, dC.DiskUUID, model.UpdateDiskRequest{Label: dC.Label, DataSubdir: "minio_data", ReserveBytes: spNow.FreeBytes, MaxConcurrency: 2, Enabled: true})

	hugePreview, err := dlMgr.PlanConsolidation(ctx, model.ConsolidatePlanRequest{RunID: "run_huge_1", ParallelPairs: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(hugePreview.Groups) != 1 || hugePreview.Groups[0].TargetDiskUUID != dB.DiskUUID || hugePreview.Groups[0].MoveItems != 1 || hugePreview.Groups[0].FullyMerged {
		t.Fatalf("二阶段应将盘C碎片并入次大有余量盘B（从3盘缩到2盘），实际=%+v", hugePreview.Groups)
	}

	// 4. 验证归类作业处于 PAUSED 时的磁盘级互斥锁与恢复前身份重检
	pausedJob := &consolidateJob{
		mgr:          dlMgr,
		jobID:        "cjob_paused_guard",
		runID:        "run_huge_1",
		runName:      "挂起保护测试",
		status:       model.ConsolidateStatusPaused,
		disks: map[string]*consolidateDiskRuntime{
			dA.DiskUUID: {info: consolidateDiskInfo{diskUUID: dA.DiskUUID, label: dA.Label, mountPoint: dA.MountPoint, dataRoot: dA.DataRoot}, speedMeter: newSpeedMeter(defaultSpeedWindow, time.Now(), 0)},
			dB.DiskUUID: {info: consolidateDiskInfo{diskUUID: dB.DiskUUID, label: dB.Label, mountPoint: dB.MountPoint, dataRoot: dB.DataRoot}, speedMeter: newSpeedMeter(defaultSpeedWindow, time.Now(), 0)},
		},
		diskOrder:    []string{dA.DiskUUID, dB.DiskUUID},
		items:        []*consolidatePlannedItem{{srcDiskUUID: dA.DiskUUID, dstDiskUUID: dB.DiskUUID, done: false}},
		changedDisks: make(map[string]struct{}),
		speedMeter:   newSpeedMeter(defaultSpeedWindow, time.Now(), 0),
	}
	pausedJob.memCond = sync.NewCond(&pausedJob.memMu)
	dlMgr.consolidator.mu.Lock()
	dlMgr.consolidator.current = pausedJob
	dlMgr.consolidator.mu.Unlock()

	if _, err := dlMgr.CreateAndStartRun(ctx, model.CreateDownloadRunRequest{
		ManifestID: manH.ManifestID, RunName: "冲突下载批次", DiskUUIDs: []string{dA.DiskUUID},
	}); err == nil || !strings.Contains(err.Error(), "归类作业") {
		t.Fatalf("暂停中归类作业占用的磁盘应拒绝新建下载批次，实际 err=%v", err)
	}

	// 移除盘B身份文件后恢复归类必须被拦截并保持 PAUSED
	_ = os.Remove(filepath.Join(dirB, disk.IdentityFileName))
	if err := dlMgr.ResumeConsolidation(context.Background(), pausedJob.jobID); err == nil || !strings.Contains(err.Error(), "离线或身份不匹配") {
		t.Fatalf("身份文件缺失时恢复归类应被拦截报错，实际 err=%v", err)
	}
	if snap := dlMgr.CurrentConsolidationJob(); snap == nil || snap.Status != model.ConsolidateStatusPaused {
		t.Fatalf("恢复被拦截后作业应保持 PAUSED，实际=%+v", snap)
	}
}

func TestConsolidationSmallFilesNo4MiBPoolAmplificationAndInboundBudgetGuard(t *testing.T) {
	tmp := t.TempDir()
	srcRoot := filepath.Join(tmp, "src_root")
	epDir := filepath.Join(srcRoot, "task_tiny", "ep_many_small")
	if err := os.MkdirAll(epDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const fileCount = 20
	const fileSize = 1024
	for i := 0; i < fileCount; i++ {
		if err := os.WriteFile(filepath.Join(epDir, fmt.Sprintf("meta_%02d.json", i)), bytes.Repeat([]byte("a"), fileSize), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	job := &consolidateJob{
		memBudget: 64 * 1024 * 1024,
		disks: map[string]*consolidateDiskRuntime{
			"src_u": {info: consolidateDiskInfo{diskUUID: "src_u", dataRoot: srcRoot}},
		},
		items: []*consolidatePlannedItem{
			{dstDiskUUID: "dst_u", actualBytes: 100 * 1024 * 1024, done: true},
			{dstDiskUUID: "dst_u", actualBytes: 250 * 1024 * 1024, done: false},
			{dstDiskUUID: "other_u", actualBytes: 90 * 1024 * 1024, done: false},
		},
	}
	job.memCond = sync.NewCond(&job.memMu)

	// 1. 验证小文件不占用 4 MiB 池化块，真实 memUsed 与文件总字节一致且释放后清零
	payload, err := job.readEpisodeToMemory(context.Background(), &consolidatePlannedItem{srcDiskUUID: "src_u"}, epDir)
	if err != nil {
		t.Fatalf("readEpisodeToMemory 失败: %v", err)
	}
	expectedTotal := int64(fileCount * fileSize)
	if got := job.memUsed.Load(); got != expectedTotal {
		t.Fatalf("20 个 1 KiB 小文件不应占用 4 MiB 池块，期望 memUsed=%d，实际=%d", expectedTotal, got)
	}
	for _, f := range payload.files {
		for _, ch := range f.chunks {
			if ch.raw != nil {
				t.Fatalf("小于 4 MiB 的小文件不应借用 4 MiB 复用池块")
			}
		}
	}
	job.releasePayloadMemory(&payload)
	if got := job.memUsed.Load(); got != 0 {
		t.Fatalf("释放小文件载荷后 memUsed 应归零，实际=%d", got)
	}

	// 2. 验证 remainingPlannedInboundBytes 仅统计目标为 dst_u 且未完成的后续计划字节
	if remain := job.remainingPlannedInboundBytes("dst_u"); remain != 250*1024*1024 {
		t.Fatalf("期望 dst_u 剩余计划移入字节为 250 MiB，实际=%d", remain)
	}
}

func TestVerifyRunDataCancelGuardConsolidationLockEmptyDirAndUnassignedCount(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmp := t.TempDir()
	dirA := filepath.Join(tmp, "disk_verify_a")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "核对盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 路径安全边界：拦截 .consolidate_staging 与反斜杠越界
	if _, pErr := resolveSafeEpisodeDir(dA.DataRoot, ".consolidate_staging/run1/item_1"); pErr == nil {
		t.Fatalf("resolveSafeEpisodeDir 必须拦截 .consolidate_staging 内部路径")
	}
	if _, pErr := resolveSafeEpisodeDir(dA.DataRoot, `..\outside`); pErr == nil {
		t.Fatalf("resolveSafeEpisodeDir 必须拦截反斜杠路径越界")
	}

	// 构造 1 条正常已完成、1 条实盘为空目录的已完成、1 条待分配 PENDING
	sz1 := writeEpisodePayload(t, dA.DataRoot, "task_v/ep_ok", "a.bin", 4096, 1)
	emptyDir := filepath.Join(dA.DataRoot, "task_v", "ep_empty_dir")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_verify_guard", Name: "核对保护清单", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_ok", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "task_v", FolderName: "ep_ok", LocalRelPath: "task_v/ep_ok", ExpectedSize: sz1},
		{EpisodeID: "ep_empty_dir", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "task_v", FolderName: "ep_empty_dir", LocalRelPath: "task_v/ep_empty_dir", ExpectedSize: 8192},
		{EpisodeID: "ep_unassigned", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "task_v", FolderName: "ep_unassigned", LocalRelPath: "task_v/ep_unassigned", ExpectedSize: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	byEp := make(map[string]int64, len(listed.Items))
	for _, it := range listed.Items {
		byEp[it.EpisodeID] = it.ID
	}

	runID := "run_verify_guard"
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "核对保护批次",
		Status: model.RunStatusPausedWaitDisk, TotalItems: 3, CompletedItems: 2, ExpectedBytes: sz1 + 8192 + 4096, DownloadedBytes: sz1, CreatedAt: now, StartedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 2, CompletedItems: 2, AssignedBytes: sz1 + 8192, WrittenBytes: sz1},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: byEp["ep_ok"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_v/ep_ok", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: sz1, ActualBytes: sz1, TaskGroup: "task_v"},
		{RunID: runID, ManifestItemID: byEp["ep_empty_dir"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "task_v/ep_empty_dir", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: 8192, ActualBytes: 0, TaskGroup: "task_v"},
		{RunID: runID, ManifestItemID: byEp["ep_unassigned"], AssignedDiskUUID: "", LocalRelPath: "task_v/ep_unassigned", Status: model.ItemStatusPending, ExpectedBytes: 4096, TaskGroup: "task_v"},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 已取消的 ctx 必须直接返回错误，绝不返回残缺报告或 AllPassed=true
	canceledCtx, cancelFn := context.WithCancel(ctx)
	cancelFn()
	if _, err := dlMgr.VerifyRunData(canceledCtx, runID, model.VerifyRunDataRequest{DiskUUID: dA.DiskUUID}); err == nil {
		t.Fatalf("已取消上下文执行 VerifyRunData 应返回错误")
	}

	// 3. 归类处于 RUNNING 时拦截核对；PAUSED 时允许核对
	runningJob := &consolidateJob{runID: runID, status: model.ConsolidateStatusRunning}
	dlMgr.consolidator.mu.Lock()
	dlMgr.consolidator.current = runningJob
	dlMgr.consolidator.mu.Unlock()
	if _, err := dlMgr.VerifyRunData(ctx, runID, model.VerifyRunDataRequest{DiskUUID: dA.DiskUUID}); err == nil || !strings.Contains(err.Error(), "归类") {
		t.Fatalf("归类作业运行中应拦截数据核对，实际 err=%v", err)
	}
	runningJob.mu.Lock()
	runningJob.status = model.ConsolidateStatusPaused
	runningJob.mu.Unlock()

	// 4. 单盘深核：应正确回填 UnassignedItems=1，并检出实盘 0 字节空目录为 SizeMismatch
	report, err := dlMgr.VerifyRunData(ctx, runID, model.VerifyRunDataRequest{DiskUUID: dA.DiskUUID, DeepCheckSize: true})
	if err != nil {
		t.Fatalf("归类暂停状态下执行单盘深核失败: %v", err)
	}
	if report.UnassignedItems != 1 {
		t.Fatalf("单盘核对报告的批次总况 UnassignedItems 应为 1，实际=%d", report.UnassignedItems)
	}
	if report.SizeMismatchItems != 1 || report.AllPassed {
		t.Fatalf("深核应检出 0 字节空目录为 SizeMismatch 且 AllPassed=false，实际=%+v", report)
	}
}

func TestConsolidation3GiBBudgetAndQuotaReservation(t *testing.T) {
	if consolidateMaxMemBudget != 3*1024*1024*1024 {
		t.Fatalf("期望归类内存上限为 3 GiB，实际=%d", consolidateMaxMemBudget)
	}
	defBudget := defaultConsolidateMemBudget()
	if defBudget < consolidateMinMemBudget || defBudget > consolidateMaxMemBudget {
		t.Fatalf("默认归类内存预算 %d 超出 [%d, %d] 范围", defBudget, consolidateMinMemBudget, consolidateMaxMemBudget)
	}

	tmp := t.TempDir()
	srcRoot := filepath.Join(tmp, "src_budget")
	const miB = 1024 * 1024
	// 5 MiB（大于 6 MiB 预算的一半但小于等于 6 MiB）应走内存缓冲；7 MiB 应降级流式
	writeEpisodePayload(t, srcRoot, "task_m/ep_5m", "a.bin", 5*miB, 1)
	writeEpisodePayload(t, srcRoot, "task_m/ep_7m", "b.bin", 7*miB, 2)

	job := &consolidateJob{
		memBudget: 6 * miB,
		disks: map[string]*consolidateDiskRuntime{
			"src_u": {info: consolidateDiskInfo{diskUUID: "src_u", dataRoot: srcRoot}},
		},
	}
	job.memCond = sync.NewCond(&job.memMu)

	p5, err := job.readEpisodeToMemory(context.Background(), &consolidatePlannedItem{srcDiskUUID: "src_u"}, filepath.Join(srcRoot, "task_m", "ep_5m"))
	if err != nil {
		t.Fatalf("读取 5 MiB Episode 失败: %v", err)
	}
	if p5.streamMode {
		t.Fatalf("5 MiB Episode 未超出 6 MiB 预算上限，应走内存缓冲而非降级流式")
	}

	// 验证并发第 2 个 5 MiB 预留会被严格阻塞，直到 p5 释放
	secondAcquired := make(chan struct{})
	go func() {
		if err := job.reserveMemQuota(context.Background(), 5*miB); err == nil {
			close(secondAcquired)
		}
	}()
	select {
	case <-secondAcquired:
		t.Fatalf("在 p5(5 MiB) 未释放前，第 2 个 5 MiB 配额不应绕过 6 MiB 预算上限")
	case <-time.After(60 * time.Millisecond):
	}

	job.releasePayloadMemory(&p5)
	select {
	case <-secondAcquired:
	case <-time.After(1 * time.Second):
		t.Fatalf("p5 释放后第 2 个预留请求应在 1s 内唤醒")
	}
	job.releasePayloadMemory(&bufferedEpisodePayload{reservedBytes: 5 * miB})

	p7, err := job.readEpisodeToMemory(context.Background(), &consolidatePlannedItem{srcDiskUUID: "src_u"}, filepath.Join(srcRoot, "task_m", "ep_7m"))
	if err != nil {
		t.Fatalf("读取 7 MiB Episode 失败: %v", err)
	}
	if !p7.streamMode {
		t.Fatalf("7 MiB Episode 超出 6 MiB 预算上限，应自动降级流式模式")
	}
}

func TestRequeueVerifiedMissingItemsRoutingStatsAndCSVSync(t *testing.T) {
	ctx, store, diskMgr, dlMgr := setupDiskOpsTestEnv(t)
	tmp := t.TempDir()
	dirA := filepath.Join(tmp, "disk_req_a")
	dirB := filepath.Join(tmp, "disk_req_b")
	for _, dir := range []string{dirA, dirB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dA, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirA, Label: "核对盘A", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dB, err := diskMgr.RegisterDisk(ctx, model.RegisterDiskRequest{
		MountPoint: dirB, Label: "核对盘B", DataSubdir: "minio_data", ReserveBytes: 0, MaxConcurrency: 2, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 盘A：ep_ok 实盘存在；ep_miss_1/ep_miss_2/ep_miss_3 实盘缺失；ep_misplaced 实际目录在盘B（跨盘偏移不应重置）
	szOK := writeEpisodePayload(t, dA.DataRoot, "tg_requeue/ep_ok", "a.bin", 16*1024, 1)
	szMis := writeEpisodePayload(t, dB.DataRoot, "tg_requeue/ep_misplaced", "b.bin", 12*1024, 2)
	const szMiss int64 = 32 * 1024

	now := time.Now().Format(time.RFC3339)
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_req_miss", Name: "缺失重置测试清单", SourceSQL: "SELECT 1", CreatedAt: now, UpdatedAt: now,
	}, []model.ManifestItem{
		{EpisodeID: "ep_ok", Bucket: "b", MinioPrefix: "p/ok/", TaskGroup: "tg_requeue", FolderName: "ep_ok", LocalRelPath: "tg_requeue/ep_ok", ExpectedSize: szOK},
		{EpisodeID: "ep_misplaced", Bucket: "b", MinioPrefix: "p/mis/", TaskGroup: "tg_requeue", FolderName: "ep_misplaced", LocalRelPath: "tg_requeue/ep_misplaced", ExpectedSize: szMis},
		{EpisodeID: "ep_miss_1", Bucket: "b", MinioPrefix: "p/m1/", TaskGroup: "tg_requeue", FolderName: "ep_miss_1", LocalRelPath: "tg_requeue/ep_miss_1", ExpectedSize: szMiss},
		{EpisodeID: "ep_miss_2", Bucket: "b", MinioPrefix: "p/m2/", TaskGroup: "tg_requeue", FolderName: "ep_miss_2", LocalRelPath: "tg_requeue/ep_miss_2", ExpectedSize: szMiss},
		{EpisodeID: "ep_miss_3", Bucket: "b", MinioPrefix: "p/m3/", TaskGroup: "tg_requeue", FolderName: "ep_miss_3", LocalRelPath: "tg_requeue/ep_miss_3", ExpectedSize: szMiss},
	})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListManifestItems(ctx, man.ManifestID, "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	byEp := make(map[string]int64, len(listed.Items))
	for _, it := range listed.Items {
		byEp[it.EpisodeID] = it.ID
	}

	runID := "run_req_miss"
	totalExp := szOK + szMis + 3*szMiss
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: runID, ManifestID: man.ManifestID, ManifestName: man.Name, RunName: "缺失重置测试批次",
		Status: model.RunStatusCompleted, TotalItems: 5, CompletedItems: 5,
		ExpectedBytes: totalExp, DownloadedBytes: totalExp, CreatedAt: now, StartedAt: now, FinishedAt: now,
	}, []model.DownloadRunDisk{
		{RunID: runID, DiskUUID: dA.DiskUUID, Label: dA.Label, MountPoint: dA.MountPoint, DataRoot: dA.DataRoot, PriorityOrder: 0, RuntimeState: model.DiskStateOnline, AssignedItems: 5, CompletedItems: 5, AssignedBytes: totalExp, WrittenBytes: totalExp},
		{RunID: runID, DiskUUID: dB.DiskUUID, Label: dB.Label, MountPoint: dB.MountPoint, DataRoot: dB.DataRoot, PriorityOrder: 1, RuntimeState: model.DiskStateOnline, AssignedItems: 0, CompletedItems: 0, AssignedBytes: 0, WrittenBytes: 0},
	}, []model.DownloadRunItemView{
		{RunID: runID, ManifestItemID: byEp["ep_ok"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "tg_requeue/ep_ok", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szOK, ActualBytes: szOK, TaskGroup: "tg_requeue"},
		{RunID: runID, ManifestItemID: byEp["ep_misplaced"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "tg_requeue/ep_misplaced", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szMis, ActualBytes: szMis, TaskGroup: "tg_requeue"},
		{RunID: runID, ManifestItemID: byEp["ep_miss_1"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "tg_requeue/ep_miss_1", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szMiss, ActualBytes: szMiss, TaskGroup: "tg_requeue"},
		{RunID: runID, ManifestItemID: byEp["ep_miss_2"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "tg_requeue/ep_miss_2", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szMiss, ActualBytes: szMiss, TaskGroup: "tg_requeue"},
		{RunID: runID, ManifestItemID: byEp["ep_miss_3"], AssignedDiskUUID: dA.DiskUUID, LocalRelPath: "tg_requeue/ep_miss_3", Status: model.ItemStatusCompleted, FileCount: 1, ExpectedBytes: szMiss, ActualBytes: szMiss, TaskGroup: "tg_requeue"},
	}); err != nil {
		t.Fatal(err)
	}

	// 先导出初始随盘 CSV（包含全部 5 条）
	csvWriterA := NewDiskCSVWriter(dA.DataRoot, runID)
	if _, err := csvWriterA.ExportAtomicFromStore(ctx, store, runID, dA.DiskUUID); err != nil {
		t.Fatal(err)
	}
	allRunItems, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	idByEp := make(map[string]int64, len(allRunItems.Items))
	for _, it := range allRunItems.Items {
		idByEp[it.EpisodeID] = it.ID
	}

	// 场景 1：原盘空间充足，指定重置 ep_ok + ep_misplaced + ep_miss_1
	// 期望仅 ep_miss_1 被重置且留在盘A，跳过 ep_ok 与 ep_misplaced，随盘 CSV 移除 ep_miss_1，批次从 COMPLETED 回退为 PAUSED
	res1, err := dlMgr.RequeueVerifiedMissingItems(ctx, runID, model.RequeueMissingItemsRequest{
		DiskUUID:  dA.DiskUUID,
		ItemIDs:   []int64{idByEp["ep_ok"], idByEp["ep_misplaced"], idByEp["ep_miss_1"]},
		AutoStart: false,
	})
	if err != nil {
		t.Fatalf("场景 1 重置缺失项失败: %v", err)
	}
	if res1.RequeuedCount != 1 || res1.KeptOnOriginalDisk != 1 || res1.SkippedPresentCount != 1 || res1.SkippedMisplacedCount != 1 {
		t.Fatalf("场景 1 返回计数不符预期: %+v", res1)
	}
	if res1.RunStatus != model.RunStatusPaused || len(res1.CSVSynchedDisks) != 1 {
		t.Fatalf("场景 1 批次状态或 CSV 同步结果异常: %+v", res1)
	}
	csvRaw, err := os.ReadFile(csvWriterA.FilePath())
	if err != nil {
		t.Fatalf("读取同步后的随盘 CSV 失败: %v", err)
	}
	if strings.Contains(string(csvRaw), "ep_miss_1") || !strings.Contains(string(csvRaw), "ep_ok") {
		t.Fatalf("随盘 CSV 应已移除 ep_miss_1 并保留 ep_ok，实际内容=%s", string(csvRaw))
	}
	detail1, err := store.GetDownloadRunDetail(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if detail1.Run.CompletedItems != 4 || detail1.Run.Status != model.RunStatusPaused || detail1.Run.FinishedAt != "" {
		t.Fatalf("批次汇总统计未同步更新: %+v", detail1.Run)
	}

	// 场景 2：盘A 已满（ReserveBytes=FreeBytes）、盘B 有空间，重置 ep_miss_2 应自动改派到盘B
	spA, err := disk.GetDiskSpace(dirA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := diskMgr.UpdateDisk(ctx, dA.DiskUUID, model.UpdateDiskRequest{
		Label: dA.Label, DataSubdir: "minio_data", ReserveBytes: spA.FreeBytes, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	res2, err := dlMgr.RequeueVerifiedMissingItems(ctx, runID, model.RequeueMissingItemsRequest{
		DiskUUID:  dA.DiskUUID,
		ItemIDs:   []int64{idByEp["ep_miss_2"]},
		AutoStart: false,
	})
	if err != nil {
		t.Fatalf("场景 2 满盘改派失败: %v", err)
	}
	if res2.RequeuedCount != 1 || res2.ReassignedToOtherDisk != 1 || res2.KeptOnOriginalDisk != 0 {
		t.Fatalf("场景 2 期望改派到盘B，实际=%+v", res2)
	}

	// 场景 3：盘A 与盘B 均已满，重置 ep_miss_3 应转待分配（assigned_disk_uuid=''）并置为 PAUSED_WAIT_DISK
	spB, err := disk.GetDiskSpace(dirB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := diskMgr.UpdateDisk(ctx, dB.DiskUUID, model.UpdateDiskRequest{
		Label: dB.Label, DataSubdir: "minio_data", ReserveBytes: spB.FreeBytes, MaxConcurrency: 2, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	res3, err := dlMgr.RequeueVerifiedMissingItems(ctx, runID, model.RequeueMissingItemsRequest{
		DiskUUID:  dA.DiskUUID,
		ItemIDs:   []int64{idByEp["ep_miss_3"]},
		AutoStart: false,
	})
	if err != nil {
		t.Fatalf("场景 3 全满转待分配失败: %v", err)
	}
	if res3.RequeuedCount != 1 || res3.UnassignedCount != 1 || res3.RunStatus != model.RunStatusPausedWaitDisk {
		t.Fatalf("场景 3 期望转待分配并置 PAUSED_WAIT_DISK，实际=%+v", res3)
	}

	afterItems, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: runID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	byEpAfter := make(map[string]model.DownloadRunItemView, len(afterItems.Items))
	for _, it := range afterItems.Items {
		byEpAfter[it.EpisodeID] = it
	}
	if byEpAfter["ep_miss_1"].Status != model.ItemStatusPending || byEpAfter["ep_miss_1"].AssignedDiskUUID != dA.DiskUUID {
		t.Fatalf("ep_miss_1 应为 PENDING 且留在盘A: %+v", byEpAfter["ep_miss_1"])
	}
	if byEpAfter["ep_miss_2"].Status != model.ItemStatusPending || byEpAfter["ep_miss_2"].AssignedDiskUUID != dB.DiskUUID || byEpAfter["ep_miss_2"].ReassignCount != 1 {
		t.Fatalf("ep_miss_2 应为 PENDING 且改派至盘B(reassign=1): %+v", byEpAfter["ep_miss_2"])
	}
	if byEpAfter["ep_miss_3"].Status != model.ItemStatusPending || byEpAfter["ep_miss_3"].AssignedDiskUUID != "" {
		t.Fatalf("ep_miss_3 应为 PENDING 且转待分配: %+v", byEpAfter["ep_miss_3"])
	}
	if byEpAfter["ep_misplaced"].Status != model.ItemStatusCompleted {
		t.Fatalf("跨盘偏移项 ep_misplaced 不应被误重置: %+v", byEpAfter["ep_misplaced"])
	}
}
