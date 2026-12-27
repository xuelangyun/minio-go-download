package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"minio-downloader/internal/model"
)

const (
	deleteChunkSize = 10000
	insertBatchSize = 500
)

// RunItemReassignUpdate 批量改派条目时的更新参数（避免掉盘/换盘时逐条提交写事务）。
type RunItemReassignUpdate struct {
	ItemID           int64
	AssignedDiskUUID string
	ReassignCount    int
	ErrorMsg         string
}

const selectRunItemViewColumns = `
	SELECT i.id, i.run_id, i.manifest_item_id,
		COALESCE(mi.episode_id, ''), COALESCE(mi.bucket, ''), COALESCE(mi.minio_prefix, ''),
		COALESCE(mi.task_group, ''), COALESCE(mi.parent_dir, ''), COALESCE(mi.folder_name, ''),
		COALESCE(mi.dataset_type, ''), COALESCE(mi.duration_sec, 0), COALESCE(mi.extra_meta_json, '{}'),
		i.assigned_disk_uuid, COALESCE(rd.label, i.assigned_disk_uuid),
		COALESCE(mi.local_rel_path, ''), i.status,
		i.file_count, i.expected_bytes, i.actual_bytes, i.retry_count,
		i.reassign_count, i.error_msg, i.updated_at
	FROM download_run_items i
	LEFT JOIN manifest_items mi ON mi.id = i.manifest_item_id
	LEFT JOIN registered_disks rd ON rd.disk_uuid = i.assigned_disk_uuid
`

func scanRunItemView(rows *sql.Rows) (model.DownloadRunItemView, error) {
	var it model.DownloadRunItemView
	err := rows.Scan(
		&it.ID, &it.RunID, &it.ManifestItemID,
		&it.EpisodeID, &it.Bucket, &it.MinioPrefix,
		&it.TaskGroup, &it.ParentDir, &it.FolderName,
		&it.DatasetType, &it.DurationSec, &it.ExtraMetaJSON,
		&it.AssignedDiskUUID, &it.AssignedDiskLabel,
		&it.LocalRelPath, &it.Status,
		&it.FileCount, &it.ExpectedBytes, &it.ActualBytes, &it.RetryCount,
		&it.ReassignCount, &it.ErrorMsg, &it.UpdatedAt,
	)
	return it, err
}

// CreateDownloadRun 在单事务内写入下载批次、绑定磁盘快照与全部 episode 明细（500 行多值批量插入）。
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

	if err := insertRunAndDisksTx(ctx, tx, run, disks); err != nil {
		return err
	}

	// 多值批量 INSERT（每批 500 行），避免纯 Go 驱动逐行 Exec 开销
	for start := 0; start < len(items); start += insertBatchSize {
		end := start + insertBatchSize
		if end > len(items) {
			end = len(items)
		}
		batch := items[start:end]
		var sb strings.Builder
		sb.WriteString(`INSERT INTO download_run_items (
			run_id, manifest_item_id, assigned_disk_uuid, status,
			file_count, expected_bytes, actual_bytes, retry_count, reassign_count, error_msg, updated_at
		) VALUES `)
		args := make([]any, 0, len(batch)*11)
		for i, it := range batch {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString("(?,?,?,?,?,?,?,?,?,?,?)")
			args = append(args,
				run.RunID, it.ManifestItemID, it.AssignedDiskUUID, it.Status,
				it.FileCount, it.ExpectedBytes, it.ActualBytes,
				it.RetryCount, it.ReassignCount, it.ErrorMsg, now,
			)
		}
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return fmt.Errorf("批量插入 download_run_items 失败: %w", err)
		}
	}

	return tx.Commit()
}

// CreateDownloadRunFromPlan 基于按组规划结果，在 SQLite 引擎内部通过内存临时表与单条 INSERT ... SELECT
// 直接从 manifest_items 批量灌入 download_run_items，实现 15 万+ 明细秒级创建且零 Go 明细往返。
func (s *Store) CreateDownloadRunFromPlan(
	ctx context.Context,
	run model.DownloadRunSummary,
	disks []model.DownloadRunDisk,
	fullGroupDisk map[string]string,
	splitItemDisk map[int64]string,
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

	if err := insertRunAndDisksTx(ctx, tx, run, disks); err != nil {
		return err
	}

	// 1. 建立并清空会话级内存临时映射表（temp_store = MEMORY）
	tempSetup := []string{
		`CREATE TEMP TABLE IF NOT EXISTS _tmp_run_group_disk (task_group TEXT PRIMARY KEY, disk_uuid TEXT NOT NULL);`,
		`CREATE TEMP TABLE IF NOT EXISTS _tmp_run_item_disk (manifest_item_id INTEGER PRIMARY KEY, disk_uuid TEXT NOT NULL);`,
		`DELETE FROM _tmp_run_group_disk;`,
		`DELETE FROM _tmp_run_item_disk;`,
	}
	for _, stmt := range tempSetup {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("初始化临时分盘映射表失败: %w", err)
		}
	}

	// 2. 写入整组分配映射（通常仅几十行，如 67 组）
	if len(fullGroupDisk) > 0 {
		type grpPair struct {
			tg string
			du string
		}
		pairs := make([]grpPair, 0, len(fullGroupDisk))
		for tg, du := range fullGroupDisk {
			pairs = append(pairs, grpPair{tg: tg, du: du})
		}
		for start := 0; start < len(pairs); start += insertBatchSize {
			end := start + insertBatchSize
			if end > len(pairs) {
				end = len(pairs)
			}
			batch := pairs[start:end]
			var sb strings.Builder
			sb.WriteString(`INSERT INTO _tmp_run_group_disk (task_group, disk_uuid) VALUES `)
			args := make([]any, 0, len(batch)*2)
			for i, p := range batch {
				if i > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString("(?,?)")
				args = append(args, p.tg, p.du)
			}
			if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
				return fmt.Errorf("写入整组分盘映射失败: %w", err)
			}
		}
	}

	// 3. 写入被拆分组的单条明细映射（通常仅 0~数千行）
	if len(splitItemDisk) > 0 {
		type itemPair struct {
			id int64
			du string
		}
		pairs := make([]itemPair, 0, len(splitItemDisk))
		for id, du := range splitItemDisk {
			pairs = append(pairs, itemPair{id: id, du: du})
		}
		for start := 0; start < len(pairs); start += insertBatchSize {
			end := start + insertBatchSize
			if end > len(pairs) {
				end = len(pairs)
			}
			batch := pairs[start:end]
			var sb strings.Builder
			sb.WriteString(`INSERT INTO _tmp_run_item_disk (manifest_item_id, disk_uuid) VALUES `)
			args := make([]any, 0, len(batch)*2)
			for i, p := range batch {
				if i > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString("(?,?)")
				args = append(args, p.id, p.du)
			}
			if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
				return fmt.Errorf("写入拆组明细映射失败: %w", err)
			}
		}
	}

	// 4. SQLite 引擎内部单条 INSERT ... SELECT 直灌全量 download_run_items
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO download_run_items (
			run_id, manifest_item_id, assigned_disk_uuid, status,
			file_count, expected_bytes, actual_bytes, retry_count, reassign_count, error_msg, updated_at
		)
		SELECT
			?, mi.id,
			COALESCE(id_map.disk_uuid, grp_map.disk_uuid, ''),
			'PENDING',
			0,
			CASE WHEN mi.expected_size > 0 THEN mi.expected_size ELSE 0 END,
			0, 0, 0, '', ?
		FROM manifest_items mi
		LEFT JOIN _tmp_run_group_disk grp_map ON grp_map.task_group = mi.task_group
		LEFT JOIN _tmp_run_item_disk id_map ON id_map.manifest_item_id = mi.id
		WHERE mi.manifest_id = ?
		ORDER BY mi.id ASC
	`, run.RunID, now, run.ManifestID); err != nil {
		return fmt.Errorf("SQL 直灌 download_run_items 失败: %w", err)
	}

	_, _ = tx.ExecContext(ctx, `DELETE FROM _tmp_run_group_disk;`)
	_, _ = tx.ExecContext(ctx, `DELETE FROM _tmp_run_item_disk;`)

	return tx.Commit()
}

func insertRunAndDisksTx(ctx context.Context, tx *sql.Tx, run model.DownloadRunSummary, disks []model.DownloadRunDisk) error {
	_, err := tx.ExecContext(ctx, `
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
	return nil
}

// deleteRunItemsBatched 分批删除单个批次下的 download_run_items（每批 1 万行独立提交），
// 避免 15 万+ 行删除长时间锁住单写连接或导致 WAL 体积暴涨。
func (s *Store) deleteRunItemsBatched(ctx context.Context, runID string) error {
	for {
		tx, err := s.writeDB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		res, delErr := tx.ExecContext(ctx, `
			DELETE FROM download_run_items
			WHERE id IN (
				SELECT id FROM download_run_items WHERE run_id = ? LIMIT ?
			)
		`, runID, deleteChunkSize)
		if delErr != nil {
			_ = tx.Rollback()
			return fmt.Errorf("分批删除 download_run_items 失败: %w", delErr)
		}
		aff, _ := res.RowsAffected()
		if err := tx.Commit(); err != nil {
			return err
		}
		if aff < deleteChunkSize {
			break
		}
	}
	return nil
}

// isTerminalRunStatus 判断批次是否处于可删除的终态（已取消/已完成/部分失败）。
func isTerminalRunStatus(status string) bool {
	return status == model.RunStatusCancelled ||
		status == model.RunStatusCompleted ||
		status == model.RunStatusPartialFailed
}

// DeleteDownloadRun 分批删除已终结的下载批次（CANCELLED/COMPLETED/PARTIAL_FAILED）及其明细记录（不触碰盘上文件）。
func (s *Store) DeleteDownloadRun(ctx context.Context, runID string) error {
	var status string
	// 从单连接写池校验最新状态，确保刚 CancelRun/收尾提交后立即可见
	err := s.writeDB.QueryRowContext(ctx, `SELECT status FROM download_runs WHERE run_id = ?`, runID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("下载批次不存在: %s", runID)
	}
	if err != nil {
		return err
	}
	if !isTerminalRunStatus(status) {
		return fmt.Errorf("批次当前状态为 %s，请先取消或等待完成后再删除", status)
	}

	if err := s.deleteRunItemsBatched(ctx, runID); err != nil {
		return err
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := tx.QueryRowContext(ctx, `SELECT status FROM download_runs WHERE run_id = ?`, runID).Scan(&status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("下载批次不存在: %s", runID)
		}
		return err
	}
	if !isTerminalRunStatus(status) {
		return fmt.Errorf("批次当前状态为 %s，请先取消或等待完成后再删除", status)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM download_run_disks WHERE run_id = ?`, runID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM download_runs WHERE run_id = ?`, runID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	_, _ = s.writeDB.ExecContext(ctx, `PRAGMA incremental_vacuum(2000);`)
	return nil
}

// ListDownloadRuns 分页查询下载批次列表（可选过滤已取消批次防干扰）。
func (s *Store) ListDownloadRuns(ctx context.Context, page, pageSize int, excludeCancelled ...bool) (model.PageResult[model.DownloadRunSummary], error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize

	hideCancelled := len(excludeCancelled) > 0 && excludeCancelled[0]
	whereSQL := ""
	if hideCancelled {
		whereSQL = " WHERE r.status != 'CANCELLED' "
	}

	var total int64
	if err := s.readDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM download_runs r`+whereSQL).Scan(&total); err != nil {
		return model.PageResult[model.DownloadRunSummary]{}, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT r.run_id, r.manifest_id, COALESCE(m.name, ''), r.run_name, r.status,
			r.disconnect_wait_sec, r.total_items, r.completed_items, r.skipped_empty_items,
			r.failed_items, r.expected_bytes, r.downloaded_bytes, r.last_error,
			r.created_at, r.started_at, r.finished_at
		FROM download_runs r
		LEFT JOIN manifests m ON m.manifest_id = r.manifest_id
		`+whereSQL+`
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
		SELECT d.id, d.run_id, d.disk_uuid, COALESCE(rd.label, d.disk_uuid),
			CASE WHEN rd.mount_point IS NOT NULL AND rd.mount_point <> '' THEN rd.mount_point ELSE d.mount_point END,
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
	if err := rows.Err(); err != nil {
		return model.DownloadRunDetail{}, err
	}
	// 独立查询未分配 PENDING 条数与预估字节（命中 idx_run_items_dispatch 前缀索引），供前端精确核对总大小
	var unassignedItems, unassignedBytes int64
	_ = s.readDB.QueryRowContext(ctx, `
		SELECT COUNT(1), COALESCE(SUM(expected_bytes), 0)
		FROM download_run_items
		WHERE run_id = ? AND status = 'PENDING' AND assigned_disk_uuid = ''
	`, runID).Scan(&unassignedItems, &unassignedBytes)

	return model.DownloadRunDetail{
		Run:             run,
		Disks:           disks,
		UnassignedItems: unassignedItems,
		UnassignedBytes: unassignedBytes,
	}, nil
}

// ListDownloadRunItems 按条件分页查询下载批次明细（静态字段经 manifest_items 关联，常规筛选走索引计数）。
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
	needManifestJoinInCount := false

	if st := strings.TrimSpace(filter.Status); st != "" {
		conds = append(conds, "i.status = ?")
		args = append(args, st)
	}
	if du := strings.TrimSpace(filter.DiskUUID); du != "" {
		if du == "__UNASSIGNED__" {
			conds = append(conds, "i.assigned_disk_uuid = ''")
		} else {
			conds = append(conds, "i.assigned_disk_uuid = ?")
			args = append(args, du)
		}
	}
	if tg := strings.TrimSpace(filter.TaskGroup); tg != "" {
		needManifestJoinInCount = true
		conds = append(conds, "mi.task_group = ?")
		args = append(args, tg)
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		needManifestJoinInCount = true
		conds = append(conds, "(mi.episode_id LIKE ? OR mi.folder_name LIKE ? OR mi.local_rel_path LIKE ? OR mi.minio_prefix LIKE ? OR i.error_msg LIKE ?)")
		like := "%" + kw + "%"
		args = append(args, like, like, like, like, like)
	}
	whereSQL := strings.Join(conds, " AND ")

	countFrom := "FROM download_run_items i"
	if needManifestJoinInCount {
		countFrom = "FROM download_run_items i LEFT JOIN manifest_items mi ON mi.id = i.manifest_item_id"
	}
	var total int64
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) "+countFrom+" WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return model.PageResult[model.DownloadRunItemView]{}, err
	}

	qArgs := append(args, filter.PageSize, offset)
	rows, err := s.readDB.QueryContext(ctx, selectRunItemViewColumns+`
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
		it, err := scanRunItemView(rows)
		if err != nil {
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

// GetRunnableItems 读取批次下待执行或中断恢复的明细列表（兼容调用与测试）。
func (s *Store) GetRunnableItems(ctx context.Context, runID string) ([]model.DownloadRunItemView, error) {
	rows, err := s.readDB.QueryContext(ctx, selectRunItemViewColumns+`
		WHERE i.run_id = ? AND i.status IN ('PENDING', 'DOWNLOADING')
		ORDER BY i.id ASC
	`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]model.DownloadRunItemView, 0)
	for rows.Next() {
		it, err := scanRunItemView(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// ResetRunDownloadingToPending 启动/恢复单个批次前，将残留的 DOWNLOADING 明细快速重置为 PENDING。
func (s *Store) ResetRunDownloadingToPending(ctx context.Context, runID string) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE download_run_items
		SET status = 'PENDING', file_count = 0, actual_bytes = 0, updated_at = ?
		WHERE run_id = ? AND status = 'DOWNLOADING'
	`, nowRFC3339(), runID)
	return err
}

// DiskPendingStats 单盘待执行 PENDING 条目数与预估字节汇总。
type DiskPendingStats struct {
	Count         int64
	ExpectedBytes int64
}

// GetRunPendingStatsByDisk 统计批次下各磁盘（含空串未分配）当前待执行 PENDING 条目数与预估字节。
func (s *Store) GetRunPendingStatsByDisk(ctx context.Context, runID string) (map[string]DiskPendingStats, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT assigned_disk_uuid, COUNT(1), COALESCE(SUM(expected_bytes), 0)
		FROM download_run_items
		WHERE run_id = ? AND status = 'PENDING'
		GROUP BY assigned_disk_uuid
	`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string]DiskPendingStats)
	for rows.Next() {
		var du string
		var st DiskPendingStats
		if err := rows.Scan(&du, &st.Count, &st.ExpectedBytes); err != nil {
			return nil, err
		}
		res[du] = st
	}
	return res, rows.Err()
}

// GetRunActivePendingStatsByDisk 统计批次下各磁盘（含空串未分配）当前尚未落盘完成（PENDING + DOWNLOADING）的条目数与预估字节，
// 供动态改派时扣除已排队但尚未占满磁盘的预估体积，防止单盘容量超卖。
func (s *Store) GetRunActivePendingStatsByDisk(ctx context.Context, runID string) (map[string]DiskPendingStats, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT assigned_disk_uuid, COUNT(1), COALESCE(SUM(expected_bytes), 0)
		FROM download_run_items
		WHERE run_id = ? AND status IN ('PENDING', 'DOWNLOADING')
		GROUP BY assigned_disk_uuid
	`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string]DiskPendingStats)
	for rows.Next() {
		var du string
		var st DiskPendingStats
		if err := rows.Scan(&du, &st.Count, &st.ExpectedBytes); err != nil {
			return nil, err
		}
		res[du] = st
	}
	return res, rows.Err()
}

// GetRunPendingCountsByDisk 统计批次下各磁盘（含空串未分配）当前待执行 PENDING 条目数（走覆盖索引，避免全量加载明细）。
func (s *Store) GetRunPendingCountsByDisk(ctx context.Context, runID string) (map[string]int64, error) {
	stats, err := s.GetRunPendingStatsByDisk(ctx, runID)
	if err != nil {
		return nil, err
	}
	res := make(map[string]int64, len(stats))
	for du, st := range stats {
		res[du] = st.Count
	}
	return res, nil
}

// UnassignDiskPendingItems 将离线或未知磁盘名下的全部 PENDING 条目在 SQLite 内部一次性置为未分配（assigned_disk_uuid = ''）。
func (s *Store) UnassignDiskPendingItems(ctx context.Context, runID, diskUUID string) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, `
		UPDATE download_run_items
		SET assigned_disk_uuid = '', updated_at = ?
		WHERE run_id = ? AND status = 'PENDING' AND assigned_disk_uuid = ?
	`, nowRFC3339(), runID, diskUUID)
	if err != nil {
		return 0, err
	}
	aff, _ := res.RowsAffected()
	return aff, nil
}

// GetRunDiskTaskGroupStats 一次性聚合批次中各绑定磁盘承接的 task_group 分布（条数与预估总字节，按体量降序）。
// 仅由批次详情 HTTP 接口按需调用，不进入 500ms SSE 热路径。
func (s *Store) GetRunDiskTaskGroupStats(ctx context.Context, runID string) (map[string][]model.DiskTaskGroupStat, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT i.assigned_disk_uuid, mi.task_group, COUNT(1), COALESCE(SUM(i.expected_bytes), 0)
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.assigned_disk_uuid <> '' AND mi.task_group <> ''
		GROUP BY i.assigned_disk_uuid, mi.task_group
		ORDER BY i.assigned_disk_uuid ASC, SUM(i.expected_bytes) DESC, COUNT(1) DESC, mi.task_group ASC
	`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string][]model.DiskTaskGroupStat)
	for rows.Next() {
		var du string
		var st model.DiskTaskGroupStat
		if err := rows.Scan(&du, &st.TaskGroup, &st.ItemCount, &st.ExpectedBytes); err != nil {
			return nil, err
		}
		res[du] = append(res[du], st)
	}
	return res, rows.Err()
}

// GetRunTaskGroupsByDisk 返回批次中各绑定磁盘已承接的全部不重复 task_group（用于暂停/重启恢复时预热亲和集合）。
func (s *Store) GetRunTaskGroupsByDisk(ctx context.Context, runID string) (map[string][]string, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT DISTINCT i.assigned_disk_uuid, mi.task_group
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.assigned_disk_uuid <> '' AND mi.task_group <> ''
	`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string][]string)
	for rows.Next() {
		var du, tg string
		if err := rows.Scan(&du, &tg); err != nil {
			return nil, err
		}
		res[du] = append(res[du], tg)
	}
	return res, rows.Err()
}

// GetDiskCompletedCountsByTaskGroup 统计指定磁盘在本批次中各 task_group 已落盘（COMPLETED/SKIPPED_EMPTY）的条数，
// 供超卖整理时优先整组收回未开跑任务、尽量保住已下载进度的任务。
func (s *Store) GetDiskCompletedCountsByTaskGroup(ctx context.Context, runID, diskUUID string) (map[string]int64, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT mi.task_group, COUNT(1)
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.assigned_disk_uuid = ? AND i.status IN ('COMPLETED', 'SKIPPED_EMPTY')
		GROUP BY mi.task_group
	`, runID, diskUUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string]int64)
	for rows.Next() {
		var tg string
		var cnt int64
		if err := rows.Scan(&tg, &cnt); err != nil {
			return nil, err
		}
		res[tg] = cnt
	}
	return res, rows.Err()
}

// UnassignRunItemsByIDs 在单事务内将指定磁盘上仍处于 PENDING 的目标明细 ID 批量置为未分配（assigned_disk_uuid = ''），
// 严格过滤 status='PENDING' 且归属当前盘，绝不触碰已进入 DOWNLOADING 或 COMPLETED 的条目；
// 返回 SQLite 实际成功退回的明细 ID 列表，防止高并发窗口内刚完成的条目被误重分配覆盖。
func (s *Store) UnassignRunItemsByIDs(ctx context.Context, runID, diskUUID string, itemIDs []int64) ([]int64, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		UPDATE download_run_items
		SET assigned_disk_uuid = '', updated_at = ?
		WHERE id = ? AND run_id = ? AND status = 'PENDING' AND assigned_disk_uuid = ?
	`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()

	now := nowRFC3339()
	unassigned := make([]int64, 0, len(itemIDs))
	for _, id := range itemIDs {
		res, execErr := stmt.ExecContext(ctx, now, id, runID, diskUUID)
		if execErr != nil {
			return nil, execErr
		}
		if aff, _ := res.RowsAffected(); aff > 0 {
			unassigned = append(unassigned, id)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return unassigned, nil
}

// UnassignDiskPendingItemsAfter 将指定磁盘在 SQLite 中主键大于 afterID 的 PENDING 条目一次性置为未分配（assigned_disk_uuid = ''），
// 用于超配盘尾部队列无损修剪重平衡，绝不触碰已完成或正在下载的条目。
func (s *Store) UnassignDiskPendingItemsAfter(ctx context.Context, runID, diskUUID string, afterID int64) (int64, error) {
	res, err := s.writeDB.ExecContext(ctx, `
		UPDATE download_run_items
		SET assigned_disk_uuid = '', updated_at = ?
		WHERE run_id = ? AND status = 'PENDING' AND assigned_disk_uuid = ? AND id > ?
	`, nowRFC3339(), runID, diskUUID, afterID)
	if err != nil {
		return 0, err
	}
	aff, _ := res.RowsAffected()
	return aff, nil
}

// FetchDiskPendingItemsPage 按主键游标（id > afterID）分页拉取指定磁盘的下一批 PENDING 明细（走 idx_run_items_dispatch 覆盖索引）。
func (s *Store) FetchDiskPendingItemsPage(
	ctx context.Context,
	runID, diskUUID string,
	afterID int64,
	limit int,
) ([]model.DownloadRunItemView, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := s.readDB.QueryContext(ctx, selectRunItemViewColumns+`
		WHERE i.run_id = ? AND i.status = 'PENDING' AND i.assigned_disk_uuid = ? AND i.id > ?
		ORDER BY i.id ASC
		LIMIT ?
	`, runID, diskUUID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]model.DownloadRunItemView, 0, minInt(limit, 256))
	for rows.Next() {
		it, err := scanRunItemView(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// DiskRunItemStatusSummary 单盘在指定批次内按状态分组的明细统计汇总。
type DiskRunItemStatusSummary struct {
	Pending        int64
	Downloading    int64
	Completed      int64
	SkippedEmpty   int64
	Failed         int64
	CompletedBytes int64
}

// GetDiskRunItemStatusSummary 汇总指定批次中某块磁盘各状态的条目数与已完成字节数（用于移出前预览核对）。
func (s *Store) GetDiskRunItemStatusSummary(ctx context.Context, runID, diskUUID string) (DiskRunItemStatusSummary, error) {
	var sum DiskRunItemStatusSummary
	err := s.readDB.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN status = 'PENDING' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'DOWNLOADING' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'SKIPPED_EMPTY' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'FAILED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'COMPLETED' THEN actual_bytes ELSE 0 END), 0)
		FROM download_run_items
		WHERE run_id = ? AND assigned_disk_uuid = ?
	`, runID, diskUUID).Scan(
		&sum.Pending, &sum.Downloading, &sum.Completed,
		&sum.SkippedEmpty, &sum.Failed, &sum.CompletedBytes,
	)
	return sum, err
}

// ListOtherRunCompletedRelPaths 返回同一磁盘上其他未取消批次已落盘（COMPLETED）引用的相对目录集合，
// 用于物理删除单盘本批次已完成数据时避免误删同盘其他批次共享的同名目录。
func (s *Store) ListOtherRunCompletedRelPaths(ctx context.Context, excludeRunID, diskUUID string) (map[string]struct{}, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT DISTINCT mi.local_rel_path
		FROM download_run_items i
		JOIN download_runs r ON r.run_id = i.run_id
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.assigned_disk_uuid = ?
			AND i.run_id <> ?
			AND i.status = 'COMPLETED'
			AND r.status <> 'CANCELLED'
			AND mi.local_rel_path <> ''
	`, diskUUID, excludeRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string]struct{})
	for rows.Next() {
		var rel string
		if err := rows.Scan(&rel); err != nil {
			return nil, err
		}
		if rel != "" {
			res[rel] = struct{}{}
		}
	}
	return res, rows.Err()
}

// FetchDiskNonPendingItemsPage 按主键游标分页读取指定磁盘上的非 PENDING 历史条目（COMPLETED / SKIPPED_EMPTY / FAILED），
// 供移出磁盘并清除已完成数据时逐条物理删除并重置改派。
func (s *Store) FetchDiskNonPendingItemsPage(
	ctx context.Context,
	runID, diskUUID string,
	afterID int64,
	limit int,
) ([]model.DownloadRunItemView, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := s.readDB.QueryContext(ctx, selectRunItemViewColumns+`
		WHERE i.run_id = ? AND i.assigned_disk_uuid = ? AND i.status IN ('COMPLETED', 'SKIPPED_EMPTY', 'FAILED') AND i.id > ?
		ORDER BY i.id ASC
		LIMIT ?
	`, runID, diskUUID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]model.DownloadRunItemView, 0, minInt(limit, 256))
	for rows.Next() {
		it, err := scanRunItemView(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// FetchDiskCompletedItemsPage 按主键游标（id > afterID）分页拉取指定磁盘的 COMPLETED 明细（走 idx_run_items_dispatch 覆盖索引），
// 供单盘完成、FULL 满盘或批次收尾时一次性原子导出随盘交付清单 manifest_<run_id>.csv。
func (s *Store) FetchDiskCompletedItemsPage(
	ctx context.Context,
	runID, diskUUID string,
	afterID int64,
	limit int,
) ([]model.DownloadRunItemView, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := s.readDB.QueryContext(ctx, selectRunItemViewColumns+`
		WHERE i.run_id = ? AND i.status = 'COMPLETED' AND i.assigned_disk_uuid = ? AND i.id > ?
		ORDER BY i.id ASC
		LIMIT ?
	`, runID, diskUUID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]model.DownloadRunItemView, 0, minInt(limit, 256))
	for rows.Next() {
		it, err := scanRunItemView(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// FetchDiskPendingItemsAfter 读取指定磁盘尚未分页载入内存的剩余全部 PENDING 明细（仅在掉盘/满盘切盘时调用）。
func (s *Store) FetchDiskPendingItemsAfter(
	ctx context.Context,
	runID, diskUUID string,
	afterID int64,
) ([]model.DownloadRunItemView, error) {
	rows, err := s.readDB.QueryContext(ctx, selectRunItemViewColumns+`
		WHERE i.run_id = ? AND i.status = 'PENDING' AND i.assigned_disk_uuid = ? AND i.id > ?
		ORDER BY i.id ASC
	`, runID, diskUUID, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]model.DownloadRunItemView, 0)
	for rows.Next() {
		it, err := scanRunItemView(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// FetchUnassignedPendingItemsPage 按游标分页读取未分配（assigned_disk_uuid = ''）的 PENDING 明细。
func (s *Store) FetchUnassignedPendingItemsPage(
	ctx context.Context,
	runID string,
	afterID int64,
	limit int,
) ([]model.DownloadRunItemView, error) {
	return s.FetchDiskPendingItemsPage(ctx, runID, "", afterID, limit)
}

// BatchReassignRunItems 在单事务内批量更新改派后的磁盘归属与改派次数，避免掉盘改派数万条时逐条提交。
func (s *Store) BatchReassignRunItems(ctx context.Context, updates []RunItemReassignUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		UPDATE download_run_items
		SET status = 'PENDING', assigned_disk_uuid = ?, file_count = 0, actual_bytes = 0,
			retry_count = 0, reassign_count = ?, error_msg = ?, updated_at = ?
		WHERE id = ?
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	now := nowRFC3339()
	for _, u := range updates {
		if _, err := stmt.ExecContext(ctx, u.AssignedDiskUUID, u.ReassignCount, u.ErrorMsg, now, u.ItemID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdateDownloadRunItemStatus 更新单条 episode 的执行状态与落盘统计。
func (s *Store) UpdateDownloadRunItemStatus(
	ctx context.Context,
	itemID int64,
	status string,
	assignedDiskUUID string,
	_ string,
	fileCount int,
	actualBytes int64,
	retryCount int,
	reassignCount int,
	errorMsg string,
) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE download_run_items
		SET status = ?, assigned_disk_uuid = ?, file_count = ?,
			actual_bytes = ?, retry_count = ?, reassign_count = ?, error_msg = ?, updated_at = ?
		WHERE id = ?
	`, status, assignedDiskUUID, fileCount, actualBytes, retryCount, reassignCount, errorMsg, nowRFC3339(), itemID)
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

// UpsertDownloadRunDisk 绑定新换入的磁盘到当前下载批次。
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

// DeleteDownloadRunDiskIfEmpty 当指定磁盘在本批次明细表中无任何归属记录（已完成/空跳过/失败/排队均为 0）时，
// 从 download_run_disks 移除该绑定记录并返回 true；存在历史记录时保留台账并返回 false。
func (s *Store) DeleteDownloadRunDiskIfEmpty(ctx context.Context, runID, diskUUID string) (bool, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var cnt int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM download_run_items
		WHERE run_id = ? AND assigned_disk_uuid = ?
	`, runID, diskUUID).Scan(&cnt); err != nil {
		return false, err
	}
	if cnt > 0 {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, `
		DELETE FROM download_run_disks
		WHERE run_id = ? AND disk_uuid = ?
	`, runID, diskUUID)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	aff, _ := res.RowsAffected()
	return aff > 0, nil
}

type runAggregateStats struct {
	completed       int64
	skipped         int64
	failed          int64
	downloadedBytes int64
}

type diskAggregateRow struct {
	assignedItems  int64
	completedItems int64
	assignedBytes  int64
	writtenBytes   int64
}

// runStatsSnapshot 单次覆盖索引扫描得到的批次及各绑定盘聚合统计快照。
type runStatsSnapshot struct {
	agg     runAggregateStats           // 全批次汇总计数与已落盘字节
	perDisk map[string]diskAggregateRow // 各已分配磁盘汇总计数与字节
}

// queryRunStatsSnapshot 使用覆盖索引单次 GROUP BY 计算批次与各盘统计，避免事务内长时间持有写锁。
func queryRunStatsSnapshot(ctx context.Context, db *sql.DB, runID string) (runStatsSnapshot, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT
			assigned_disk_uuid,
			status,
			COUNT(1),
			COALESCE(SUM(expected_bytes), 0),
			COALESCE(SUM(actual_bytes), 0)
		FROM download_run_items
		WHERE run_id = ?
		GROUP BY assigned_disk_uuid, status
	`, runID)
	if err != nil {
		return runStatsSnapshot{}, err
	}
	defer func() { _ = rows.Close() }()

	snap := runStatsSnapshot{
		perDisk: make(map[string]diskAggregateRow),
	}
	for rows.Next() {
		var du, status string
		var cnt, expBytes, actBytes int64
		if err := rows.Scan(&du, &status, &cnt, &expBytes, &actBytes); err != nil {
			return runStatsSnapshot{}, err
		}
		var comp, skip, fail int64
		switch status {
		case model.ItemStatusCompleted:
			comp = cnt
		case model.ItemStatusSkippedEmpty:
			skip = cnt
		case model.ItemStatusFailed:
			fail = cnt
		}
		snap.agg.completed += comp
		snap.agg.skipped += skip
		snap.agg.failed += fail
		snap.agg.downloadedBytes += actBytes
		if du != "" {
			cur := snap.perDisk[du]
			cur.assignedItems += cnt
			cur.completedItems += comp + skip
			cur.assignedBytes += expBytes
			cur.writtenBytes += actBytes
			snap.perDisk[du] = cur
		}
	}
	if err := rows.Err(); err != nil {
		return runStatsSnapshot{}, err
	}
	return snap, nil
}

// applyRunDiskStatsTx 将已聚合的各盘统计写回 download_run_disks（事务内仅更新少量盘记录）。
func applyRunDiskStatsTx(ctx context.Context, tx *sql.Tx, runID string, snap runStatsSnapshot) error {
	// 先清零未命中任何明细的绑定盘统计，再逐盘更新有效计数
	if _, err := tx.ExecContext(ctx, `
		UPDATE download_run_disks
		SET assigned_items = 0, completed_items = 0, assigned_bytes = 0, written_bytes = 0
		WHERE run_id = ?
	`, runID); err != nil {
		return err
	}
	for du, ds := range snap.perDisk {
		if _, err := tx.ExecContext(ctx, `
			UPDATE download_run_disks
			SET assigned_items = ?, completed_items = ?, assigned_bytes = ?, written_bytes = ?
			WHERE run_id = ? AND disk_uuid = ?
		`, ds.assignedItems, ds.completedItems, ds.assignedBytes, ds.writtenBytes, runID, du); err != nil {
			return err
		}
	}
	return nil
}

// queryAndSyncRunDisksTx 在事务内以覆盖索引单次 GROUP BY 扫描完成批次总计与各盘统计，避免多盘 4N 次相关子查询全扫。
func queryAndSyncRunDisksTx(ctx context.Context, tx *sql.Tx, runID string) (runAggregateStats, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT
			assigned_disk_uuid,
			status,
			COUNT(1),
			COALESCE(SUM(expected_bytes), 0),
			COALESCE(SUM(actual_bytes), 0)
		FROM download_run_items
		WHERE run_id = ?
		GROUP BY assigned_disk_uuid, status
	`, runID)
	if err != nil {
		return runAggregateStats{}, err
	}

	snap := runStatsSnapshot{
		perDisk: make(map[string]diskAggregateRow),
	}
	for rows.Next() {
		var du, status string
		var cnt, expBytes, actBytes int64
		if err := rows.Scan(&du, &status, &cnt, &expBytes, &actBytes); err != nil {
			_ = rows.Close()
			return runAggregateStats{}, err
		}
		var comp, skip, fail int64
		switch status {
		case model.ItemStatusCompleted:
			comp = cnt
		case model.ItemStatusSkippedEmpty:
			skip = cnt
		case model.ItemStatusFailed:
			fail = cnt
		}
		snap.agg.completed += comp
		snap.agg.skipped += skip
		snap.agg.failed += fail
		snap.agg.downloadedBytes += actBytes
		if du != "" {
			cur := snap.perDisk[du]
			cur.assignedItems += cnt
			cur.completedItems += comp + skip
			cur.assignedBytes += expBytes
			cur.writtenBytes += actBytes
			snap.perDisk[du] = cur
		}
	}
	if err := rows.Close(); err != nil {
		return runAggregateStats{}, err
	}
	if err := rows.Err(); err != nil {
		return runAggregateStats{}, err
	}
	if err := applyRunDiskStatsTx(ctx, tx, runID, snap); err != nil {
		return runAggregateStats{}, err
	}
	return snap.agg, nil
}

// SyncDownloadRunStats 根据明细表覆盖索引在只读连接聚合后，以极短写事务刷新批次与各绑定盘计数。
func (s *Store) SyncDownloadRunStats(ctx context.Context, runID, status, lastError string, finished bool) error {
	queryDB := s.readDB
	if queryDB == nil {
		queryDB = s.writeDB
	}
	snap, err := queryRunStatsSnapshot(ctx, queryDB, runID)
	if err != nil {
		return err
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := applyRunDiskStatsTx(ctx, tx, runID, snap); err != nil {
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
	`, status, snap.agg.completed, snap.agg.skipped, snap.agg.failed, snap.agg.downloadedBytes, lastError, finishedAt, finishedAt, runID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// RunAggregatedCounts 批次明细表实时聚合状态计数（利用 idx_run_items_disk_stats 覆盖索引）。
type RunAggregatedCounts struct {
	Pending         int64 // 排队中条数
	Downloading     int64 // 下载中条数
	Completed       int64 // 已完成条数
	Skipped         int64 // 空目录跳过条数
	Failed          int64 // 失败条数
	DownloadedBytes int64 // 累计已落盘字节数
}

// GetRunAggregatedCounts 基于明细表覆盖索引实时聚合批次各状态条数与已写字节，避免读取滞后的 download_runs 缓存列。
func (s *Store) GetRunAggregatedCounts(ctx context.Context, runID string) (RunAggregatedCounts, error) {
	queryDB := s.readDB
	if queryDB == nil {
		queryDB = s.writeDB
	}
	rows, err := queryDB.QueryContext(ctx, `
		SELECT status, COUNT(1), COALESCE(SUM(actual_bytes), 0)
		FROM download_run_items
		WHERE run_id = ?
		GROUP BY status
	`, runID)
	if err != nil {
		return RunAggregatedCounts{}, err
	}
	defer func() { _ = rows.Close() }()

	var out RunAggregatedCounts
	for rows.Next() {
		var status string
		var cnt, actBytes int64
		if err := rows.Scan(&status, &cnt, &actBytes); err != nil {
			return RunAggregatedCounts{}, err
		}
		out.DownloadedBytes += actBytes
		switch status {
		case model.ItemStatusPending:
			out.Pending += cnt
		case model.ItemStatusDownloading:
			out.Downloading += cnt
		case model.ItemStatusCompleted:
			out.Completed += cnt
		case model.ItemStatusSkippedEmpty:
			out.Skipped += cnt
		case model.ItemStatusFailed:
			out.Failed += cnt
		}
	}
	return out, rows.Err()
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

	rows, err := tx.QueryContext(ctx, selectRunItemViewColumns+`
		WHERE i.run_id = ? AND i.status = 'FAILED'
		ORDER BY i.id ASC
	`, runID)
	if err != nil {
		return nil, err
	}

	now := nowRFC3339()
	items := make([]model.DownloadRunItemView, 0)
	for rows.Next() {
		it, err := scanRunItemView(rows)
		if err != nil {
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
	// 同事务清零批次汇总失败计数，防止重试恢复时内存计数器读到旧 failed_items 导致完成后仍误报失败
	if _, err := tx.ExecContext(ctx, `
		UPDATE download_runs
		SET failed_items = 0,
			last_error = CASE WHEN status = 'PARTIAL_FAILED' THEN '' ELSE last_error END
		WHERE run_id = ?
	`, runID); err != nil {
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

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
