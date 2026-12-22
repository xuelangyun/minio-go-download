package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"minio-downloader/internal/model"
)

// ListSqlTemplates 列出所有 SQL 模板（内置模板靠前）。
func (s *Store) ListSqlTemplates(ctx context.Context) ([]model.SqlTemplate, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT template_id, name, dataset_type, sql_text, description, is_builtin, created_at, updated_at
		FROM sql_templates
		ORDER BY is_builtin DESC, updated_at DESC, template_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make([]model.SqlTemplate, 0)
	for rows.Next() {
		var t model.SqlTemplate
		var builtin int
		if err := rows.Scan(
			&t.TemplateID, &t.Name, &t.DatasetType, &t.SQLText, &t.Description, &builtin, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			return nil, err
		}
		t.IsBuiltin = builtin == 1
		res = append(res, t)
	}
	return res, rows.Err()
}

// SaveSqlTemplate 新增或更新自定义 SQL 模板（禁止修改内置模板）。
func (s *Store) SaveSqlTemplate(ctx context.Context, req model.SaveSqlTemplateRequest) (model.SqlTemplate, error) {
	now := nowRFC3339()
	id := strings.TrimSpace(req.TemplateID)
	if id == "" {
		id = "tpl_" + uuid.NewString()
		_, err := s.writeDB.ExecContext(ctx, `
			INSERT INTO sql_templates (template_id, name, dataset_type, sql_text, description, is_builtin, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, ?)
		`, id, strings.TrimSpace(req.Name), strings.TrimSpace(req.DatasetType), req.SQLText, strings.TrimSpace(req.Description), now, now)
		if err != nil {
			return model.SqlTemplate{}, err
		}
		return model.SqlTemplate{
			TemplateID:  id,
			Name:        strings.TrimSpace(req.Name),
			DatasetType: strings.TrimSpace(req.DatasetType),
			SQLText:     req.SQLText,
			Description: strings.TrimSpace(req.Description),
			IsBuiltin:   false,
			CreatedAt:   now,
			UpdatedAt:   now,
		}, nil
	}

	var builtin int
	var createdAt string
	err := s.readDB.QueryRowContext(ctx,
		`SELECT is_builtin, created_at FROM sql_templates WHERE template_id = ?`, id,
	).Scan(&builtin, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return model.SqlTemplate{}, fmt.Errorf("模板不存在: %s", id)
	}
	if err != nil {
		return model.SqlTemplate{}, err
	}
	if builtin == 1 {
		return model.SqlTemplate{}, fmt.Errorf("内置模板不可覆盖，请另存为新模板")
	}

	_, err = s.writeDB.ExecContext(ctx, `
		UPDATE sql_templates
		SET name = ?, dataset_type = ?, sql_text = ?, description = ?, updated_at = ?
		WHERE template_id = ? AND is_builtin = 0
	`, strings.TrimSpace(req.Name), strings.TrimSpace(req.DatasetType), req.SQLText, strings.TrimSpace(req.Description), now, id)
	if err != nil {
		return model.SqlTemplate{}, err
	}

	return model.SqlTemplate{
		TemplateID:  id,
		Name:        strings.TrimSpace(req.Name),
		DatasetType: strings.TrimSpace(req.DatasetType),
		SQLText:     req.SQLText,
		Description: strings.TrimSpace(req.Description),
		IsBuiltin:   false,
		CreatedAt:   createdAt,
		UpdatedAt:   now,
	}, nil
}

// DeleteSqlTemplate 删除自定义模板（内置模板返回错误）。
func (s *Store) DeleteSqlTemplate(ctx context.Context, templateID string) error {
	var builtin int
	err := s.readDB.QueryRowContext(ctx,
		`SELECT is_builtin FROM sql_templates WHERE template_id = ?`, templateID,
	).Scan(&builtin)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("模板不存在")
	}
	if err != nil {
		return err
	}
	if builtin == 1 {
		return fmt.Errorf("内置模板不可删除")
	}
	_, err = s.writeDB.ExecContext(ctx, `DELETE FROM sql_templates WHERE template_id = ? AND is_builtin = 0`, templateID)
	return err
}
