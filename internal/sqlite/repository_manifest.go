package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"minio-downloader/internal/model"
)

// CreateManifestWithItems 在单事务内固化清单快照与全部明细（自动去重）。
func (s *Store) CreateManifestWithItems(ctx context.Context, summary model.ManifestSummary, items []model.ManifestItem) (model.ManifestSummary, error) {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return model.ManifestSummary{}, err
	}
	defer func() {
		_ = tx.Rollback()
	}()

	now := nowRFC3339()
	if summary.CreatedAt == "" {
		summary.CreatedAt = now
	}
	summary.UpdatedAt = now

	_, err = tx.ExecContext(ctx, `
		INSERT INTO manifests (
			manifest_id, name, description, source_sql, quota_json, dataset_type,
			total_items, total_groups, total_expected_size, total_duration_sec,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, summary.ManifestID, summary.Name, summary.Description, summary.SourceSQL,
		summary.QuotaJSON, summary.DatasetType, 0, 0, 0, 0, summary.CreatedAt, summary.UpdatedAt)
	if err != nil {
		return model.ManifestSummary{}, fmt.Errorf("插入清单主表失败: %w", err)
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT OR IGNORE INTO manifest_items (
			manifest_id, episode_id, bucket, minio_prefix, task_group,
			parent_dir, folder_name, local_rel_path,
			expected_size, duration_sec, dataset_type, extra_meta_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return model.ManifestSummary{}, err
	}
	defer stmt.Close()

	groupSet := make(map[string]struct{})
	var inserted int64
	var skipped int64
	var totalBytes int64
	var totalDuration float64

	for _, item := range items {
		extra := item.ExtraMetaJSON
		if strings.TrimSpace(extra) == "" {
			extra = "{}"
		}
		res, err := stmt.ExecContext(ctx,
			summary.ManifestID, item.EpisodeID, item.Bucket, item.MinioPrefix,
			item.TaskGroup, item.ParentDir, item.FolderName, item.LocalRelPath,
			item.ExpectedSize, item.DurationSec, item.DatasetType, extra,
		)
		if err != nil {
			return model.ManifestSummary{}, fmt.Errorf("插入清单明细失败: %w", err)
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			skipped++
			continue
		}
		inserted++
		totalBytes += item.ExpectedSize
		totalDuration += item.DurationSec
		groupSet[item.TaskGroup] = struct{}{}
	}

	summary.TotalItems = inserted
	summary.TotalGroups = int64(len(groupSet))
	summary.TotalExpectedSize = totalBytes
	summary.TotalDurationSec = totalDuration
	summary.DuplicateSkipped = skipped

	_, err = tx.ExecContext(ctx, `
		UPDATE manifests
		SET total_items = ?, total_groups = ?, total_expected_size = ?, total_duration_sec = ?, updated_at = ?
		WHERE manifest_id = ?
	`, summary.TotalItems, summary.TotalGroups, summary.TotalExpectedSize, summary.TotalDurationSec, now, summary.ManifestID)
	if err != nil {
		return model.ManifestSummary{}, err
	}

	if err := tx.Commit(); err != nil {
		return model.ManifestSummary{}, err
	}
	return summary, nil
}

// ListManifests 分页查询数据集清单摘要（包含关联历史批次数）。
func (s *Store) ListManifests(ctx context.Context, page, pageSize int, keyword string) (model.PageResult[model.ManifestSummary], error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize
	kw := strings.TrimSpace(keyword)

	whereClause := ""
	args := make([]any, 0, 4)
	if kw != "" {
		whereClause = "WHERE m.name LIKE ? OR m.description LIKE ? OR m.dataset_type LIKE ?"
		like := "%" + kw + "%"
		args = append(args, like, like, like)
	}

	var total int64
	countSQL := "SELECT COUNT(1) FROM manifests m " + whereClause
	if err := s.readDB.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
		return model.PageResult[model.ManifestSummary]{}, err
	}

	querySQL := `
		SELECT m.manifest_id, m.name, m.description, m.source_sql, m.quota_json, m.dataset_type,
			m.total_items, m.total_groups, m.total_expected_size, m.total_duration_sec,
			(SELECT COUNT(1) FROM download_runs r WHERE r.manifest_id = m.manifest_id) AS run_count,
			m.created_at, m.updated_at
		FROM manifests m ` + whereClause + `
		ORDER BY m.created_at DESC
		LIMIT ? OFFSET ?
	`
	qArgs := append(args, pageSize, offset)
	rows, err := s.readDB.QueryContext(ctx, querySQL, qArgs...)
	if err != nil {
		return model.PageResult[model.ManifestSummary]{}, err
	}
	defer rows.Close()

	list := make([]model.ManifestSummary, 0)
	for rows.Next() {
		var m model.ManifestSummary
		if err := rows.Scan(
			&m.ManifestID, &m.Name, &m.Description, &m.SourceSQL, &m.QuotaJSON, &m.DatasetType,
			&m.TotalItems, &m.TotalGroups, &m.TotalExpectedSize, &m.TotalDurationSec,
			&m.RunCount, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			return model.PageResult[model.ManifestSummary]{}, err
		}
		list = append(list, m)
	}
	return model.PageResult[model.ManifestSummary]{
		Items:    list,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, rows.Err()
}

// GetManifestDetail 获取单个清单详情及 task_group 分布汇总。
func (s *Store) GetManifestDetail(ctx context.Context, manifestID string) (model.ManifestDetail, error) {
	var detail model.ManifestDetail
	err := s.readDB.QueryRowContext(ctx, `
		SELECT m.manifest_id, m.name, m.description, m.source_sql, m.quota_json, m.dataset_type,
			m.total_items, m.total_groups, m.total_expected_size, m.total_duration_sec,
			(SELECT COUNT(1) FROM download_runs r WHERE r.manifest_id = m.manifest_id) AS run_count,
			m.created_at, m.updated_at
		FROM manifests m
		WHERE m.manifest_id = ?
	`, manifestID).Scan(
		&detail.ManifestID, &detail.Name, &detail.Description, &detail.SourceSQL, &detail.QuotaJSON,
		&detail.DatasetType, &detail.TotalItems, &detail.TotalGroups, &detail.TotalExpectedSize,
		&detail.TotalDurationSec, &detail.RunCount, &detail.CreatedAt, &detail.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.ManifestDetail{}, fmt.Errorf("清单不存在: %s", manifestID)
	}
	if err != nil {
		return model.ManifestDetail{}, err
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT task_group, COUNT(1) AS cnt, COALESCE(SUM(expected_size), 0), COALESCE(SUM(duration_sec), 0)
		FROM manifest_items
		WHERE manifest_id = ?
		GROUP BY task_group
		ORDER BY COALESCE(SUM(expected_size), 0) DESC, task_group ASC
	`, manifestID)
	if err != nil {
		return model.ManifestDetail{}, err
	}
	defer rows.Close()

	groups := make([]model.ManifestGroupStat, 0)
	for rows.Next() {
		var g model.ManifestGroupStat
		if err := rows.Scan(&g.TaskGroup, &g.ItemCount, &g.ExpectedBytes, &g.DurationSec); err != nil {
			return model.ManifestDetail{}, err
		}
		groups = append(groups, g)
	}
	detail.Groups = groups
	return detail, rows.Err()
}

// ListManifestItems 分页查询清单明细，支持按 task_group 与关键字过滤。
func (s *Store) ListManifestItems(ctx context.Context, manifestID, taskGroup, keyword string, page, pageSize int) (model.PageResult[model.ManifestItem], error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 500 {
		pageSize = 50
	}
	offset := (page - 1) * pageSize

	conds := []string{"manifest_id = ?"}
	args := []any{manifestID}
	if tg := strings.TrimSpace(taskGroup); tg != "" {
		conds = append(conds, "task_group = ?")
		args = append(args, tg)
	}
	if kw := strings.TrimSpace(keyword); kw != "" {
		conds = append(conds, "(episode_id LIKE ? OR folder_name LIKE ? OR local_rel_path LIKE ? OR minio_prefix LIKE ? OR task_group LIKE ?)")
		like := "%" + kw + "%"
		args = append(args, like, like, like, like, like)
	}
	whereSQL := strings.Join(conds, " AND ")

	var total int64
	if err := s.readDB.QueryRowContext(ctx, "SELECT COUNT(1) FROM manifest_items WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return model.PageResult[model.ManifestItem]{}, err
	}

	qArgs := append(args, pageSize, offset)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT id, manifest_id, episode_id, bucket, minio_prefix, task_group,
			parent_dir, folder_name, local_rel_path,
			expected_size, duration_sec, dataset_type, extra_meta_json
		FROM manifest_items
		WHERE `+whereSQL+`
		ORDER BY id ASC
		LIMIT ? OFFSET ?
	`, qArgs...)
	if err != nil {
		return model.PageResult[model.ManifestItem]{}, err
	}
	defer rows.Close()

	items := make([]model.ManifestItem, 0)
	for rows.Next() {
		var it model.ManifestItem
		if err := rows.Scan(
			&it.ID, &it.ManifestID, &it.EpisodeID, &it.Bucket, &it.MinioPrefix,
			&it.TaskGroup, &it.ParentDir, &it.FolderName, &it.LocalRelPath,
			&it.ExpectedSize, &it.DurationSec, &it.DatasetType, &it.ExtraMetaJSON,
		); err != nil {
			return model.PageResult[model.ManifestItem]{}, err
		}
		items = append(items, it)
	}
	return model.PageResult[model.ManifestItem]{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, rows.Err()
}

// GetAllManifestItems 读取清单内全部明细（供分盘规划器与创建下载批次使用）。
func (s *Store) GetAllManifestItems(ctx context.Context, manifestID string) ([]model.ManifestItem, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT id, manifest_id, episode_id, bucket, minio_prefix, task_group,
			parent_dir, folder_name, local_rel_path,
			expected_size, duration_sec, dataset_type, extra_meta_json
		FROM manifest_items
		WHERE manifest_id = ?
		ORDER BY id ASC
	`, manifestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]model.ManifestItem, 0)
	for rows.Next() {
		var it model.ManifestItem
		if err := rows.Scan(
			&it.ID, &it.ManifestID, &it.EpisodeID, &it.Bucket, &it.MinioPrefix,
			&it.TaskGroup, &it.ParentDir, &it.FolderName, &it.LocalRelPath,
			&it.ExpectedSize, &it.DurationSec, &it.DatasetType, &it.ExtraMetaJSON,
		); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// UpdateManifest 修改清单名称和描述。
func (s *Store) UpdateManifest(ctx context.Context, manifestID string, req model.UpdateManifestRequest) (model.ManifestSummary, error) {
	now := nowRFC3339()
	res, err := s.writeDB.ExecContext(ctx, `
		UPDATE manifests SET name = ?, description = ?, updated_at = ?
		WHERE manifest_id = ?
	`, strings.TrimSpace(req.Name), strings.TrimSpace(req.Description), now, manifestID)
	if err != nil {
		return model.ManifestSummary{}, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return model.ManifestSummary{}, fmt.Errorf("清单不存在: %s", manifestID)
	}
	detail, err := s.GetManifestDetail(ctx, manifestID)
	if err != nil {
		return model.ManifestSummary{}, err
	}
	return detail.ManifestSummary, nil
}

// DeleteManifest 在单写事务内原子校验并删除清单及其已终结历史批次与明细（若存在未结束或已暂停批次则拒绝）。
func (s *Store) DeleteManifest(ctx context.Context, manifestID string) error {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM manifests WHERE manifest_id = ?`, manifestID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return fmt.Errorf("清单不存在: %s", manifestID)
	}

	var activeCount int64
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM download_runs
		WHERE manifest_id = ? AND status IN ('PLANNING', 'RUNNING', 'PAUSED', 'PAUSED_WAIT_DISK')
	`, manifestID).Scan(&activeCount)
	if err != nil {
		return err
	}
	if activeCount > 0 {
		return fmt.Errorf("该清单存在 %d 个未结束或已暂停的下载批次，请先在「多盘下载监控」中取消或等待完成后再删除", activeCount)
	}

	// 显式按子表到父表顺序清理，配合外键索引避免触发全表扫描
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM download_run_items
		WHERE run_id IN (SELECT run_id FROM download_runs WHERE manifest_id = ?)
	`, manifestID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM download_run_disks
		WHERE run_id IN (SELECT run_id FROM download_runs WHERE manifest_id = ?)
	`, manifestID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM download_runs WHERE manifest_id = ?`, manifestID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM manifest_items WHERE manifest_id = ?`, manifestID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM manifests WHERE manifest_id = ?`, manifestID)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return fmt.Errorf("清单不存在: %s", manifestID)
	}
	return tx.Commit()
}
