package sqlite

import (
	"context"

	"minio-downloader/internal/model"
)

// CreateCheckJob 创建一条新的 PG 核查任务记录。
func (s *Store) CreateCheckJob(ctx context.Context, job model.CheckJobSummary) error {
	_, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO check_jobs (
			check_job_id, dataset_type, mode, stale_days, include_deleted, retry_errors,
			workers, batch_size, start_time, end_time, limit_count, status,
			total_target, scanned_count, normal_count, missing_mcap, missing_video,
			partial_other, empty_count, error_count, last_error, started_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, job.CheckJobID, job.DatasetType, job.Mode, job.StaleDays,
		boolToInt(job.IncludeDeleted), boolToInt(job.RetryErrors),
		job.Workers, job.BatchSize, job.StartTime, job.EndTime, job.LimitCount, job.Status,
		job.TotalTarget, job.ScannedCount, job.NormalCount, job.MissingMcap, job.MissingVideo,
		job.PartialOther, job.EmptyCount, job.ErrorCount, job.LastError, job.StartedAt, job.FinishedAt)
	return err
}

// UpdateCheckJobProgress 更新核查任务进度与终态。
func (s *Store) UpdateCheckJobProgress(ctx context.Context, job model.CheckJobSummary) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE check_jobs
		SET status = ?, total_target = ?, scanned_count = ?, normal_count = ?,
			missing_mcap = ?, missing_video = ?, partial_other = ?, empty_count = ?,
			error_count = ?, last_error = ?, finished_at = ?
		WHERE check_job_id = ?
	`, job.Status, job.TotalTarget, job.ScannedCount, job.NormalCount,
		job.MissingMcap, job.MissingVideo, job.PartialOther, job.EmptyCount,
		job.ErrorCount, job.LastError, job.FinishedAt, job.CheckJobID)
	return err
}

// ListCheckJobs 分页查询本地 SQLite 核查任务历史。
func (s *Store) ListCheckJobs(ctx context.Context, page, pageSize int) (model.PageResult[model.CheckJobSummary], error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize

	var total int64
	if err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM check_jobs`).Scan(&total); err != nil {
		return model.PageResult[model.CheckJobSummary]{}, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT check_job_id, dataset_type, mode, stale_days, include_deleted, retry_errors,
			workers, batch_size, start_time, end_time, limit_count, status,
			total_target, scanned_count, normal_count, missing_mcap, missing_video,
			partial_other, empty_count, error_count, last_error, started_at, finished_at
		FROM check_jobs
		ORDER BY started_at DESC
		LIMIT ? OFFSET ?
	`, pageSize, offset)
	if err != nil {
		return model.PageResult[model.CheckJobSummary]{}, err
	}
	defer rows.Close()

	list := make([]model.CheckJobSummary, 0)
	for rows.Next() {
		var j model.CheckJobSummary
		var incDel, retryErr int
		if err := rows.Scan(
			&j.CheckJobID, &j.DatasetType, &j.Mode, &j.StaleDays, &incDel, &retryErr,
			&j.Workers, &j.BatchSize, &j.StartTime, &j.EndTime, &j.LimitCount, &j.Status,
			&j.TotalTarget, &j.ScannedCount, &j.NormalCount, &j.MissingMcap, &j.MissingVideo,
			&j.PartialOther, &j.EmptyCount, &j.ErrorCount, &j.LastError, &j.StartedAt, &j.FinishedAt,
		); err != nil {
			return model.PageResult[model.CheckJobSummary]{}, err
		}
		j.IncludeDeleted = incDel == 1
		j.RetryErrors = retryErr == 1
		list = append(list, j)
	}
	return model.PageResult[model.CheckJobSummary]{
		Items:    list,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, rows.Err()
}

// ResetInterruptedCheckJobs 进程重启时将残留 RUNNING 核查任务标记为 STOPPED。
func (s *Store) ResetInterruptedCheckJobs(ctx context.Context) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE check_jobs
		SET status = 'STOPPED', last_error = '服务重启中断', finished_at = ?
		WHERE status = 'RUNNING'
	`, nowRFC3339())
	return err
}
