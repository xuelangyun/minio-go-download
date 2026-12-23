package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
			ParentDir:    "group_a",
			FolderName:   "a",
			LocalRelPath: "group_a/a",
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
			ParentDir:    "group_a",
			FolderName:   "a",
			LocalRelPath: "group_a/a",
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
		{EpisodeID: "ep_1", Bucket: "b", MinioPrefix: "p/1/", TaskGroup: "g", FolderName: "ep_1", LocalRelPath: "g/ep_1", ExpectedSize: 1000},
		{EpisodeID: "ep_2", Bucket: "b", MinioPrefix: "p/2/", TaskGroup: "g", FolderName: "ep_2", LocalRelPath: "g/ep_2", ExpectedSize: 500},
		{EpisodeID: "ep_3", Bucket: "b", MinioPrefix: "p/3/", TaskGroup: "g", FolderName: "ep_3", LocalRelPath: "g/ep_3", ExpectedSize: 2000},
		{EpisodeID: "ep_4", Bucket: "b", MinioPrefix: "p/4/", TaskGroup: "g", FolderName: "ep_4", LocalRelPath: "g/ep_4", ExpectedSize: 3000},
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

func TestDeleteManifestIndexesAndLargeCascade(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "downloader.db")

	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer store.Close()

	// 1. 确认防全表扫描的外键索引均已创建
	for _, idxName := range []string{"idx_download_runs_manifest", "idx_run_items_manifest_item"} {
		var found int
		if err := store.readDB.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM sqlite_master WHERE type = 'index' AND name = ?`, idxName,
		).Scan(&found); err != nil {
			t.Fatalf("查询索引 %s 失败: %v", idxName, err)
		}
		if found != 1 {
			t.Fatalf("缺少关键外键索引 %s", idxName)
		}
	}

	// 2. 构造两份各含 2000 条明细的清单与对应批次，覆盖级联删除 + 保留清单不受影响
	const n = 2000
	makeItems := func(prefix string) []model.ManifestItem {
		out := make([]model.ManifestItem, 0, n)
		for i := 0; i < n; i++ {
			ep := fmt.Sprintf("%s_ep_%d", prefix, i)
			out = append(out, model.ManifestItem{
				EpisodeID:    ep,
				Bucket:       "b",
				MinioPrefix:  fmt.Sprintf("%s/%d/", prefix, i),
				TaskGroup:    "g",
				ParentDir:    "g",
				FolderName:   ep,
				LocalRelPath: "g/" + ep,
				ExpectedSize: 1024,
			})
		}
		return out
	}
	if _, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_keep", Name: "保留清单", SourceSQL: "SELECT 1", DatasetType: "galbot_v22",
	}, makeItems("keep")); err != nil {
		t.Fatalf("创建保留清单失败: %v", err)
	}
	if _, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_del", Name: "待删清单", SourceSQL: "SELECT 1", DatasetType: "galbot_v22",
	}, makeItems("del")); err != nil {
		t.Fatalf("创建待删清单失败: %v", err)
	}

	keepItems, err := store.GetAllManifestItems(ctx, "man_keep")
	if err != nil {
		t.Fatalf("读取保留清单明细失败: %v", err)
	}
	delItems, err := store.GetAllManifestItems(ctx, "man_del")
	if err != nil {
		t.Fatalf("读取待删清单明细失败: %v", err)
	}

	toRunItems := func(items []model.ManifestItem, status string) []model.DownloadRunItemView {
		out := make([]model.DownloadRunItemView, 0, len(items))
		for _, it := range items {
			out = append(out, model.DownloadRunItemView{
				ManifestItemID:   it.ID,
				EpisodeID:        it.EpisodeID,
				Bucket:           it.Bucket,
				MinioPrefix:      it.MinioPrefix,
				TaskGroup:        it.TaskGroup,
				AssignedDiskUUID: "disk-a",
				LocalRelPath:     "g/" + it.EpisodeID,
				Status:           status,
				ExpectedBytes:    it.ExpectedSize,
			})
		}
		return out
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: "run_keep", ManifestID: "man_keep", RunName: "keep", Status: model.RunStatusRunning, TotalItems: n,
	}, []model.DownloadRunDisk{{RunID: "run_keep", DiskUUID: "disk-a", MountPoint: "E:\\", DataRoot: "E:\\d", RuntimeState: model.DiskStateOnline}}, toRunItems(keepItems, model.ItemStatusPending)); err != nil {
		t.Fatalf("创建保留批次失败: %v", err)
	}
	if err := store.CreateDownloadRun(ctx, model.DownloadRunSummary{
		RunID: "run_del_paused", ManifestID: "man_del", RunName: "del", Status: model.RunStatusPaused, TotalItems: n,
	}, []model.DownloadRunDisk{{RunID: "run_del_paused", DiskUUID: "disk-a", MountPoint: "E:\\", DataRoot: "E:\\d", RuntimeState: model.DiskStateOnline}}, toRunItems(delItems, model.ItemStatusPending)); err != nil {
		t.Fatalf("创建待删暂停批次失败: %v", err)
	}

	// 3. 存在 PAUSED 批次时必须拒绝删除并给出清晰原因
	if err := store.DeleteManifest(ctx, "man_del"); err == nil || !strings.Contains(err.Error(), "取消") {
		t.Fatalf("存在 PAUSED 批次应拒绝删除并提示先取消，实际 err=%v", err)
	}

	// 4. 将待删批次置为 CANCELLED 后执行删除，应走索引快速完成且不误伤保留清单
	if err := store.SyncDownloadRunStats(ctx, "run_del_paused", model.RunStatusCancelled, "cancelled", true); err != nil {
		t.Fatalf("取消待删批次失败: %v", err)
	}
	start := time.Now()
	if err := store.DeleteManifest(ctx, "man_del"); err != nil {
		t.Fatalf("删除已取消清单失败: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("删除 2000 条关联清单耗时异常过长: %v", elapsed)
	}
	t.Logf("删除 2000 条清单（库内另存 2000 条活跃批次明细）耗时: %v", elapsed)

	if _, err := store.GetManifestDetail(ctx, "man_del"); err == nil {
		t.Fatalf("man_del 删除后不应再查询到")
	}
	keepAfter, err := store.GetManifestDetail(ctx, "man_keep")
	if err != nil || keepAfter.TotalItems != n || keepAfter.RunCount != 1 {
		t.Fatalf("man_keep 数据不应受影响: err=%v detail=%+v", err, keepAfter)
	}
}

func TestV2SchemaRebuildFromLegacyAndFastPlanRunLifecycle(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "v2_rebuild.db")

	// 1. 构造旧版宽表 v1 数据库（user_version=0，含旧 download_run_items 冗余列与旧 manifest 索引）
	legacyDB, err := sql.Open("sqlite", fmt.Sprintf("file:%s", filepath.ToSlash(dbPath)))
	if err != nil {
		t.Fatalf("创建模拟旧库失败: %v", err)
	}
	legacyDDL := `
		CREATE TABLE app_settings (setting_key TEXT PRIMARY KEY, setting_value TEXT NOT NULL, updated_at TEXT NOT NULL);
		INSERT INTO app_settings VALUES ('pg_config', '{"host":"10.0.0.1"}', '2026-01-01T00:00:00Z');
		CREATE TABLE manifests (
			manifest_id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
			source_sql TEXT NOT NULL, quota_json TEXT NOT NULL DEFAULT '', dataset_type TEXT NOT NULL DEFAULT '',
			total_items INTEGER NOT NULL DEFAULT 0, total_groups INTEGER NOT NULL DEFAULT 0,
			total_expected_size INTEGER NOT NULL DEFAULT 0, total_duration_sec REAL NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE manifest_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT, manifest_id TEXT NOT NULL, episode_id TEXT NOT NULL,
			bucket TEXT NOT NULL, minio_prefix TEXT NOT NULL, task_group TEXT NOT NULL,
			parent_dir TEXT NOT NULL DEFAULT '', folder_name TEXT NOT NULL, local_rel_path TEXT NOT NULL,
			expected_size INTEGER NOT NULL DEFAULT 0, duration_sec REAL NOT NULL DEFAULT 0,
			dataset_type TEXT NOT NULL DEFAULT '', extra_meta_json TEXT NOT NULL DEFAULT '{}',
			UNIQUE (manifest_id, bucket, minio_prefix), UNIQUE (manifest_id, local_rel_path)
		);
		CREATE INDEX idx_manifest_items_mid_group ON manifest_items (manifest_id, task_group);
		CREATE TABLE download_runs (run_id TEXT PRIMARY KEY, manifest_id TEXT NOT NULL, run_name TEXT NOT NULL, status TEXT NOT NULL);
		CREATE TABLE download_run_disks (id INTEGER PRIMARY KEY, run_id TEXT NOT NULL, disk_uuid TEXT NOT NULL);
		CREATE TABLE download_run_items (id INTEGER PRIMARY KEY, run_id TEXT NOT NULL, manifest_item_id INTEGER NOT NULL, episode_id TEXT NOT NULL);
		INSERT INTO download_runs VALUES ('old_run', 'old_man', 'legacy', 'CANCELLED');
		INSERT INTO download_run_items VALUES (1, 'old_run', 1, 'legacy_ep');
	`
	if _, err := legacyDB.ExecContext(ctx, legacyDDL); err != nil {
		_ = legacyDB.Close()
		t.Fatalf("初始化模拟旧库失败: %v", err)
	}
	_ = legacyDB.Close()

	// 2. 用 Open 打开后应自动一次性升级至 v2：旧批次表重建为瘦身结构，app_settings 保留，auto_vacuum 启用增量模式
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open 升级旧库失败: %v", err)
	}
	defer store.Close()

	var uv, autoVac int
	_ = store.readDB.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&uv)
	_ = store.readDB.QueryRowContext(ctx, `PRAGMA auto_vacuum;`).Scan(&autoVac)
	if uv != currentSchemaVersion || autoVac != 2 {
		t.Fatalf("期望 user_version=%d 且 auto_vacuum=2，实际 uv=%d autoVac=%d", currentSchemaVersion, uv, autoVac)
	}
	val, ok, err := store.GetSetting(ctx, "pg_config")
	if err != nil || !ok || !strings.Contains(val, "10.0.0.1") {
		t.Fatalf("升级 v2 应保留 app_settings 配置: ok=%v val=%q err=%v", ok, val, err)
	}
	var legacyColCount int
	_ = store.readDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM pragma_table_info('download_run_items') WHERE name = 'episode_id'`).Scan(&legacyColCount)
	if legacyColCount != 0 {
		t.Fatalf("download_run_items 应已瘦身移除 episode_id 冗余列")
	}

	// 3. 构造 20,000 条 / 67 组大清单，验证批量建清单、按组聚合预演、SQL 直灌建批次、游标分页与分批删除
	const totalItems = 20000
	const groupCount = 67
	items := make([]model.ManifestItem, 0, totalItems)
	for i := 0; i < totalItems; i++ {
		grp := fmt.Sprintf("grp_%02d", i%groupCount)
		ep := fmt.Sprintf("ep_%06d", i)
		items = append(items, model.ManifestItem{
			EpisodeID:    ep,
			Bucket:       "rocp-data",
			MinioPrefix:  fmt.Sprintf("%s/%s/", grp, ep),
			TaskGroup:    grp,
			ParentDir:    grp,
			FolderName:   ep,
			LocalRelPath: grp + "/" + ep,
			ExpectedSize: 1024 * 1024,
		})
	}

	tMan := time.Now()
	man, err := store.CreateManifestWithItems(ctx, model.ManifestSummary{
		ManifestID: "man_20k", Name: "2万条压测清单", SourceSQL: "SELECT 1", DatasetType: "galbot_v22",
	}, items)
	if err != nil || man.TotalItems != totalItems || man.TotalGroups != groupCount {
		t.Fatalf("批量创建 2 万条清单失败: err=%v summary=%+v", err, man)
	}
	t.Logf("CreateManifestWithItems (20k/%d组) 耗时: %v", groupCount, time.Since(tMan))

	tGrp := time.Now()
	stats, err := store.GetManifestGroupPlanStats(ctx, "man_20k")
	if err != nil || len(stats) != groupCount {
		t.Fatalf("按组聚合统计失败: err=%v len=%d", err, len(stats))
	}
	t.Logf("GetManifestGroupPlanStats (20k/%d组) 耗时: %v", groupCount, time.Since(tGrp))

	fullGroupDisk := make(map[string]string, groupCount)
	for i, g := range stats {
		fullGroupDisk[g.TaskGroup] = fmt.Sprintf("disk-%d", i%5)
	}
	runDisks := make([]model.DownloadRunDisk, 5)
	for i := 0; i < 5; i++ {
		du := fmt.Sprintf("disk-%d", i)
		runDisks[i] = model.DownloadRunDisk{
			RunID: "run_20k", DiskUUID: du, MountPoint: "/mnt/" + du, DataRoot: "/mnt/" + du + "/data",
			PriorityOrder: i, RuntimeState: model.DiskStateOnline,
		}
	}

	tCreateRun := time.Now()
	if err := store.CreateDownloadRunFromPlan(ctx, model.DownloadRunSummary{
		RunID: "run_20k", ManifestID: "man_20k", RunName: "2万条直灌批次",
		Status: model.RunStatusRunning, TotalItems: totalItems, ExpectedBytes: totalItems * 1024 * 1024,
	}, runDisks, fullGroupDisk, nil); err != nil {
		t.Fatalf("CreateDownloadRunFromPlan 失败: %v", err)
	}
	t.Logf("CreateDownloadRunFromPlan (20k) 耗时: %v", time.Since(tCreateRun))

	// 验证覆盖索引分组计数与游标分页拉取
	counts, err := store.GetRunPendingCountsByDisk(ctx, "run_20k")
	if err != nil {
		t.Fatalf("GetRunPendingCountsByDisk 失败: %v", err)
	}
	var sumPending int64
	for _, c := range counts {
		sumPending += c
	}
	if sumPending != totalItems {
		t.Fatalf("各盘待执行总数期望 %d，实际 %d", totalItems, sumPending)
	}

	page1, err := store.FetchDiskPendingItemsPage(ctx, "run_20k", "disk-0", 0, 1000)
	if err != nil || len(page1) != 1000 || page1[0].EpisodeID == "" || page1[0].LocalRelPath == "" {
		t.Fatalf("游标分页拉取异常: err=%v len=%d first=%+v", err, len(page1), page1[0])
	}

	// 运行态禁止删除；取消后支持 hideCancelled 过滤与分批快速删除
	if err := store.DeleteDownloadRun(ctx, "run_20k"); err == nil {
		t.Fatalf("RUNNING 状态批次不应允许删除")
	}
	if err := store.SyncDownloadRunStats(ctx, "run_20k", model.RunStatusCancelled, "cancelled", true); err != nil {
		t.Fatalf("置为 CANCELLED 失败: %v", err)
	}
	visiblePage, err := store.ListDownloadRuns(ctx, 1, 20, true)
	if err != nil || visiblePage.Total != 0 {
		t.Fatalf("hideCancelled=true 期望隐藏已取消批次，实际 total=%d err=%v", visiblePage.Total, err)
	}
	allPage, err := store.ListDownloadRuns(ctx, 1, 20, false)
	if err != nil || allPage.Total != 1 {
		t.Fatalf("hideCancelled=false 期望可见 1 条批次，实际 total=%d err=%v", allPage.Total, err)
	}

	tDel := time.Now()
	if err := store.DeleteDownloadRun(ctx, "run_20k"); err != nil {
		t.Fatalf("分批删除已取消批次失败: %v", err)
	}
	t.Logf("DeleteDownloadRun (20k 分批删除) 耗时: %v", time.Since(tDel))

	if _, err := store.GetDownloadRunDetail(ctx, "run_20k"); err == nil {
		t.Fatalf("删除后不应再查询到 run_20k")
	}
}
