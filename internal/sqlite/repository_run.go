package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"minio-downloader/internal/model"
)

// CreateDownloadRun 在单事务内写入下载批次、绑定磁盘快照与全部 episode 明细。
func (s *Store) CreateDownloadRun(
	ctx context.Context,
	run model.DownloadRunSummary,
	disks []model.DownloadRunDisk,
	items []model.DownloadRunItemView,
) error {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := nowRFC3339()
	if run.CreatedAt == "" {
		run.CreatedAt = now
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO download_runs (
			run_id, manifest_id, run_name, status, disconnect_wait_sec,
			total_items, completed_items, skipped_empty_items, failed_items,
			expected_bytes, downloaded_bytes, last_error, created_at, started_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, run.RunID, run.ManifestID, run.RunName, run.Status, run.DisconnectWaitSec,
		run.TotalItems, run.CompletedItems, run.SkippedEmptyItems, run.FailedItems,
		run.ExpectedBytes, run.DownloadedBytes, run.LastError, run.CreatedAt, run.StartedAt, run.FinishedAt)
	if err != nil {
		return fmt.Errorf("插入 download_runs 失败: %w", err)
	}

	for _, d := range disks {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO download_run_disks (
				run_id, disk_uuid, mount_point, data_root, priority_order,
				runtime_state, assigned_items, completed_items, assigned_bytes, written_bytes
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, run.RunID, d.DiskUUID, d.MountPoint, d.DataRoot, d.PriorityOrder,
			d.RuntimeState, d.AssignedItems, d.CompletedItems, d.AssignedBytes, d.WrittenBytes)
		if err != nil {
			return fmt.Errorf("插入 download_run_disks 失败: %w", err)
		}
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO download_run_items (
			run_id, manifest_item_id, episode_id, bucket, minio_prefix,
			task_group, parent_dir, folder_name, assigned_disk_uuid, local_rel_path,
			status, file_count, expected_bytes, actual_bytes, retry_count, reassign_count, error_msg, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, it := range items {
		_, err = stmt.ExecContext(ctx,
			run.RunID, it.ManifestItemID, it.EpisodeID, it.Bucket, it.MinioPrefix,
			it.TaskGroup, it.ParentDir, it.FolderName, it.AssignedDiskUUID, it.LocalRelPath,
			it.Status, it.FileCount, it.ExpectedBytes, it.ActualBytes,
			it.RetryCount, it.ReassignCount, it.ErrorMsg, now,
		)
		if err != nil {
			return fmt.Errorf("插入 download_run_items 失败: %w", err)
		}
	}

	return tx.Commit()
}

// ListDownloadRuns 分页查询下载批次列表。
func (s *Store) ListDownloadRuns(ctx context.Context, page, pageSize int) (model.PageResult[model.DownloadRunSummary], error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize

	var total int64
	if err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM download_runs`).Scan(&total); err != nil {
		return model.PageResult[model.DownloadRunSummary]{}, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT r.run_id, r.manifest_id, COALESCE(m.name, ''), r.run_name, r.status,
			r.disconnect_wait_sec, r.total_items, r.completed_items, r.skipped_empty_items,
			r.failed_items, r.expected_bytes, r.downloaded_bytes, r.last_error,
			r.created_at, r.started_at, r.finished_at
		FROM download_runs r
		LEFT JOIN manifests m ON m.manifest_id = r.manifest_id
		ORDER BY r.created_at DESC
		LIMIT ? OFFSET ?
	`, pageSize, offset)
	if err != nil {
		return model.PageResult[model.DownloadRunSummary]{}, err
	}
	defer rows.Close()

	list := make([]model.DownloadRunSummary, 0)
	for rows.Next() {
		var r model.DownloadRunSummary
		if err := rows.Scan(
			&r.RunID, &r.ManifestID, &r.ManifestName, &r.RunName, &r.Status,
			&r.DisconnectWaitSec, &r.TotalItems, &r.CompletedItems, &r.SkippedEmptyItems,
			&r.FailedItems, &r.ExpectedBytes, &r.DownloadedBytes, &r.LastError,
			&r.CreatedAt, &r.StartedAt, &r.FinishedAt,
		); err != nil {
			return model.PageResult[model.DownloadRunSummary]{}, err
		}
		list = append(list, r)
	}
	return model.PageResult[model.DownloadRunSummary]{
		Items:    list,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, rows.Err()
}

// GetDownloadRunDetail 查询单个批次详情及绑定磁盘状态。
func (s *Store) GetDownloadRunDetail(ctx context.Context, runID string) (model.DownloadRunDetail, error) {
	var run model.DownloadRunSummary
	err := s.readDB.QueryRowContext(ctx, `
		SELECT r.run_id, r.manifest_id, COALESCE(m.name, ''), r.run_name, r.status,
			r.disconnect_wait_sec, r.total_items, r.completed_items, r.skipped_empty_items,
			r.failed_items, r.expected_bytes, r.downloaded_bytes, r.last_error,
			r.created_at, r.started_at, r.finished_at
		FROM download_runs r
		LEFT JOIN manifests m ON m.manifest_id = r.manifest_id
		WHERE r.run_id = ?
	`, runID).Scan(
		&run.RunID, &run.ManifestID, &run.ManifestName, &run.RunName, &run.Status,
		&run.DisconnectWaitSec, &run.TotalItems, &run.CompletedItems, &run.SkippedEmptyItems,
		&run.FailedItems, &run.ExpectedBytes, &run.DownloadedBytes, &run.LastError,
		&run.CreatedAt, &run.StartedAt, &run.FinishedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.DownloadRunDetail{}, fmt.Errorf("下载批次不存在: %s", runID)
	}
	if err != nil {
		return model.DownloadRunDetail{}, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT d.id, d.run_id, d.disk_uuid, COALESCE(rd.label, d.disk_uuid), d.mount_point,
			d.data_root, d.priority_order, d.runtime_state, d.assigned_items,
			d.completed_items, d.assigned_bytes, d.written_bytes
		FROM download_run_disks d
		LEFT JOIN registered_disks rd ON rd.disk_uuid = d.disk_uuid
		WHERE d.run_id = ?
		ORDER BY d.priority_order ASC
	`, runID)
	if err != nil {
		return model.DownloadRunDetail{}, err
	}
	defer rows.Close()

	disks := make([]model.DownloadRunDisk, 0)
	for rows.Next() {
		var d model.DownloadRunDisk
		if err := rows.Scan(
			&d.ID, &d.RunID, &d.DiskUUID, &d.Label, &d.MountPoint,
			&d.DataRoot, &d.PriorityOrder, &d.RuntimeState, &d.AssignedItems,
			&d.CompletedItems, &d.AssignedBytes, &d.WrittenBytes,
		); err != nil {
			return model.DownloadRunDetail{}, err
		}
		disks = append(disks, d)
	}
	return model.DownloadRunDetail{
		Run:   run,
		Disks: disks,
	}, rows.Err()
}

// ListDownloadRunItems 按条件分页查询下载批次明细。
func (s *Store) ListDownloadRunItems(ctx context.Context, filter model.DownloadItemFilter) (model.PageResult[model.DownloadRunItemView], error) {
	if filter.Page < 1 {
		filter.Page = 1
	}
	if filter.PageSize < 1 || filter.PageSize > 500 {
		filter.PageSize = 50
	}
	offset := (filter.Page - 1) * filter.PageSize

	conds := []string{"i.run_id = ?"}
	args := []any{filter.RunID}
	if st := strings.TrimSpace(filter.Status); st != "" {
		conds = append(conds, "i.status = ?")
		args = append(args, st)
	}
	if du := strings.TrimSpace(filter.DiskUUID); du != "" {
		conds = append(conds, "i.assigned_disk_uuid = ?")
		args = append(args, du)
	}
	if tg := strings.TrimSpace(filter.TaskGroup); tg != "" {
		conds = append(conds, "i.task_group = ?")
		args = append(args, tg)
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		conds = append(conds, "(i.episode_id LIKE ? OR i.folder_name LIKE ? OR i.local_rel_path LIKE ? OR i.minio_prefix LIKE ? OR i.error_msg LIKE ?)")
		like := "%" + kw + "%"
		args = append(args, like, like, like, like, like)
	}
	whereSQL := strings.Join(conds, " AND ")

	var total int64
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM download_run_items i WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return model.PageResult[model.DownloadRunItemView]{}, err
	}

	qArgs := append(args, filter.PageSize, offset)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT i.id, i.run_id, i.manifest_item_id, i.episode_id, i.bucket, i.minio_prefix,
			i.task_group, i.parent_dir, i.folder_name, COALESCE(mi.dataset_type, ''), COALESCE(mi.duration_sec, 0),
			COALESCE(mi.extra_meta_json, '{}'), i.assigned_disk_uuid,
			COALESCE(rd.label, i.assigned_disk_uuid), i.local_rel_path, i.status,
			i.file_count, i.expected_bytes, i.actual_bytes, i.retry_count,
			i.reassign_count, i.error_msg, i.updated_at
		FROM download_run_items i
		LEFT JOIN manifest_items mi ON mi.id = i.manifest_item_id
		LEFT JOIN registered_disks rd ON rd.disk_uuid = i.assigned_disk_uuid
		WHERE `+whereSQL+`
		ORDER BY i.id ASC
		LIMIT ? OFFSET ?
	`, qArgs...)
	if err != nil {
		return model.PageResult[model.DownloadRunItemView]{}, err
	}
	defer rows.Close()

	items := make([]model.DownloadRunItemView, 0)
	for rows.Next() {
		var it model.DownloadRunItemView
		if err := rows.Scan(
			&it.ID, &it.RunID, &it.ManifestItemID, &it.EpisodeID, &it.Bucket, &it.MinioPrefix,
			&it.TaskGroup, &it.ParentDir, &it.FolderName, &it.DatasetType, &it.DurationSec, &it.ExtraMetaJSON,
			&it.AssignedDiskUUID, &it.AssignedDiskLabel, &it.LocalRelPath, &it.Status,
			&it.FileCount, &it.ExpectedBytes, &it.ActualBytes, &it.RetryCount,
			&it.ReassignCount, &it.ErrorMsg, &it.UpdatedAt,
		); err != nil {
			return model.PageResult[model.DownloadRunItemView]{}, err
		}
		items = append(items, it)
	}
	return model.PageResult[model.DownloadRunItemView]{
		Items:    items,
		Total:    total,
		Page:     filter.Page,
		PageSize: filter.PageSize,
	}, rows.Err()
}

// GetRunnableItems 读取批次下待执行或中断恢复的明细列表。
func (s *Store) GetRunnableItems(ctx context.Context, runID string) ([]model.DownloadRunItemView, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT i.id, i.run_id, i.manifest_item_id, i.episode_id, i.bucket, i.minio_prefix,
			i.task_group, i.parent_dir, i.folder_name, COALESCE(mi.dataset_type, ''), COALESCE(mi.duration_sec, 0),
			COALESCE(mi.extra_meta_json, '{}'), i.assigned_disk_uuid,
			COALESCE(rd.label, i.assigned_disk_uuid), i.local_rel_path, i.status,
			i.file_count, i.expected_bytes, i.actual_bytes, i.retry_count,
			i.reassign_count, i.error_msg, i.updated_at
		FROM download_run_items i
		LEFT JOIN manifest_items mi ON mi.id = i.manifest_item_id
		LEFT JOIN registered_disks rd ON rd.disk_uuid = i.assigned_disk_uuid
		WHERE i.run_id = ? AND i.status IN ('PENDING', 'DOWNLOADING')
		ORDER BY i.id ASC
	`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]model.DownloadRunItemView, 0)
	for rows.Next() {
		var it model.DownloadRunItemView
		if err := rows.Scan(
			&it.ID, &it.RunID, &it.ManifestItemID, &it.EpisodeID, &it.Bucket, &it.MinioPrefix,
			&it.TaskGroup, &it.ParentDir, &it.FolderName, &it.DatasetType, &it.DurationSec, &it.ExtraMetaJSON,
			&it.AssignedDiskUUID, &it.AssignedDiskLabel, &it.LocalRelPath, &it.Status,
			&it.FileCount, &it.ExpectedBytes, &it.ActualBytes, &it.RetryCount,
			&it.ReassignCount, &it.ErrorMsg, &it.UpdatedAt,
		); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// UpdateDownloadRunItemStatus 更新单条 episode 的状态与落盘统计。
func (s *Store) UpdateDownloadRunItemStatus(
	ctx context.Context,
	itemID int64,
	status string,
	assignedDiskUUID string,
	localRelPath string,
	fileCount int,
	actualBytes int64,
	retryCount int,
	reassignCount int,
	errorMsg string,
) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE download_run_items
		SET status = ?, assigned_disk_uuid = ?, local_rel_path = ?, file_count = ?,
			actual_bytes = ?, retry_count = ?, reassign_count = ?, error_msg = ?, updated_at = ?
		WHERE id = ?
	`, status, assignedDiskUUID, localRelPath, fileCount, actualBytes, retryCount, reassignCount, errorMsg, nowRFC3339(), itemID)
	return err
}

// UpdateDownloadRunDiskState 更新批次内单盘运行状态与挂载路径。
func (s *Store) UpdateDownloadRunDiskState(ctx context.Context, runID, diskUUID, mountPoint, dataRoot, runtimeState string) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE download_run_disks
		SET mount_point = ?, data_root = ?, runtime_state = ?
		WHERE run_id = ? AND disk_uuid = ?
	`, mountPoint, dataRoot, runtimeState, runID, diskUUID)
	return err
}

// UpsertDownloadRunDisk 绑定新换入的 SSD 到当前下载批次。
func (s *Store) UpsertDownloadRunDisk(ctx context.Context, d model.DownloadRunDisk) error {
	_, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO download_run_disks (
			run_id, disk_uuid, mount_point, data_root, priority_order,
			runtime_state, assigned_items, completed_items, assigned_bytes, written_bytes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(run_id, disk_uuid) DO UPDATE SET
			mount_point   = excluded.mount_point,
			data_root     = excluded.data_root,
			runtime_state = excluded.runtime_state
	`, d.RunID, d.DiskUUID, d.MountPoint, d.DataRoot, d.PriorityOrder,
		d.RuntimeState, d.AssignedItems, d.CompletedItems, d.AssignedBytes, d.WrittenBytes)
	return err
}

type runAggregateStats struct {
	completed       int64
	skipped         int64
	failed          int64
	downloadedBytes int64
}

// queryAndSyncRunDisksTx 在事务内从明细表聚合批次计数并同步刷新 download_run_disks。
func queryAndSyncRunDisksTx(ctx context.Context, tx *sql.Tx, runID string) (runAggregateStats, error) {
	var agg runAggregateStats
	if err := tx.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'SKIPPED_EMPTY' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'FAILED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(actual_bytes), 0)
		FROM download_run_items
		WHERE run_id = ?
	`, runID).Scan(&agg.completed, &agg.skipped, &agg.failed, &agg.downloadedBytes); err != nil {
		return runAggregateStats{}, err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE download_run_disks
		SET
			assigned_items = (
				SELECT COUNT(1) FROM download_run_items i
				WHERE i.run_id = download_run_disks.run_id AND i.assigned_disk_uuid = download_run_disks.disk_uuid
			),
			completed_items = (
				SELECT COUNT(1) FROM download_run_items i
				WHERE i.run_id = download_run_disks.run_id AND i.assigned_disk_uuid = download_run_disks.disk_uuid
					AND i.status IN ('COMPLETED', 'SKIPPED_EMPTY')
			),
			assigned_bytes = (
				SELECT COALESCE(SUM(i.expected_bytes), 0) FROM download_run_items i
				WHERE i.run_id = download_run_disks.run_id AND i.assigned_disk_uuid = download_run_disks.disk_uuid
			),
			written_bytes = (
				SELECT COALESCE(SUM(i.actual_bytes), 0) FROM download_run_items i
				WHERE i.run_id = download_run_disks.run_id AND i.assigned_disk_uuid = download_run_disks.disk_uuid
			)
		WHERE run_id = ?
	`, runID); err != nil {
		return runAggregateStats{}, err
	}
	return agg, nil
}

// SyncDownloadRunStats 根据明细表聚合刷新批次与各绑定盘计数。
func (s *Store) SyncDownloadRunStats(ctx context.Context, runID, status, lastError string, finished bool) error {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	agg, err := queryAndSyncRunDisksTx(ctx, tx, runID)
	if err != nil {
		return err
	}

	finishedAt := ""
	if finished {
		finishedAt = nowRFC3339()
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE download_runs
		SET status = ?, completed_items = ?, skipped_empty_items = ?, failed_items = ?,
			downloaded_bytes = ?, last_error = ?,
			finished_at = CASE WHEN ? != '' THEN ? ELSE finished_at END
		WHERE run_id = ?
	`, status, agg.completed, agg.skipped, agg.failed, agg.downloadedBytes, lastError, finishedAt, finishedAt, runID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// RequeueFailedItems 将批次内全部 FAILED 项重置为 PENDING 以便重跑。
func (s *Store) RequeueFailedItems(ctx context.Context, runID string) (int64, error) {
	items, err := s.RequeueFailedItemsWithViews(ctx, runID)
	if err != nil {
		return 0, err
	}
	return int64(len(items)), nil
}

// RequeueFailedItemsWithViews 在单事务内将批次全部 FAILED 项重置为 PENDING 并返回重置后的明细视图。
func (s *Store) RequeueFailedItemsWithViews(ctx context.Context, runID string) ([]model.DownloadRunItemView, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT i.id, i.run_id, i.manifest_item_id, i.episode_id, i.bucket, i.minio_prefix,
			i.task_group, i.parent_dir, i.folder_name, COALESCE(mi.dataset_type, ''), COALESCE(mi.duration_sec, 0),
			COALESCE(mi.extra_meta_json, '{}'), i.assigned_disk_uuid,
			COALESCE(rd.label, i.assigned_disk_uuid), i.local_rel_path, i.status,
			i.file_count, i.expected_bytes, i.actual_bytes, i.retry_count,
			i.reassign_count, i.error_msg, i.updated_at
		FROM download_run_items i
		LEFT JOIN manifest_items mi ON mi.id = i.manifest_item_id
		LEFT JOIN registered_disks rd ON rd.disk_uuid = i.assigned_disk_uuid
		WHERE i.run_id = ? AND i.status = 'FAILED'
		ORDER BY i.id ASC
	`, runID)
	if err != nil {
		return nil, err
	}

	now := nowRFC3339()
	items := make([]model.DownloadRunItemView, 0)
	for rows.Next() {
		var it model.DownloadRunItemView
		if err := rows.Scan(
			&it.ID, &it.RunID, &it.ManifestItemID, &it.EpisodeID, &it.Bucket, &it.MinioPrefix,
			&it.TaskGroup, &it.ParentDir, &it.FolderName, &it.DatasetType, &it.DurationSec, &it.ExtraMetaJSON,
			&it.AssignedDiskUUID, &it.AssignedDiskLabel, &it.LocalRelPath, &it.Status,
			&it.FileCount, &it.ExpectedBytes, &it.ActualBytes, &it.RetryCount,
			&it.ReassignCount, &it.ErrorMsg, &it.UpdatedAt,
		); err != nil {
			_ = rows.Close()
			return nil, err
		}
		it.Status = model.ItemStatusPending
		it.ErrorMsg = ""
		it.RetryCount = 0
		it.UpdatedAt = now
		items = append(items, it)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return items, nil
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE download_run_items
		SET status = 'PENDING', error_msg = '', retry_count = 0, updated_at = ?
		WHERE run_id = ? AND status = 'FAILED'
	`, now, runID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

// ResetInterruptedRuns 进程重启后将异常残留的 RUNNING 批次转为 PAUSED，并从明细表重新聚合批次与各盘汇总统计。
func (s *Store) ResetInterruptedRuns(ctx context.Context) error {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// 先收集所有未终结或存在 DOWNLOADING 残留明细的批次 ID，避免重启后列表与进度停留在旧快照
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT run_id FROM (
			SELECT run_id FROM download_runs WHERE status IN ('RUNNING', 'PLANNING', 'PAUSED', 'PAUSED_WAIT_DISK')
			UNION
			SELECT run_id FROM download_run_items WHERE status = 'DOWNLOADING'
		)
	`)
	if err != nil {
		return err
	}
	affectedRuns := make([]string, 0)
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err != nil {
			_ = rows.Close()
			return err
		}
		affectedRuns = append(affectedRuns, rid)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE download_run_items
		SET status = 'PENDING', file_count = 0, actual_bytes = 0, updated_at = ?
		WHERE status = 'DOWNLOADING'
	`, nowRFC3339()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE download_runs
		SET status = 'PAUSED', last_error = '服务重启，已自动暂停等待人工恢复'
		WHERE status IN ('RUNNING', 'PLANNING')
	`); err != nil {
		return err
	}

	for _, rid := range affectedRuns {
		agg, err := queryAndSyncRunDisksTx(ctx, tx, rid)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE download_runs
			SET completed_items = ?, skipped_empty_items = ?, failed_items = ?, downloaded_bytes = ?
			WHERE run_id = ?
		`, agg.completed, agg.skipped, agg.failed, agg.downloadedBytes, rid); err != nil {
			return err
		}
	}

	return tx.Commit()
}
