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
