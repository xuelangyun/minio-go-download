package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"minio-downloader/internal/model"
)

func TestSQLiteOpenMigrateAndManifestCRUD(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "downloader.db")

	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	// 验证内置 SQL 模板已预置
	tpls, err := store.ListSqlTemplates(ctx)
	if err != nil {
		t.Fatalf("查询模板失败: %v", err)
	}
	if len(tpls) < 4 {
		t.Fatalf("期望至少 4 个内置模板，实际 %d", len(tpls))
	}

	// 验证内置模板不可删除
	if err := store.DeleteSqlTemplate(ctx, "builtin_galbot_v22"); err == nil {
		t.Fatalf("内置模板不应允许删除")
	}

	// 验证清单固化与去重
	summary, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID:  "man_test_1",
		Name:        "测试清单",
		Description: "单元测试",
		SourceSQL:   "SELECT 1",
		DatasetType: "galbot_v22",
	}, []model.ManifestItem{
		{
			EpisodeID:    "1001",
			Bucket:       "rocp-data",
			MinioPrefix:  "collect-data/a/",
			TaskGroup:    "group_a",
			ExpectedSize: 1024,
			DurationSec:  12.5,
			DatasetType:  "galbot_v22",
		},
		{
			// 重复 bucket + minio_prefix 应被自动去重跳过
			EpisodeID:    "1001",
			Bucket:       "rocp-data",
			MinioPrefix:  "collect-data/a/",
			TaskGroup:    "group_a",
			ExpectedSize: 1024,
			DurationSec:  12.5,
			DatasetType:  "galbot_v22",
		},
	})
	if err != nil {
		t.Fatalf("创建清单失败: %v", err)
	}
	if summary.TotalItems != 1 || summary.DuplicateSkipped != 1 {
		t.Fatalf("清单去重统计异常: total=%d skipped=%d", summary.TotalItems, summary.DuplicateSkipped)
	}
}

func TestResetInterruptedRunsRecomputesAggregates(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "downloader.db")

	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	if _, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID:  "man_reset_1",
		Name:        "重启汇总测试",
		SourceSQL:   "SELECT 1",
		DatasetType: "galbot_v22",
	}, []model.ManifestItem{
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g", ExpectedSize: 1000},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g", ExpectedSize: 500},
		{EpisodeID: "ep_3", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "g", ExpectedSize: 2000},
		{EpisodeID: "ep_4", Bucket: "b", MinioPrefix: "p/4/", TaskGroup: "g", ExpectedSize: 3000},
	}); err != nil {
		t.Fatalf("创建测试清单失败: %v", err)
	}

	// 模拟崩溃前批次与分盘汇总列仍停留在 0，而明细表已落盘部分终态和 1 条脏 DOWNLOADING
	err = store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID:             "run_crash_1",
		ManifestID:        "man_reset_1",
		RunName:           "崩溃批次",
		Status:            model.RunStatusRunning,
		DisconnectWaitSec: 30,
		TotalItems:        4,
		ExpectedBytes:     6500,
	}, []model.DownloadRunDisk{
		{RunID: "run_crash_1", DiskUUID: "disk-a", MountPoint: "E:\\", DataRoot: "E:\\minio_data", PriorityOrder: 0, RuntimeState: model.DiskStateOnline},
		{RunID: "run_crash_1", DiskUUID: "disk-b", MountPoint: "F:\\", DataRoot: "F:\\minio_data", PriorityOrder: 1, RuntimeState: model.DiskStateOnline},
	}, []model.DownloadRunItemView{
		{ManifestItemID: 1, EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g", AssignedDiskUUID: "disk-a", LocalRelPath: "g/ep_1", Status: model.ItemStatusCompleted, FileCount: 2, ExpectedBytes: 1000, ActualBytes: 1000},
		{ManifestItemID: 2, EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g", AssignedDiskUUID: "disk-a", LocalRelPath: "g/ep_2", Status: model.ItemStatusSkippedEmpty, FileCount: 0, ExpectedBytes: 500, ActualBytes: 0},
		{ManifestItemID: 3, EpisodeID: "ep_3", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "g", AssignedDiskUUID: "disk-b", LocalRelPath: "g/ep_3", Status: model.ItemStatusFailed, FileCount: 0, ExpectedBytes: 2000, ActualBytes: 0},
		{ManifestItemID: 4, EpisodeID: "ep_4", Bucket: "b", MinioPrefix: "p/4/", TaskGroup: "g", AssignedDiskUUID: "disk-b", LocalRelPath: "g/ep_4", Status: model.ItemStatusDownloading, FileCount: 1, ExpectedBytes: 3000, ActualBytes: 777},
	})
	if err != nil {
		t.Fatalf("创建测试批次失败: %v", err)
	}

	// 同时创建一个已终结的 COMPLETED 批次，确保不会被篡改状态
	err = store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID:          "run_done_1",
		ManifestID:     "man_reset_1",
		RunName:        "已完成批次",
		Status:         model.RunStatusCompleted,
		TotalItems:     1,
		CompletedItems: 1,
	}, nil, nil)
	if err != nil {
		t.Fatalf("创建已完成批次失败: %v", err)
	}

	if err := store.ResetInterruptedRuns(ctx); err != nil {
		t.Fatalf("ResetInterruptedRuns 失败: %v", err)
	}

	detail, err := store.GetDownloadRunDetail(ctx, "run_crash_1")
	if err != nil {
		t.Fatalf("查询恢复后批次详情失败: %v", err)
	}
	r := detail.Run
	if r.Status != model.RunStatusPaused {
		t.Fatalf("期望状态 PAUSED，实际 %s", r.Status)
	}
	if r.CompletedItems != 1 || r.SkippedEmptyItems != 1 || r.FailedItems != 1 || r.DownloadedBytes != 1000 {
		t.Fatalf("批次汇总统计重算错误: %+v", r)
	}

	if len(detail.Disks) != 2 {
		t.Fatalf("期望 2 块盘，实际 %d", len(detail.Disks))
	}
	da, db := detail.Disks[0], detail.Disks[1]
	if da.AssignedItems != 2 || da.CompletedItems != 2 || da.AssignedBytes != 1500 || da.WrittenBytes != 1000 {
		t.Fatalf("disk-a 汇总统计错误: %+v", da)
	}
	if db.AssignedItems != 2 || db.CompletedItems != 0 || db.AssignedBytes != 5000 || db.WrittenBytes != 0 {
		t.Fatalf("disk-b 汇总统计错误: %+v", db)
	}

	itemsPage, err := store.ListDownloadRunItems(ctx, model.DownloadItemFilter{RunID: "run_crash_1", Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("查询明细失败: %v", err)
	}
	var ep4Found bool
	for _, it := range itemsPage.Items {
		if it.EpisodeID == "ep_4" {
			ep4Found = true
			if it.Status != model.ItemStatusPending || it.ActualBytes != 0 || it.FileCount != 0 {
				t.Fatalf("ep_4 应重置为干净 PENDING，实际: %+v", it)
			}
		}
	}
	if !ep4Found {
		t.Fatalf("未找到 ep_4 明细")
	}

	doneDetail, err := store.GetDownloadRunDetail(ctx, "run_done_1")
	if err != nil {
		t.Fatalf("查询已完成批次失败: %v", err)
	}
	if doneDetail.Run.Status != model.RunStatusCompleted {
		t.Fatalf("已完成批次状态不应被修改，实际 %s", doneDetail.Run.Status)
	}
}
