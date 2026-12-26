package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"minio-downloader/internal/model"
)

// ListRegisteredDisks 列出全部已注册 SSD 台账。
func (s *Store) ListRegisteredDisks(ctx context.Context) ([]model.RegisteredDisk, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT disk_uuid, label, mount_point, data_subdir, reserve_bytes,
			max_concurrency, last_speed_mbps, enabled, created_at, updated_at
		FROM registered_disks
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	disks := make([]model.RegisteredDisk, 0)
	for rows.Next() {
		var d model.RegisteredDisk
		var enabled int
		if err := rows.Scan(
			&d.DiskUUID, &d.Label, &d.MountPoint, &d.DataSubdir, &d.ReserveBytes,
			&d.MaxConcurrency, &d.LastSpeedMBps, &enabled, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		d.Enabled = enabled == 1
		disks = append(disks, d)
	}
	return disks, rows.Err()
}

// GetRegisteredDisk 按 UUID 查询已注册磁盘。
func (s *Store) GetRegisteredDisk(ctx context.Context, diskUUID string) (model.RegisteredDisk, bool, error) {
	var d model.RegisteredDisk
	var enabled int
	err := s.readDB.QueryRowContext(ctx, `
		SELECT disk_uuid, label, mount_point, data_subdir, reserve_bytes,
			max_concurrency, last_speed_mbps, enabled, created_at, updated_at
		FROM registered_disks
		WHERE disk_uuid = ?
	`, diskUUID).Scan(
		&d.DiskUUID, &d.Label, &d.MountPoint, &d.DataSubdir, &d.ReserveBytes,
		&d.MaxConcurrency, &d.LastSpeedMBps, &enabled, &d.CreatedAt, &d.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.RegisteredDisk{}, false, nil
	}
	if err != nil {
		return model.RegisteredDisk{}, false, err
	}
	d.Enabled = enabled == 1
	return d, true, nil
}

// UpsertRegisteredDisk 新增或更新磁盘台账记录。
func (s *Store) UpsertRegisteredDisk(ctx context.Context, d model.RegisteredDisk) error {
	now := nowRFC3339()
	if d.CreatedAt == "" {
		d.CreatedAt = now
	}
	d.UpdatedAt = now
	_, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO registered_disks (
			disk_uuid, label, mount_point, data_subdir, reserve_bytes,
			max_concurrency, last_speed_mbps, enabled, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(disk_uuid) DO UPDATE SET
			label           = excluded.label,
			mount_point     = excluded.mount_point,
			data_subdir     = excluded.data_subdir,
			reserve_bytes   = excluded.reserve_bytes,
			max_concurrency = excluded.max_concurrency,
			last_speed_mbps = excluded.last_speed_mbps,
			enabled         = excluded.enabled,
			updated_at      = excluded.updated_at
	`, d.DiskUUID, d.Label, d.MountPoint, d.DataSubdir, d.ReserveBytes,
		d.MaxConcurrency, d.LastSpeedMBps, boolToInt(d.Enabled), d.CreatedAt, d.UpdatedAt)
	return err
}

// UpdateDiskMountPoint 盘符或挂载点漂移时自动更新注册记录。
func (s *Store) UpdateDiskMountPoint(ctx context.Context, diskUUID, newMountPoint string) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE registered_disks SET mount_point = ?, updated_at = ?
		WHERE disk_uuid = ?
	`, newMountPoint, nowRFC3339(), diskUUID)
	return err
}

// UpdateDiskLabel 更新已注册磁盘的显示备注名（用于重启后自动同步旧版 /dev/sdX 或漂移盘符默认命名）。
func (s *Store) UpdateDiskLabel(ctx context.Context, diskUUID, newLabel string) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE registered_disks SET label = ?, updated_at = ?
		WHERE disk_uuid = ?
	`, newLabel, nowRFC3339(), diskUUID)
	return err
}

// UpdateDiskSpeed 更新指定磁盘最近一次顺序写测速结果。
func (s *Store) UpdateDiskSpeed(ctx context.Context, diskUUID string, speedMBps float64) error {
	_, err := s.writeDB.ExecContext(ctx, `
		UPDATE registered_disks SET last_speed_mbps = ?, updated_at = ?
		WHERE disk_uuid = ?
	`, speedMBps, nowRFC3339(), diskUUID)
	return err
}

// DeleteRegisteredDisk 从台账移除磁盘（不影响物理盘数据）。
func (s *Store) DeleteRegisteredDisk(ctx context.Context, diskUUID string) error {
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM registered_disks WHERE disk_uuid = ?`, diskUUID)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return fmt.Errorf("磁盘记录不存在: %s", diskUUID)
	}
	return nil
}
