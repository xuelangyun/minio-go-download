package sqlite

import (
	"context"
	_ "embed"
	"fmt"

	"minio-downloader/internal/model"
)

//go:embed schema.sql
var schemaSQL string

// currentSchemaVersion SQLite 表结构版本号（v2: 瘦身 download_run_items + 覆盖索引 + incremental auto_vacuum）。
const currentSchemaVersion = 2

// migrate 幂等执行全套建表 DDL、一次性 v2 干净表重构（不迁移旧批次历史数据）并预置内置 SQL 模板。
func (s *Store) migrate(ctx context.Context) error {
	var userVersion int
	if err := s.writeDB.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&userVersion); err != nil {
		return fmt.Errorf("读取 SQLite user_version 失败: %w", err)
	}

	if userVersion < currentSchemaVersion {
		if err := s.rebuildRunTablesForV2(ctx); err != nil {
			return fmt.Errorf("执行 v2 表结构一次性重构失败: %w", err)
		}
	}

	if _, err := s.writeDB.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("初始化 SQLite Schema 失败: %w", err)
	}

	if userVersion < currentSchemaVersion {
		// 对已存在的旧库执行一次 VACUUM 使 PRAGMA auto_vacuum = INCREMENTAL 真正生效
		var autoVac int
		if err := s.writeDB.QueryRowContext(ctx, `PRAGMA auto_vacuum;`).Scan(&autoVac); err == nil && autoVac != 2 {
			_, _ = s.writeDB.ExecContext(ctx, `PRAGMA auto_vacuum = INCREMENTAL;`)
			_, _ = s.writeDB.ExecContext(ctx, `VACUUM;`)
		}
		if _, err := s.writeDB.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", currentSchemaVersion)); err != nil {
			return fmt.Errorf("更新 SQLite user_version 失败: %w", err)
		}
	}
	return s.seedBuiltinTemplates(ctx)
}

// rebuildRunTablesForV2 一次性清理旧版下载批次表与旧索引（保留系统配置、模板、磁盘台账与清单库），
// 随后由 schemaSQL 直接以最新瘦身结构与覆盖索引重建。
func (s *Store) rebuildRunTablesForV2(ctx context.Context) error {
	// 检查是否已有旧版表存在，全新空库无需执行 DROP
	var hasLegacyRunTable int
	if err := s.writeDB.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = 'download_run_items'
	`).Scan(&hasLegacyRunTable); err != nil {
		return err
	}
	if hasLegacyRunTable > 0 {
		dropStmts := []string{
			`DROP TABLE IF EXISTS download_run_items;`,
			`DROP TABLE IF EXISTS download_run_disks;`,
			`DROP TABLE IF EXISTS download_runs;`,
		}
		for _, stmt := range dropStmts {
			if _, err := s.writeDB.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	// 重建为 4 列覆盖索引 (manifest_id, task_group, expected_size, id)，加速按组聚合预演
	if _, err := s.writeDB.ExecContext(ctx, `DROP INDEX IF EXISTS idx_manifest_items_mid_group;`); err != nil {
		return err
	}
	return nil
}

// seedBuiltinTemplates 幂等写入 4 套实测可用的内置 PG 查询模板。
func (s *Store) seedBuiltinTemplates(ctx context.Context) error {
	now := nowRFC3339()
	templates := []model.SqlTemplate{
		{
			TemplateID:  "builtin_galbot_v22",
			Name:        "银河2.2（正常核查记录）",
			DatasetType: "galbot_v22",
			Description: "关联 minio_galbot_scene_task_jobs 与核查表，固定桶 rocp-data；专属文件夹名提取自 parent_key 末段 UUID。",
			IsBuiltin:   true,
			SQLText: `SELECT
  j.episode_id::text AS episode_id,
  'rocp-data' AS bucket,
  j.parent_key AS minio_prefix,
  COALESCE(NULLIF(j.task_name, ''), j.job_id::text, 'galbot_v22') AS task_group,
  COALESCE(
    NULLIF(concat_ws('/', NULLIF(btrim(COALESCE(j.task_name, '')), ''), NULLIF(j.job_id::text, '')), ''),
    'galbot_v22'
  ) AS parent_dir,
  COALESCE(
    NULLIF(regexp_replace(trim(both '/' from btrim(COALESCE(j.parent_key, ''))), '^.*/', ''), ''),
    j.episode_id::text
  ) AS folder_name,
  -- 如需完全按 MinIO 原始路径落盘（如 data/41495_63529/7483...），取消下一行注释：
  -- j.parent_key AS local_rel_path,
  c.total_size AS expected_size,
  COALESCE(c.video_duration, j.content_time, 0) AS duration,
  'galbot_v22' AS dataset_type,
  j.sn_code,
  j.quality_status,
  j.parsed_status,
  c.mcap_count,
  c.video_count,
  c.check_status,
  j.create_time
FROM public.minio_galbot_scene_task_jobs j
JOIN public.minio_galbot_scene_task_jobs_check c
  ON c.episode_id = j.episode_id
WHERE j.del_flag = 0
  AND c.check_status = 'normal'
  -- 可按需放开筛选条件：
  -- AND j.task_name ILIKE '%开关%'
  -- AND j.create_time >= '2026-12-01'
ORDER BY j.create_time DESC;`,
		},
		{
			TemplateID:  "builtin_kupasi_v21",
			Name:        "银河2.1（动态多桶兼容）",
			DatasetType: "kupasi_v21",
			Description: "兼容 parent_key 首段动态桶名（kupasi-data / industry-zuzhuang 等）并幂等拼接 episode_id；目录结构由 parent_dir 与 folder_name 显式指定。",
			IsBuiltin:   true,
			SQLText: `SELECT
  t.episode_id AS episode_id,
  CASE
    WHEN rtrim(t.parent_key, '/') LIKE '%/' || t.episode_id
      THEN rtrim(t.parent_key, '/')
    ELSE rtrim(t.parent_key, '/') || '/' || t.episode_id
  END AS minio_path,
  COALESCE(NULLIF(t.task_name, ''), NULLIF(t.english_task_name, ''), 'kupasi_v21') AS task_group,
  concat_ws('/',
    COALESCE(NULLIF(t.task_name, ''), NULLIF(t.english_task_name, ''), 'kupasi_v21'),
    NULLIF(btrim(COALESCE(t.sub_scene_name, '')), '')
  ) AS parent_dir,
  t.episode_id AS folder_name,
  COALESCE(c.total_size, t.file_size, 0) AS expected_size,
  COALESCE(c.video_duration, 0) AS duration,
  'kupasi_v21' AS dataset_type,
  t.scene_name,
  t.sub_scene_name,
  t.sn_code,
  t.episode_status,
  c.check_status,
  t.create_time
FROM public.minio_kupasi_scene_task t
LEFT JOIN public.minio_kupasi_scene_task_check c
  ON c.episode_id = t.episode_id
WHERE t.del_flag = 0
  -- 若核查表已重刷完成，建议改为 AND c.check_status = 'normal'
ORDER BY t.create_time DESC;`,
		},
		{
			TemplateID:  "builtin_scene_task",
			Name:        "综合表 minio_scene_task",
			DatasetType: "scene_task",
			Description: "跨数据源综合表，parent_key 首段包含真实桶名，按 data_source 区分来源。",
			IsBuiltin:   true,
			SQLText: `SELECT
  s.episode_id AS episode_id,
  s.parent_key AS minio_path,
  COALESCE(NULLIF(s.task_name, ''), s.data_source, 'scene_task') AS task_group,
  concat_ws('/',
    COALESCE(NULLIF(s.task_name, ''), s.data_source, 'scene_task'),
    NULLIF(btrim(COALESCE(s.sub_scene_name, '')), '')
  ) AS parent_dir,
  s.episode_id AS folder_name,
  COALESCE(s.file_size, 0) AS expected_size,
  COALESCE(s.video_duration, 0) AS duration,
  COALESCE(s.data_source, 'scene_task') AS dataset_type,
  s.scene_name,
  s.sn_code,
  s.create_time
FROM public.minio_scene_task s
WHERE s.del_flag = 0
ORDER BY s.create_time DESC;`,
		},
		{
			TemplateID:  "builtin_xindongli",
			Name:        "新动力 minio_xindongli_scene_task",
			DatasetType: "xindongli",
			Description: "新动力任务表，parent_key 首段为 tianqixindongli 桶。",
			IsBuiltin:   true,
			SQLText: `SELECT
  x.episode_id AS episode_id,
  x.parent_key AS minio_path,
  COALESCE(NULLIF(x.task_name, ''), 'xindongli') AS task_group,
  concat_ws('/',
    COALESCE(NULLIF(x.task_name, ''), 'xindongli'),
    NULLIF(btrim(COALESCE(x.sub_scene_name, '')), '')
  ) AS parent_dir,
  x.episode_id AS folder_name,
  COALESCE(x.file_size, 0) AS expected_size,
  COALESCE(x.duration, 0) AS duration,
  'xindongli' AS dataset_type,
  x.sn_code,
  x.create_time
FROM public.minio_xindongli_scene_task x
WHERE x.del_flag = 0
ORDER BY x.create_time DESC;`,
		},
	}

	const q = `INSERT OR IGNORE INTO sql_templates (
		template_id, name, dataset_type, sql_text, description, is_builtin, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, 1, ?, ?)`

	for _, tpl := range templates {
		if _, err := s.writeDB.ExecContext(ctx, q,
			tpl.TemplateID, tpl.Name, tpl.DatasetType, tpl.SQLText, tpl.Description, now, now,
		); err != nil {
			return fmt.Errorf("预置 SQL 模板 %s 失败: %w", tpl.TemplateID, err)
		}
	}
	return nil
}
