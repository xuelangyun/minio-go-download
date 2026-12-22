package checker

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
)

// KupasiV21Adapter 银河2.1 核查适配器（动态多桶首段剥离，统计全部 .mcap）。
type KupasiV21Adapter struct{}

func (a *KupasiV21Adapter) DatasetType() string     { return model.DatasetKupasiV21 }
func (a *KupasiV21Adapter) CheckTableName() string  { return "public.minio_kupasi_scene_task_check" }
func (a *KupasiV21Adapter) SourceTableName() string { return "public.minio_kupasi_scene_task" }

// EnsureCheckTable 幂等确保银河2.1 核查表存在（完全兼容现有字段）。
func (a *KupasiV21Adapter) EnsureCheckTable(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS public.minio_kupasi_scene_task_check (
			episode_id        text PRIMARY KEY,
			mcap_count        int4 NOT NULL DEFAULT 0,
			mcap_size         int8 NOT NULL DEFAULT 0,
			video_count       int4 NOT NULL DEFAULT 0,
			video_size        int8 NOT NULL DEFAULT 0,
			video_duration    float8,
			video_source_file varchar(255),
			total_file_count  int4 NOT NULL DEFAULT 0,
			total_size        int8 NOT NULL DEFAULT 0,
			check_status      varchar(32) NOT NULL DEFAULT '',
			error_msg         text,
			checked_at        timestamp(0),
			updated_at        timestamp(0)
		);
	`)
	return err
}

// BuildSelectQuery 构建银河2.1 核查游标查询（默认仅扫描 del_flag=0，可选包含已删除记录）。
func (a *KupasiV21Adapter) BuildSelectQuery(req model.StartCheckJobRequest) (string, []any) {
	conds := []string{"t.parent_key IS NOT NULL", "t.parent_key <> ''"}
	args := make([]any, 0, 6)
	argIdx := 1

	if !req.IncludeDeleted {
		conds = append(conds, "t.del_flag = 0")
	}

	switch req.Mode {
	case model.CheckModeIncremental:
		sub := []string{"c.episode_id IS NULL"}
		if req.RetryErrors {
			sub = append(sub, "c.check_status = 'error'")
		}
		if req.RetryEmpty {
			sub = append(sub, "c.check_status = 'empty'")
		}
		conds = append(conds, "("+strings.Join(sub, " OR ")+")")
	case model.CheckModeStale:
		days := req.StaleDays
		if days <= 0 {
			days = 7
		}
		sub := []string{
			"c.episode_id IS NULL",
			fmt.Sprintf("c.checked_at < NOW() - make_interval(days => $%d)", argIdx),
		}
		args = append(args, days)
		argIdx++
		if req.RetryErrors {
			sub = append(sub, "c.check_status = 'error'")
		}
		if req.RetryEmpty {
			sub = append(sub, "c.check_status = 'empty'")
		}
		conds = append(conds, "("+strings.Join(sub, " OR ")+")")
	case model.CheckModeForce:
		// 全量或按条件强制重刷
	}

	if st := strings.TrimSpace(req.StartTime); st != "" {
		conds = append(conds, fmt.Sprintf("t.create_time >= $%d", argIdx))
		args = append(args, st)
		argIdx++
	}
	if et := strings.TrimSpace(req.EndTime); et != "" {
		conds = append(conds, fmt.Sprintf("t.create_time <= $%d", argIdx))
		args = append(args, et)
		argIdx++
	}
	if len(req.EpisodeIDs) > 0 {
		conds = append(conds, fmt.Sprintf("t.episode_id = ANY($%d)", argIdx))
		args = append(args, req.EpisodeIDs)
		argIdx++
	}

	sql := `
		SELECT t.episode_id, t.parent_key
		FROM public.minio_kupasi_scene_task t
		LEFT JOIN public.minio_kupasi_scene_task_check c ON c.episode_id = t.episode_id
		WHERE ` + strings.Join(conds, " AND ") + `
		ORDER BY t.episode_id ASC`
	if req.LimitCount > 0 {
		sql += fmt.Sprintf(" LIMIT %d", req.LimitCount)
	}
	return sql, args
}

// ResolveTarget 动态剥离 parent_key 首段真实桶名并幂等拼接 episode_id（修复旧脚本硬编码 kupasi-data 缺陷）。
func (a *KupasiV21Adapter) ResolveTarget(t CheckTarget, lookup minioext.BucketLookup) minioext.ResolvedMinioTarget {
	return minioext.ResolveBucketAndPrefix(minioext.PathResolveInput{
		RawPath:       t.ParentKey,
		DefaultBucket: "kupasi-data",
		EpisodeID:     t.EpisodeID,
		AppendEpisode: true,
	}, lookup)
}

// IsValidMcap 银河2.1 统计全部 .mcap 文件（含 data.mcap）。
func (a *KupasiV21Adapter) IsValidMcap(objectKey string) bool {
	base := strings.ToLower(path.Base(objectKey))
	return strings.HasSuffix(base, ".mcap")
}

// BatchUpsert 使用 pgx.Batch 批量 Upsert 到银河2.1 核查表。
func (a *KupasiV21Adapter) BatchUpsert(ctx context.Context, pool *pgxpool.Pool, records []CheckRecord) error {
	if len(records) == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const q = `
		INSERT INTO public.minio_kupasi_scene_task_check (
			episode_id, mcap_count, mcap_size,
			video_count, video_size, video_duration, video_source_file,
			total_file_count, total_size, check_status, error_msg,
			checked_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NOW())
		ON CONFLICT (episode_id) DO UPDATE SET
			mcap_count        = EXCLUDED.mcap_count,
			mcap_size         = EXCLUDED.mcap_size,
			video_count       = EXCLUDED.video_count,
			video_size        = EXCLUDED.video_size,
			video_duration    = EXCLUDED.video_duration,
			video_source_file = EXCLUDED.video_source_file,
			total_file_count  = EXCLUDED.total_file_count,
			total_size        = EXCLUDED.total_size,
			check_status      = EXCLUDED.check_status,
			error_msg         = EXCLUDED.error_msg,
			checked_at        = EXCLUDED.checked_at,
			updated_at        = NOW()
	`
	batch := &pgx.Batch{}
	for _, r := range records {
		var srcFile *string
		if r.VideoSourceFile != "" {
			s := r.VideoSourceFile
			srcFile = &s
		}
		var errMsg *string
		if r.ErrorMsg != "" {
			e := r.ErrorMsg
			errMsg = &e
		}
		batch.Queue(q,
			r.EpisodeID, r.McapCount, r.McapSize,
			r.VideoCount, r.VideoSize, r.VideoDuration, srcFile,
			r.TotalFileCount, r.TotalSize, r.CheckStatus, errMsg,
			r.CheckedAt,
		)
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return fmt.Errorf("批量写入银河2.1核查表失败: %w", err)
		}
	}
	if err := br.Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
