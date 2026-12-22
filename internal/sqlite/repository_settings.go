package sqlite

import (
	"context"
	"database/sql"
	"errors"
)

// GetSetting 按配置键读取 JSON 值。
func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var val string
	err := s.writeDB.QueryRowContext(ctx,
		`SELECT setting_value FROM app_settings WHERE setting_key = ?`, key,
	).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// UpsertSetting 幂等写入或更新配置键值。
func (s *Store) UpsertSetting(ctx context.Context, key string, value string) error {
	_, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO app_settings (setting_key, setting_value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(setting_key) DO UPDATE SET
			setting_value = excluded.setting_value,
			updated_at    = excluded.updated_at
	`, key, value, nowRFC3339())
	return err
}
