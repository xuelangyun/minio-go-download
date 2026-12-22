package checker

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"minio-downloader/internal/minioext"
	"minio-downloader/internal/model"
)

// CheckTarget 待核查的单条业务记录。
type CheckTarget struct {
	EpisodeID string // 业务 episode_id（银河2.2 为 int4 字符串，银河2.1 为 text）
	ParentKey string // PG 原始 parent_key
}

// CheckRecord 单条核查产出结果，用于批量 Upsert 到 PG 核查表。
type CheckRecord struct {
	EpisodeID       string    // 业务 episode_id
	McapCount       int       // 有效 mcap 数量
	McapSize        int64     // 有效 mcap 总字节
	VideoCount      int       // 视频文件数量
	VideoSize       int64     // 视频文件总字节
	VideoDuration   *float64  // 代表视频时长（秒，无视频或失败时为 nil）
	VideoSourceFile string    // 代表视频文件名
	TotalFileCount  int       // 目录真实文件总数
	TotalSize       int64     // 目录真实文件总字节
	CheckStatus     string    // normal/missing_mcap/missing_video/partial_other/empty/error
	ErrorMsg        string    // 异常信息
	CheckedAt       time.Time // 核查完成时间
}

// DatasetAdapter 定义银河2.2 与 银河2.1 核查适配器的统一接口。
type DatasetAdapter interface {
	DatasetType() string
	CheckTableName() string
	SourceTableName() string
	EnsureCheckTable(ctx context.Context, pool *pgxpool.Pool) error
	BuildSelectQuery(req model.StartCheckJobRequest) (string, []any)
	ResolveTarget(t CheckTarget, lookup minioext.BucketLookup) minioext.ResolvedMinioTarget
	IsValidMcap(objectKey string) bool
	BatchUpsert(ctx context.Context, pool *pgxpool.Pool, records []CheckRecord) error
}

// GalbotV22Adapter 银河2.2 核查适配器（固定桶 rocp-data，排除 data.mcap）。
type GalbotV22Adapter struct{}

func (a *GalbotV22Adapter) DatasetType() string     { return model.DatasetGalbotV22 }
func (a *GalbotV22Adapter) CheckTableName() string  { return "public.minio_galbot_scene_task_jobs_check" }
func (a *GalbotV22Adapter) SourceTableName() string { return "public.minio_galbot_scene_task_jobs" }

// EnsureCheckTable 幂等确保银河2.2 核查表存在（完全兼容现有字段）。
func (a *GalbotV22Adapter) EnsureCheckTable(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS public.minio_galbot_scene_task_jobs_check (
			episode_id        int4 PRIMARY KEY,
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

// BuildSelectQuery 构建银河2.2 核查游标查询（默认包含 del_flag=1 以排查残留）。
func (a *GalbotV22Adapter) BuildSelectQuery(req model.StartCheckJobRequest) (string, []any) {
	conds := []string{"j.parent_key IS NOT NULL", "j.parent_key <> ''"}
	args := make([]any, 0, 6)
	argIdx := 1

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
		// 全量或按过滤条件强制重刷
	}

	if st := strings.TrimSpace(req.StartTime); st != "" {
		conds = append(conds, fmt.Sprintf("j.create_time >= $%d", argIdx))
		args = append(args, st)
		argIdx++
	}
	if et := strings.TrimSpace(req.EndTime); et != "" {
		conds = append(conds, fmt.Sprintf("j.create_time <= $%d", argIdx))
		args = append(args, et)
		argIdx++
	}
	if len(req.EpisodeIDs) > 0 {
		ids := make([]int32, 0, len(req.EpisodeIDs))
		for _, raw := range req.EpisodeIDs {
			if v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 32); err == nil {
				ids = append(ids, int32(v))
			}
		}
		if len(ids) > 0 {
			conds = append(conds, fmt.Sprintf("j.episode_id = ANY($%d)", argIdx))
			args = append(args, ids)
			argIdx++
		}
	}

	sql := `
		SELECT j.episode_id::text, j.parent_key
		FROM public.minio_galbot_scene_task_jobs j
		LEFT JOIN public.minio_galbot_scene_task_jobs_check c ON c.episode_id = j.episode_id
		WHERE ` + strings.Join(conds, " AND ") + `
		ORDER BY j.episode_id ASC`
	if req.LimitCount > 0 {
		sql += fmt.Sprintf(" LIMIT %d", req.LimitCount)
	}
	return sql, args
}

// ResolveTarget 银河2.2 固定使用 rocp-data 桶，前缀即规范化 parent_key/。
func (a *GalbotV22Adapter) ResolveTarget(t CheckTarget, lookup minioext.BucketLookup) minioext.ResolvedMinioTarget {
	return minioext.ResolveBucketAndPrefix(minioext.PathResolveInput{
		RawPath:        t.ParentKey,
		ExplicitBucket: "rocp-data",
		DefaultBucket:  "rocp-data",
		EpisodeID:      t.EpisodeID,
		AppendEpisode:  false,
	}, lookup)
}

// IsValidMcap 银河2.2 统计 .mcap 且排除 data.mcap。
func (a *GalbotV22Adapter) IsValidMcap(objectKey string) bool {
	base := strings.ToLower(path.Base(objectKey))
	return strings.HasSuffix(base, ".mcap") && base != "data.mcap"
}

// BatchUpsert 使用 pgx.Batch 批量 Upsert 到银河2.2 核查表。
func (a *GalbotV22Adapter) BatchUpsert(ctx context.Context, pool *pgxpool.Pool, records []CheckRecord) error {
	if len(records) == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const q = `
		INSERT INTO public.minio_galbot_scene_task_jobs_check (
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
		epInt, err := strconv.ParseInt(r.EpisodeID, 10, 32)
		if err != nil {
			continue
		}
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
			int32(epInt), r.McapCount, r.McapSize,
			r.VideoCount, r.VideoSize, r.VideoDuration, srcFile,
			r.TotalFileCount, r.TotalSize, r.CheckStatus, errMsg,
			r.CheckedAt,
		)
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return fmt.Errorf("批量写入银河2.2核查表失败: %w", err)
		}
	}
	if err := br.Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
