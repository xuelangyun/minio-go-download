package query

import (
	"testing"

	"minio-downloader/internal/model"
)

func TestValidateReadOnlySQL(t *testing.T) {
	okSQL := "-- 注释\nSELECT episode_id, parent_key AS minio_path FROM t WHERE name = 'a;b';"
	cleaned, err := ValidateReadOnlySQL(okSQL)
	if err != nil {
		t.Fatalf("合法只读 SQL 不应报错: %v", err)
	}
	if cleaned == "" {
		t.Fatalf("清理后 SQL 不应为空")
	}

	cases := []string{
		"DELETE FROM public.minio_kupasi_scene_task",
		"SELECT 1; DROP TABLE foo",
		"WITH x AS (DELETE FROM a RETURNING *) SELECT * FROM x",
		"UPDATE t SET a = 1",
	}
	for _, sql := range cases {
		if _, err := ValidateReadOnlySQL(sql); err == nil {
			t.Fatalf("危险 SQL 未被拦截: %s", sql)
		}
	}
}

func TestCheckContractColumns(t *testing.T) {
	c1 := CheckContractColumns([]string{"episode_id", "minio_path", "task_group", "parent_dir", "folder_name", "sn_code"})
	if !c1.Valid || c1.EpisodeIdx != 0 || c1.MinioPathIdx != 1 || c1.ParentDirIdx != 3 || c1.FolderNameIdx != 4 || c1.Roles[5] != "extra" {
		t.Fatalf("标准契约校验失败: %+v", c1)
	}

	c2 := CheckContractColumns([]string{"episode_id", "bucket"})
	if c2.Valid || len(c2.MissingRequiredCols) != 1 {
		t.Fatalf("缺少 minio_prefix 时应校验失败: %+v", c2)
	}
}

func TestQuotaLimiter(t *testing.T) {
	limiter := NewQuotaLimiter(model.QuotaOptions{
		MaxTotalBytes: 1000,
		MaxRowCount:   3,
	})
	if d := limiter.TryAccept(400, 10); d != QuotaAccept {
		t.Fatalf("第 1 条应接受，实际=%v", d)
	}
	if d := limiter.TryAccept(400, 10); d != QuotaAccept {
		t.Fatalf("第 2 条应接受，实际=%v", d)
	}
	// 第 3 条会超 1000 字节，应拒绝并截断
	if d := limiter.TryAccept(300, 10); d != QuotaStop {
		t.Fatalf("超字节上限应截断，实际=%v", d)
	}

	// 验证首条例外：单条大于上限时仍放行首条并立即停止
	oversizeLimiter := NewQuotaLimiter(model.QuotaOptions{MaxTotalBytes: 100})
	if d := oversizeLimiter.TryAccept(500, 5); d != QuotaAcceptAndStop {
		t.Fatalf("首条超限应返回 QuotaAcceptAndStop，实际=%v", d)
	}
}
