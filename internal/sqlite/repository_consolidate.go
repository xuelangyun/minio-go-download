package sqlite

import (
	"context"
	"fmt"
	"strings"

	"minio-downloader/internal/model"
)

// RunVerifyItemRow 单条待核对轻量明细行。
type RunVerifyItemRow struct {
	ItemID           int64  // download_run_items 主键 ID
	EpisodeID        string // 业务 episode_id
	TaskGroup        string // 任务分组名
	AssignedDiskUUID string // 当前归属磁盘 UUID
	LocalRelPath     string // 盘内相对目录路径
	Status           string // 执行状态
	ExpectedBytes    int64  // 预估字节数
	ActualBytes      int64  // 实际落盘字节数
}

// DiskConsolidationTraffic 单盘累计归类移入与移出汇总统计。
type DiskConsolidationTraffic struct {
	DiskUUID      string // 磁盘 UUID
	MovedInItems  int64  // 累计归类移入条数
	MovedInBytes  int64  // 累计归类移入字节数
	MovedOutItems int64  // 累计归类移出条数
	MovedOutBytes int64  // 累计归类移出字节数
}

// MovedOutRelPathRow 归类移出记录行（用于核对源盘是否残留重复目录）。
type MovedOutRelPathRow struct {
	RunItemID    int64  // download_run_items 主键 ID
	EpisodeID    string // 业务 episode_id
	TaskGroup    string // 任务分组名
	LocalRelPath string // 盘内相对路径
	SrcDiskUUID  string // 已移出的源盘 UUID
	DstDiskUUID  string // 移入的目标盘 UUID
	ActualBytes  int64  // 实际字节数
}

// CompletedDiskGroupStat 单盘单个 task_group 已完成数据汇总（供归类规划使用）。
type CompletedDiskGroupStat struct {
	DiskUUID   string // 磁盘 UUID
	TaskGroup  string // 任务分组名
	ItemCount  int64  // 已完成条数
	TotalBytes int64  // 已完成总字节数（优先 actual_bytes，缺失回退 expected_bytes）
}

// ConsolidateCandidateItem 待归类移动的单条已完成明细。
type ConsolidateCandidateItem struct {
	RunItemID     int64  // download_run_items 主键 ID
	EpisodeID     string // 业务 episode_id
	TaskGroup     string // 任务分组名
	LocalRelPath  string // 盘内相对路径
	FileCount     int    // 文件数量
	ExpectedBytes int64  // 预估字节数
	ActualBytes   int64  // 实际字节数
}

// CommitEpisodeMoveInput 原子提交单条 Episode 跨盘归类移动事务参数。
type CommitEpisodeMoveInput struct {
	JobID          string // 归类作业 UUID
	RunID          string // 下载批次 ID
	RunItemID      int64  // download_run_items 主键 ID
	TaskGroup      string // 任务分组名
	LocalRelPath   string // 盘内相对路径
	SrcDiskUUID    string // 源盘 UUID
	DstDiskUUID    string // 目标盘 UUID
	DstMountPoint  string // 目标盘挂载点
	DstDataRoot    string // 目标盘数据根目录
	FileCount      int    // 实际文件数
	ActualBytes    int64  // 实际移动字节数
	ExpectedBytes  int64  // 预估字节数（同步 download_run_disks.assigned_bytes）
}

// GetRunDiskTaskGroupReportStats 按 (assigned_disk_uuid, task_group) 聚合批次全量报表行（供 Excel 导出使用）。
func (s *Store) GetRunDiskTaskGroupReportStats(ctx context.Context, runID string) ([]model.DiskTaskGroupReportRow, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT
			i.assigned_disk_uuid,
			COALESCE(NULLIF(mi.task_group, ''), '(未分组)'),
			COUNT(1),
			COALESCE(SUM(CASE WHEN i.status = 'COMPLETED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.status = 'SKIPPED_EMPTY' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.status = 'FAILED' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.status IN ('PENDING', 'DOWNLOADING') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE
				WHEN i.status = 'SKIPPED_EMPTY' THEN 0
				WHEN i.status = 'COMPLETED' AND i.actual_bytes > 0 THEN i.actual_bytes
				ELSE i.expected_bytes
			END), 0),
			COALESCE(SUM(CASE WHEN i.status = 'COMPLETED' THEN i.actual_bytes ELSE 0 END), 0),
			COALESCE(SUM(i.expected_bytes), 0)
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ?
		GROUP BY i.assigned_disk_uuid, COALESCE(NULLIF(mi.task_group, ''), '(未分组)')
		ORDER BY i.assigned_disk_uuid ASC, 8 DESC, 3 DESC, 2 ASC
	`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]model.DiskTaskGroupReportRow, 0)
	for rows.Next() {
		var r model.DiskTaskGroupReportRow
		if err := rows.Scan(
			&r.DiskUUID, &r.TaskGroup, &r.AssignedItems,
			&r.CompletedItems, &r.SkippedEmptyItems, &r.FailedItems, &r.PendingItems,
			&r.EffectiveBytes, &r.ActualBytes, &r.ExpectedBytes,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// StreamRunVerifyItems 按磁盘与相对路径字典序流式读取待核对行，降低内存占用并利好机械盘顺序 stat。
func (s *Store) StreamRunVerifyItems(
	ctx context.Context,
	runID string,
	optionalDiskUUID string,
	visit func(RunVerifyItemRow) error,
) error {
	query := `
		SELECT i.id, mi.episode_id, mi.task_group, i.assigned_disk_uuid,
			mi.local_rel_path, i.status, i.expected_bytes, i.actual_bytes
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ?`
	args := []any{runID}
	if optionalDiskUUID != "" {
		query += ` AND i.assigned_disk_uuid = ?`
		args = append(args, optionalDiskUUID)
	}
	query += ` ORDER BY i.assigned_disk_uuid ASC, mi.local_rel_path ASC`

	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var r RunVerifyItemRow
		if err := rows.Scan(
			&r.ItemID, &r.EpisodeID, &r.TaskGroup, &r.AssignedDiskUUID,
			&r.LocalRelPath, &r.Status, &r.ExpectedBytes, &r.ActualBytes,
		); err != nil {
			return err
		}
		if err := visit(r); err != nil {
			return err
		}
	}
	return rows.Err()
}

// GetDiskConsolidationMoveTraffic 统计批次各盘累计归类移入与移出的条数和字节数。
func (s *Store) GetDiskConsolidationMoveTraffic(ctx context.Context, runID string) ([]DiskConsolidationTraffic, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT disk_uuid,
			COALESCE(SUM(in_items), 0), COALESCE(SUM(in_bytes), 0),
			COALESCE(SUM(out_items), 0), COALESCE(SUM(out_bytes), 0)
		FROM (
			SELECT dst_disk_uuid AS disk_uuid, COUNT(1) AS in_items, COALESCE(SUM(actual_bytes), 0) AS in_bytes, 0 AS out_items, 0 AS out_bytes
			FROM consolidation_move_logs WHERE run_id = ? GROUP BY dst_disk_uuid
			UNION ALL
			SELECT src_disk_uuid AS disk_uuid, 0 AS in_items, 0 AS in_bytes, COUNT(1) AS out_items, COALESCE(SUM(actual_bytes), 0) AS out_bytes
			FROM consolidation_move_logs WHERE run_id = ? GROUP BY src_disk_uuid
		)
		GROUP BY disk_uuid
	`, runID, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]DiskConsolidationTraffic, 0)
	for rows.Next() {
		var t DiskConsolidationTraffic
		if err := rows.Scan(&t.DiskUUID, &t.MovedInItems, &t.MovedInBytes, &t.MovedOutItems, &t.MovedOutBytes); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SharedDiskGroupStat 单盘某 task_group 中被同盘其他未取消批次共享引用的统计。
type SharedDiskGroupStat struct {
	DiskUUID    string // 磁盘 UUID
	TaskGroup   string // 任务分组名
	SharedItems int64  // 共享引用条数
	SharedBytes int64  // 不可删除源目录的有效字节数
}

// PendingDiskGroupStat 单盘某 task_group 尚未落盘完成（PENDING/DOWNLOADING）的统计。
type PendingDiskGroupStat struct {
	DiskUUID      string // 磁盘 UUID
	TaskGroup     string // 任务分组名
	ItemCount     int64  // 未完成条数
	ExpectedBytes int64  // 未完成预估字节数
}

// ReassignPendingGroupInput 归类完成后协同改派同组 PENDING 条目的输入参数。
type ReassignPendingGroupInput struct {
	RunID            string // 下载批次 ID
	TaskGroup        string // 任务分组名
	SrcDiskUUID      string // 源盘 UUID
	DstDiskUUID      string // 目标盘 UUID
	DstMountPoint    string // 目标盘挂载点
	DstDataRoot      string // 目标盘数据根目录
	MaxExpectedBytes int64  // 本次允许改派的最大预估字节预算
}

// ListMovedOutRelPaths 列出批次中每一条目前不处于原移出源盘的归类记录，供核对检测源盘是否残留重复目录。
func (s *Store) ListMovedOutRelPaths(ctx context.Context, runID string) ([]MovedOutRelPathRow, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT l.run_item_id, MAX(mi.episode_id), MAX(l.task_group), MAX(l.local_rel_path),
			l.src_disk_uuid, MAX(i.assigned_disk_uuid), MAX(l.actual_bytes)
		FROM consolidation_move_logs l
		JOIN download_run_items i ON i.id = l.run_item_id
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE l.run_id = ? AND i.assigned_disk_uuid <> l.src_disk_uuid
		GROUP BY l.run_item_id, l.src_disk_uuid
		ORDER BY l.src_disk_uuid ASC, MAX(l.local_rel_path) ASC
	`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]MovedOutRelPathRow, 0)
	for rows.Next() {
		var r MovedOutRelPathRow
		if err := rows.Scan(&r.RunItemID, &r.EpisodeID, &r.TaskGroup, &r.LocalRelPath, &r.SrcDiskUUID, &r.DstDiskUUID, &r.ActualBytes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListCompletedGroupStatsByDisk 聚合批次各磁盘各 task_group 的 COMPLETED 条数与字节数（供归类规划使用）。
func (s *Store) ListCompletedGroupStatsByDisk(ctx context.Context, runID string) ([]CompletedDiskGroupStat, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT
			i.assigned_disk_uuid,
			COALESCE(NULLIF(mi.task_group, ''), '(未分组)'),
			COUNT(1),
			COALESCE(SUM(CASE WHEN i.actual_bytes > 0 THEN i.actual_bytes ELSE i.expected_bytes END), 0)
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.status = 'COMPLETED' AND i.assigned_disk_uuid <> ''
		GROUP BY i.assigned_disk_uuid, COALESCE(NULLIF(mi.task_group, ''), '(未分组)')
		ORDER BY 4 ASC, 3 ASC
	`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]CompletedDiskGroupStat, 0)
	for rows.Next() {
		var st CompletedDiskGroupStat
		if err := rows.Scan(&st.DiskUUID, &st.TaskGroup, &st.ItemCount, &st.TotalBytes); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ListCompletedItemsForGroupMove 读取指定源盘上某个 task_group 的全部已完成条目（按相对路径字典序利于机械盘顺序读）。
func (s *Store) ListCompletedItemsForGroupMove(
	ctx context.Context,
	runID, srcDiskUUID, taskGroup string,
) ([]ConsolidateCandidateItem, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT i.id, mi.episode_id, COALESCE(NULLIF(mi.task_group, ''), '(未分组)'),
			mi.local_rel_path, i.file_count, i.expected_bytes, i.actual_bytes
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.status = 'COMPLETED' AND i.assigned_disk_uuid = ?
			AND COALESCE(NULLIF(mi.task_group, ''), '(未分组)') = ?
		ORDER BY mi.local_rel_path ASC
	`, runID, srcDiskUUID, taskGroup)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]ConsolidateCandidateItem, 0)
	for rows.Next() {
		var it ConsolidateCandidateItem
		if err := rows.Scan(&it.RunItemID, &it.EpisodeID, &it.TaskGroup, &it.LocalRelPath, &it.FileCount, &it.ExpectedBytes, &it.ActualBytes); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// CommitConsolidatedEpisodeMove 在单事务内原子提交单条 Episode 的跨盘归类结果、绑定盘统计更新与移动审计记录。
func (s *Store) CommitConsolidatedEpisodeMove(ctx context.Context, in CommitEpisodeMoveInput) error {
	if in.RunItemID <= 0 || in.SrcDiskUUID == "" || in.DstDiskUUID == "" || in.SrcDiskUUID == in.DstDiskUUID {
		return fmt.Errorf("无效的归类提交参数: item=%d src=%s dst=%s", in.RunItemID, in.SrcDiskUUID, in.DstDiskUUID)
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := nowRFC3339()
	// 确保目标盘已在 download_run_disks 注册（支持额外加入的空闲新盘）
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO download_run_disks (
			run_id, disk_uuid, mount_point, data_root, priority_order,
			runtime_state, assigned_items, completed_items, assigned_bytes, written_bytes
		) VALUES (?, ?, ?, ?, (SELECT COALESCE(MAX(priority_order), -1) + 1 FROM download_run_disks WHERE run_id = ?), 'ONLINE', 0, 0, 0, 0)
		ON CONFLICT(run_id, disk_uuid) DO UPDATE SET
			mount_point = excluded.mount_point,
			data_root   = excluded.data_root
	`, in.RunID, in.DstDiskUUID, in.DstMountPoint, in.DstDataRoot, in.RunID); err != nil {
		return err
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE download_run_items
		SET assigned_disk_uuid = ?, file_count = ?, actual_bytes = ?, updated_at = ?
		WHERE id = ? AND run_id = ? AND status = 'COMPLETED' AND assigned_disk_uuid = ?
	`, in.DstDiskUUID, in.FileCount, in.ActualBytes, now, in.RunItemID, in.RunID, in.SrcDiskUUID)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return fmt.Errorf("归类条目状态已变化，拒绝重复提交: item=%d", in.RunItemID)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO consolidation_move_logs (
			job_id, run_id, run_item_id, task_group, local_rel_path,
			src_disk_uuid, dst_disk_uuid, file_count, actual_bytes, moved_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, in.JobID, in.RunID, in.RunItemID, in.TaskGroup, in.LocalRelPath,
		in.SrcDiskUUID, in.DstDiskUUID, in.FileCount, in.ActualBytes, now); err != nil {
		return err
	}

	// 同步增减源盘与目标盘的汇总统计（钳制下限为 0）
	if _, err := tx.ExecContext(ctx, `
		UPDATE download_run_disks
		SET assigned_items  = MAX(0, assigned_items - 1),
			completed_items = MAX(0, completed_items - 1),
			assigned_bytes  = MAX(0, assigned_bytes - ?),
			written_bytes   = MAX(0, written_bytes - ?)
		WHERE run_id = ? AND disk_uuid = ?
	`, in.ExpectedBytes, in.ActualBytes, in.RunID, in.SrcDiskUUID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE download_run_disks
		SET assigned_items  = assigned_items + 1,
			completed_items = completed_items + 1,
			assigned_bytes  = assigned_bytes + ?,
			written_bytes   = written_bytes + ?
		WHERE run_id = ? AND disk_uuid = ?
	`, in.ExpectedBytes, in.ActualBytes, in.RunID, in.DstDiskUUID); err != nil {
		return err
	}

	return tx.Commit()
}

// ListSharedCompletedGroupStatsByDisk 聚合本批次各盘各 task_group 中被同盘其他未取消批次共享引用的 COMPLETED 统计。
func (s *Store) ListSharedCompletedGroupStatsByDisk(ctx context.Context, runID string) ([]SharedDiskGroupStat, error) {
	var otherCount int64
	if err := s.readDB.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM download_runs WHERE run_id <> ? AND status <> 'CANCELLED'
	`, runID).Scan(&otherCount); err != nil {
		return nil, err
	}
	if otherCount == 0 {
		return nil, nil
	}

	type diskRelKey struct {
		diskUUID string
		relPath  string
	}
	sharedSet := make(map[diskRelKey]struct{})
	otherRows, err := s.readDB.QueryContext(ctx, `
		SELECT DISTINCT i.assigned_disk_uuid, mi.local_rel_path
		FROM download_run_items i
		JOIN download_runs r ON r.run_id = i.run_id
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id <> ? AND r.status <> 'CANCELLED'
			AND i.status = 'COMPLETED' AND i.assigned_disk_uuid <> '' AND mi.local_rel_path <> ''
	`, runID)
	if err != nil {
		return nil, err
	}
	for otherRows.Next() {
		var du, rel string
		if err := otherRows.Scan(&du, &rel); err != nil {
			_ = otherRows.Close()
			return nil, err
		}
		sharedSet[diskRelKey{diskUUID: du, relPath: rel}] = struct{}{}
	}
	if err := otherRows.Close(); err != nil {
		return nil, err
	}
	if err := otherRows.Err(); err != nil {
		return nil, err
	}
	if len(sharedSet) == 0 {
		return nil, nil
	}

	type diskGroupKey struct {
		diskUUID  string
		taskGroup string
	}
	agg := make(map[diskGroupKey]*SharedDiskGroupStat)
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT i.assigned_disk_uuid, COALESCE(NULLIF(mi.task_group, ''), '(未分组)'),
			mi.local_rel_path,
			CASE WHEN i.actual_bytes > 0 THEN i.actual_bytes ELSE i.expected_bytes END
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.status = 'COMPLETED' AND i.assigned_disk_uuid <> '' AND mi.local_rel_path <> ''
	`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var du, tg, rel string
		var effBytes int64
		if err := rows.Scan(&du, &tg, &rel, &effBytes); err != nil {
			return nil, err
		}
		if _, isShared := sharedSet[diskRelKey{diskUUID: du, relPath: rel}]; !isShared {
			continue
		}
		if effBytes < 0 {
			effBytes = 0
		}
		k := diskGroupKey{diskUUID: du, taskGroup: tg}
		st, exists := agg[k]
		if !exists {
			st = &SharedDiskGroupStat{DiskUUID: du, TaskGroup: tg}
			agg[k] = st
		}
		st.SharedItems++
		st.SharedBytes += effBytes
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]SharedDiskGroupStat, 0, len(agg))
	for _, st := range agg {
		out = append(out, *st)
	}
	return out, nil
}

// ListPendingGroupStatsByDisk 聚合批次各盘各 task_group 尚未完成的 PENDING/DOWNLOADING 条数与预估字节。
func (s *Store) ListPendingGroupStatsByDisk(ctx context.Context, runID string) ([]PendingDiskGroupStat, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT
			i.assigned_disk_uuid,
			COALESCE(NULLIF(mi.task_group, ''), '(未分组)'),
			COUNT(1),
			COALESCE(SUM(CASE WHEN i.expected_bytes > 0 THEN i.expected_bytes ELSE 0 END), 0)
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.status IN ('PENDING', 'DOWNLOADING') AND i.assigned_disk_uuid <> ''
		GROUP BY i.assigned_disk_uuid, COALESCE(NULLIF(mi.task_group, ''), '(未分组)')
	`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]PendingDiskGroupStat, 0)
	for rows.Next() {
		var st PendingDiskGroupStat
		if err := rows.Scan(&st.DiskUUID, &st.TaskGroup, &st.ItemCount, &st.ExpectedBytes); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ReassignPendingGroupItemsOnConsolidate 在源盘某 task_group 已完成项全部迁空后，按目标盘剩余预算协同改派同组 PENDING 条目。
func (s *Store) ReassignPendingGroupItemsOnConsolidate(ctx context.Context, in ReassignPendingGroupInput) (int64, int64, error) {
	if in.MaxExpectedBytes <= 0 || in.SrcDiskUUID == "" || in.DstDiskUUID == "" || in.SrcDiskUUID == in.DstDiskUUID {
		return 0, 0, nil
	}
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var remainCompleted int64
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.status = 'COMPLETED' AND i.assigned_disk_uuid = ?
			AND COALESCE(NULLIF(mi.task_group, ''), '(未分组)') = ?
	`, in.RunID, in.SrcDiskUUID, in.TaskGroup).Scan(&remainCompleted); err != nil {
		return 0, 0, err
	}
	if remainCompleted > 0 {
		return 0, 0, nil
	}

	type pendingPick struct {
		itemID   int64
		expBytes int64
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT i.id, i.expected_bytes
		FROM download_run_items i
		JOIN manifest_items mi ON mi.id = i.manifest_item_id
		WHERE i.run_id = ? AND i.status = 'PENDING' AND i.assigned_disk_uuid = ?
			AND COALESCE(NULLIF(mi.task_group, ''), '(未分组)') = ?
		ORDER BY i.id ASC
	`, in.RunID, in.SrcDiskUUID, in.TaskGroup)
	if err != nil {
		return 0, 0, err
	}

	picks := make([]pendingPick, 0)
	var accBytes int64
	for rows.Next() {
		var id, exp int64
		if err := rows.Scan(&id, &exp); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		effExp := exp
		if effExp < 0 {
			effExp = 0
		}
		if accBytes+effExp > in.MaxExpectedBytes {
			continue
		}
		accBytes += effExp
		picks = append(picks, pendingPick{itemID: id, expBytes: effExp})
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	if len(picks) == 0 {
		return 0, 0, nil
	}

	// 确保目标盘已在 download_run_disks 注册
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO download_run_disks (
			run_id, disk_uuid, mount_point, data_root, priority_order,
			runtime_state, assigned_items, completed_items, assigned_bytes, written_bytes
		) VALUES (?, ?, ?, ?, (SELECT COALESCE(MAX(priority_order), -1) + 1 FROM download_run_disks WHERE run_id = ?), 'ONLINE', 0, 0, 0, 0)
		ON CONFLICT(run_id, disk_uuid) DO UPDATE SET
			mount_point = excluded.mount_point,
			data_root   = excluded.data_root
	`, in.RunID, in.DstDiskUUID, in.DstMountPoint, in.DstDataRoot, in.RunID); err != nil {
		return 0, 0, err
	}

	stmt, err := tx.PrepareContext(ctx, `
		UPDATE download_run_items
		SET assigned_disk_uuid = ?, reassign_count = reassign_count + 1, updated_at = ?
		WHERE id = ? AND run_id = ? AND status = 'PENDING' AND assigned_disk_uuid = ?
	`)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = stmt.Close() }()

	now := nowRFC3339()
	var movedItems, movedBytes int64
	for _, p := range picks {
		res, execErr := stmt.ExecContext(ctx, in.DstDiskUUID, now, p.itemID, in.RunID, in.SrcDiskUUID)
		if execErr != nil {
			return 0, 0, execErr
		}
		if aff, _ := res.RowsAffected(); aff > 0 {
			movedItems++
			movedBytes += p.expBytes
		}
	}
	if movedItems == 0 {
		return 0, 0, nil
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE download_run_disks
		SET assigned_items = MAX(0, assigned_items - ?),
			assigned_bytes = MAX(0, assigned_bytes - ?)
		WHERE run_id = ? AND disk_uuid = ?
	`, movedItems, movedBytes, in.RunID, in.SrcDiskUUID); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE download_run_disks
		SET assigned_items = assigned_items + ?,
			assigned_bytes = assigned_bytes + ?
		WHERE run_id = ? AND disk_uuid = ?
	`, movedItems, movedBytes, in.RunID, in.DstDiskUUID); err != nil {
		return 0, 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return movedItems, movedBytes, nil
}

// MissingItemRequeueTarget 单条确认实盘缺失、待重置为 PENDING 补下的明细更新指令。
type MissingItemRequeueTarget struct {
	ItemID          int64  // download_run_items 主键 ID
	OrigDiskUUID    string // 原本记账归属的磁盘 UUID（防并发篡改）
	TargetDiskUUID  string // 重置后的目标磁盘 UUID（留原盘 / 改派同批其他盘 / 空串待分配）
	PrevActualBytes int64  // 原记录的实际字节数
	ExpectedBytes   int64  // 预估字节数
}

// RequeuedMissingItemRecord 已在 SQLite 事务内原子重置为 PENDING 的缺失项详情（供内存态与队列同步）。
type RequeuedMissingItemRecord struct {
	Item            model.DownloadRunItemView // 重置后的完整明细视图
	OrigDiskUUID    string                    // 重置前的原磁盘 UUID
	TargetDiskUUID  string                    // 重置后的目标磁盘 UUID
	PrevActualBytes int64                     // 重置前的原实际字节数
}

// RequeueCompletedItemsToPending 在单事务内将确认缺失的 COMPLETED 条目原子重置为 PENDING，
// 并以覆盖索引同步刷新 download_run_disks 与 download_runs 统计（若批次原为已完成/部分失败，自动回退为 PAUSED 并清空完结时间）。
func (s *Store) RequeueCompletedItemsToPending(
	ctx context.Context,
	runID string,
	targets []MissingItemRequeueTarget,
) ([]RequeuedMissingItemRecord, error) {
	if runID == "" || len(targets) == 0 {
		return nil, nil
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		UPDATE download_run_items
		SET status = 'PENDING',
			assigned_disk_uuid = ?,
			file_count = 0,
			actual_bytes = 0,
			retry_count = 0,
			reassign_count = reassign_count + ?,
			error_msg = '',
			updated_at = ?
		WHERE id = ? AND run_id = ? AND status = 'COMPLETED' AND assigned_disk_uuid = ?
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = stmt.Close() }()

	now := nowRFC3339()
	confirmed := make([]MissingItemRequeueTarget, 0, len(targets))
	targetByID := make(map[int64]MissingItemRequeueTarget, len(targets))
	for _, tg := range targets {
		if tg.ItemID <= 0 || tg.OrigDiskUUID == "" {
			continue
		}
		reassignInc := 0
		if tg.TargetDiskUUID != tg.OrigDiskUUID {
			reassignInc = 1
		}
		res, execErr := stmt.ExecContext(ctx, tg.TargetDiskUUID, reassignInc, now, tg.ItemID, runID, tg.OrigDiskUUID)
		if execErr != nil {
			return nil, execErr
		}
		if aff, _ := res.RowsAffected(); aff > 0 {
			confirmed = append(confirmed, tg)
			targetByID[tg.ItemID] = tg
		}
	}
	if len(confirmed) == 0 {
		return nil, nil
	}

	// 按每批 400 个主键批量回查完整 DownloadRunItemView（避免触碰 SQLite 参数上限）
	viewsByID := make(map[int64]model.DownloadRunItemView, len(confirmed))
	const chunkSize = 400
	for start := 0; start < len(confirmed); start += chunkSize {
		end := start + chunkSize
		if end > len(confirmed) {
			end = len(confirmed)
		}
		batch := confirmed[start:end]
		placeholders := make([]string, len(batch))
		args := make([]any, 0, len(batch)+1)
		args = append(args, runID)
		for i, tg := range batch {
			placeholders[i] = "?"
			args = append(args, tg.ItemID)
		}
		q := selectRunItemViewColumns + ` WHERE i.run_id = ? AND i.id IN (` + strings.Join(placeholders, ",") + `) ORDER BY i.id ASC`
		rows, qErr := tx.QueryContext(ctx, q, args...)
		if qErr != nil {
			return nil, qErr
		}
		for rows.Next() {
			it, sErr := scanRunItemView(rows)
			if sErr != nil {
				_ = rows.Close()
				return nil, sErr
			}
			viewsByID[it.ID] = it
		}
		if cErr := rows.Close(); cErr != nil {
			return nil, cErr
		}
		if rErr := rows.Err(); rErr != nil {
			return nil, rErr
		}
	}

	// 同事务内同步重算各绑定盘与批次总计，已完结批次清空 finished_at 并回退为 PAUSED
	agg, err := queryAndSyncRunDisksTx(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE download_runs
		SET completed_items = ?,
			skipped_empty_items = ?,
			failed_items = ?,
			downloaded_bytes = ?,
			status = CASE WHEN status IN ('COMPLETED', 'PARTIAL_FAILED') THEN 'PAUSED' ELSE status END,
			finished_at = CASE WHEN status IN ('COMPLETED', 'PARTIAL_FAILED') THEN '' ELSE finished_at END
		WHERE run_id = ?
	`, agg.completed, agg.skipped, agg.failed, agg.downloadedBytes, runID); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	out := make([]RequeuedMissingItemRecord, 0, len(confirmed))
	for _, tg := range confirmed {
		if view, ok := viewsByID[tg.ItemID]; ok {
			out = append(out, RequeuedMissingItemRecord{
				Item:            view,
				OrigDiskUUID:    tg.OrigDiskUUID,
				TargetDiskUUID:  tg.TargetDiskUUID,
				PrevActualBytes: tg.PrevActualBytes,
			})
		}
	}
	return out, nil
}
