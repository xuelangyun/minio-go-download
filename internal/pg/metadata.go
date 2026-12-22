package pg

import (
	"context"
	"fmt"

	"minio-downloader/internal/model"
)

// ListPublicTables 查询 public schema 下全部表、估算行数及列元数据（供前端 SQL 自动补全）。
func (c *Client) ListPublicTables(ctx context.Context) ([]model.PgTableMeta, error) {
	tx, err := c.BeginReadOnlyTx(ctx, 15)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	tableRows, err := tx.Query(ctx, `
		SELECT
			t.table_schema,
			t.table_name,
			COALESCE(GREATEST(cls.reltuples::bigint, 0), 0) AS est_rows
		FROM information_schema.tables t
		LEFT JOIN pg_catalog.pg_namespace ns ON ns.nspname = t.table_schema
		LEFT JOIN pg_catalog.pg_class cls ON cls.relnamespace = ns.oid AND cls.relname = t.table_name
		WHERE t.table_schema = 'public'
			AND t.table_type IN ('BASE TABLE', 'VIEW')
		ORDER BY t.table_name ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("查询 PG 表列表失败: %w", err)
	}
	defer tableRows.Close()

	tables := make([]model.PgTableMeta, 0)
	tableIndex := make(map[string]int)
	for tableRows.Next() {
		var tm model.PgTableMeta
		if err := tableRows.Scan(&tm.Schema, &tm.Name, &tm.EstimatedRows); err != nil {
			return nil, err
		}
		tm.Columns = make([]model.PgColumnMeta, 0)
		tableIndex[tm.Name] = len(tables)
		tables = append(tables, tm)
	}
	if err := tableRows.Err(); err != nil {
		return nil, err
	}

	colRows, err := tx.Query(ctx, `
		SELECT table_name, column_name, data_type, is_nullable, ordinal_position
		FROM information_schema.columns
		WHERE table_schema = 'public'
		ORDER BY table_name ASC, ordinal_position ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("查询 PG 字段列表失败: %w", err)
	}
	defer colRows.Close()

	for colRows.Next() {
		var tableName, colName, dataType, nullable string
		var pos int
		if err := colRows.Scan(&tableName, &colName, &dataType, &nullable, &pos); err != nil {
			return nil, err
		}
		if idx, ok := tableIndex[tableName]; ok {
			tables[idx].Columns = append(tables[idx].Columns, model.PgColumnMeta{
				Name:            colName,
				DataType:        dataType,
				Nullable:        nullable == "YES",
				OrdinalPosition: pos,
			})
		}
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}
	return tables, nil
}
