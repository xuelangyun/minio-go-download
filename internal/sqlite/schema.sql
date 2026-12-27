-- 1. 全局运行时配置表（所有运行时配置统一由 SQLite 持久化控制）
CREATE TABLE IF NOT EXISTS app_settings (
  setting_key   TEXT PRIMARY KEY,              -- 配置键，如 pg_config / minio_config / download_tuning
  setting_value TEXT NOT NULL,                 -- 强类型 JSON 序列化值
  updated_at    TEXT NOT NULL                  -- RFC3339 更新时间
);

-- 2. SQL 查询模板库
CREATE TABLE IF NOT EXISTS sql_templates (
  template_id   TEXT PRIMARY KEY,              -- 模板 UUID 或内置固定 ID
  name          TEXT NOT NULL,                 -- 模板显示名称
  dataset_type  TEXT NOT NULL DEFAULT '',      -- 关联数据集类型
  sql_text      TEXT NOT NULL,                 -- 完整 SQL 语句
  description   TEXT NOT NULL DEFAULT '',      -- 模板说明
  is_builtin    INTEGER NOT NULL DEFAULT 0,    -- 1=内置模板（仅允许另存不可删除）
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);

-- 3. 本地数据核查任务历史表（记录银河2.1/2.2 核查批次进度）
CREATE TABLE IF NOT EXISTS check_jobs (
  check_job_id     TEXT PRIMARY KEY,           -- 核查任务 UUID
  dataset_type     TEXT NOT NULL,              -- galbot_v22 / kupasi_v21
  mode             TEXT NOT NULL,              -- incremental / stale / force
  stale_days       INTEGER NOT NULL DEFAULT 7, -- stale 模式复检阈值天数
  include_deleted  INTEGER NOT NULL DEFAULT 0, -- 银河2.1 是否包含 del_flag=1
  retry_errors     INTEGER NOT NULL DEFAULT 1, -- 是否重试历史 error 记录
  workers          INTEGER NOT NULL DEFAULT 12,-- 并发核查线程数
  batch_size       INTEGER NOT NULL DEFAULT 200,
  start_time       TEXT NOT NULL DEFAULT '',   -- 可选过滤起始时间
  end_time         TEXT NOT NULL DEFAULT '',   -- 可选过滤截止时间
  limit_count      INTEGER NOT NULL DEFAULT 0, -- 0 表示不限制
  status           TEXT NOT NULL,              -- RUNNING/PAUSED/COMPLETED/STOPPED/FAILED
  total_target     INTEGER NOT NULL DEFAULT 0,
  scanned_count    INTEGER NOT NULL DEFAULT 0,
  normal_count     INTEGER NOT NULL DEFAULT 0,
  missing_mcap     INTEGER NOT NULL DEFAULT 0,
  missing_video    INTEGER NOT NULL DEFAULT 0,
  partial_other    INTEGER NOT NULL DEFAULT 0,
  empty_count      INTEGER NOT NULL DEFAULT 0,
  error_count      INTEGER NOT NULL DEFAULT 0,
  last_error       TEXT NOT NULL DEFAULT '',
  started_at       TEXT NOT NULL,
  finished_at      TEXT NOT NULL DEFAULT ''
);

-- 4. 数据集清单快照表（1:N 复用核心表）
CREATE TABLE IF NOT EXISTS manifests (
  manifest_id         TEXT PRIMARY KEY,        -- 清单 UUID
  name                TEXT NOT NULL,           -- 清单名称
  description         TEXT NOT NULL DEFAULT '',-- 备注说明
  source_sql          TEXT NOT NULL,           -- 生成该清单时执行的原始 SQL
  quota_json          TEXT NOT NULL DEFAULT '',-- 截断配额 JSON（QuotaOptions）
  dataset_type        TEXT NOT NULL DEFAULT '',-- 主数据集类型
  total_items         INTEGER NOT NULL DEFAULT 0,
  total_groups        INTEGER NOT NULL DEFAULT 0,
  total_expected_size INTEGER NOT NULL DEFAULT 0,
  total_duration_sec  REAL NOT NULL DEFAULT 0,
  created_at          TEXT NOT NULL,
  updated_at          TEXT NOT NULL
);

-- 5. 数据集清单明细表（不可变快照，业务标识、分盘亲和键与本地目录结构彻底分离）
CREATE TABLE IF NOT EXISTS manifest_items (
  id              INTEGER PRIMARY KEY,
  manifest_id     TEXT NOT NULL,               -- 所属清单 ID
  episode_id      TEXT NOT NULL,               -- 业务记录原始 ID（纯溯源标识，不强制充当文件夹名）
  bucket          TEXT NOT NULL,               -- 已解析的真实 MinIO 桶名
  minio_prefix    TEXT NOT NULL,               -- 已规范化的 MinIO 前缀（以 '/' 结尾）
  task_group      TEXT NOT NULL,               -- 分盘亲和分组键（同组优先落同一块磁盘，不强制耦合目录层级）
  parent_dir      TEXT NOT NULL DEFAULT '',    -- 本地相对父目录（支持任意多级 '/' 分隔，留空表示直接置于盘数据根目录）
  folder_name     TEXT NOT NULL,               -- 单条记录专属文件夹名（净化后的单段目录名）
  local_rel_path  TEXT NOT NULL,               -- 规范化后的最终本地相对路径（<parent_dir>/<folder_name>）
  expected_size   INTEGER NOT NULL DEFAULT 0,  -- 预估字节大小
  duration_sec    REAL NOT NULL DEFAULT 0,     -- 预估时长（秒）
  dataset_type    TEXT NOT NULL DEFAULT '',    -- 数据格式标识
  extra_meta_json TEXT NOT NULL DEFAULT '{}',  -- SQL 返回的其他扩展列 JSON
  FOREIGN KEY (manifest_id) REFERENCES manifests(manifest_id) ON DELETE CASCADE,
  UNIQUE (manifest_id, bucket, minio_prefix),
  UNIQUE (manifest_id, local_rel_path)
);
CREATE INDEX IF NOT EXISTS idx_manifest_items_mid_group
  ON manifest_items (manifest_id, task_group, expected_size, id);

-- 6. 已注册 SSD 磁盘台账表
CREATE TABLE IF NOT EXISTS registered_disks (
  disk_uuid       TEXT PRIMARY KEY,            -- 写入盘根 .minio_dl_disk.json 的唯一 UUID
  label           TEXT NOT NULL,               -- 人工备注名称，如 "SSD-A(4T)"
  mount_point     TEXT NOT NULL,               -- 最近一次识别到的挂载点（Win 盘符或 Linux 路径）
  data_subdir     TEXT NOT NULL DEFAULT 'minio_data', -- 盘内数据根目录相对名
  reserve_bytes   INTEGER NOT NULL DEFAULT 5368709120, -- 安全预留空间（默认 5GB）
  max_concurrency INTEGER NOT NULL DEFAULT 3,  -- 单盘并发文件写流数（建议 2~4）
  last_speed_mbps REAL NOT NULL DEFAULT 0,     -- 最近一次顺序写测速值（MB/s）
  enabled         INTEGER NOT NULL DEFAULT 1,  -- 1=参与下载调度
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL
);

-- 7. 下载执行批次表（同一 manifest 可创建多个独立 run，反复烧录新 SSD）
CREATE TABLE IF NOT EXISTS download_runs (
  run_id                TEXT PRIMARY KEY,      -- 下载批次 UUID
  manifest_id           TEXT NOT NULL,         -- 来源清单 ID
  run_name              TEXT NOT NULL,         -- 批次名称，如 "客户交付盘批次03"
  status                TEXT NOT NULL,         -- PLANNING/RUNNING/PAUSED/PAUSED_WAIT_DISK/COMPLETED/PARTIAL_FAILED/CANCELLED
  disconnect_wait_sec   INTEGER NOT NULL DEFAULT 30, -- 掉盘等待原盘恢复秒数（0=立即切盘, -1=无限等待）
  total_items           INTEGER NOT NULL DEFAULT 0,
  completed_items       INTEGER NOT NULL DEFAULT 0,
  skipped_empty_items   INTEGER NOT NULL DEFAULT 0,
  failed_items          INTEGER NOT NULL DEFAULT 0,
  expected_bytes        INTEGER NOT NULL DEFAULT 0,
  downloaded_bytes      INTEGER NOT NULL DEFAULT 0,
  last_error            TEXT NOT NULL DEFAULT '',
  created_at            TEXT NOT NULL,
  started_at            TEXT NOT NULL DEFAULT '',
  finished_at           TEXT NOT NULL DEFAULT '',
  FOREIGN KEY (manifest_id) REFERENCES manifests(manifest_id)
);
CREATE INDEX IF NOT EXISTS idx_download_runs_manifest
  ON download_runs (manifest_id);

-- 8. 批次绑定磁盘快照表
CREATE TABLE IF NOT EXISTS download_run_disks (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id          TEXT NOT NULL,               -- 所属批次
  disk_uuid       TEXT NOT NULL,               -- 绑定磁盘 UUID
  mount_point     TEXT NOT NULL,               -- 运行时挂载点快照
  data_root       TEXT NOT NULL,               -- 实际数据根目录 <mount>/<data_subdir>
  priority_order  INTEGER NOT NULL DEFAULT 0,  -- 调度优先级（越小越先选）
  runtime_state   TEXT NOT NULL DEFAULT 'ONLINE', -- ONLINE/WAITING_RECONNECT/OFFLINE/FULL
  assigned_items  INTEGER NOT NULL DEFAULT 0,
  completed_items INTEGER NOT NULL DEFAULT 0,
  assigned_bytes  INTEGER NOT NULL DEFAULT 0,
  written_bytes   INTEGER NOT NULL DEFAULT 0,
  UNIQUE (run_id, disk_uuid),
  FOREIGN KEY (run_id) REFERENCES download_runs(run_id) ON DELETE CASCADE
);

-- 9. 批次单条 episode 下载执行状态表（瘦身结构：静态元数据通过 manifest_item_id 关联 manifest_items，降低 15 万+ 行创建/删除写放大）
CREATE TABLE IF NOT EXISTS download_run_items (
  id                 INTEGER PRIMARY KEY,
  run_id             TEXT NOT NULL,             -- 所属批次
  manifest_item_id   INTEGER NOT NULL,          -- 对应清单明细 ID
  assigned_disk_uuid TEXT NOT NULL DEFAULT '',  -- 当前分配的磁盘 disk_uuid
  status             TEXT NOT NULL,             -- PENDING/DOWNLOADING/COMPLETED/SKIPPED_EMPTY/FAILED
  file_count         INTEGER NOT NULL DEFAULT 0,-- 实际拉取到的文件数量
  expected_bytes     INTEGER NOT NULL DEFAULT 0,-- 预估大小
  actual_bytes       INTEGER NOT NULL DEFAULT 0,-- 实际落盘总字节
  retry_count        INTEGER NOT NULL DEFAULT 0,-- 重试次数
  reassign_count     INTEGER NOT NULL DEFAULT 0,-- 掉盘改派次数
  error_msg          TEXT NOT NULL DEFAULT '',  -- 最近错误信息
  updated_at         TEXT NOT NULL,
  UNIQUE (run_id, manifest_item_id),
  FOREIGN KEY (run_id) REFERENCES download_runs(run_id) ON DELETE CASCADE,
  FOREIGN KEY (manifest_item_id) REFERENCES manifest_items(id)
);
CREATE INDEX IF NOT EXISTS idx_run_items_dispatch
  ON download_run_items (run_id, status, assigned_disk_uuid, id);
CREATE INDEX IF NOT EXISTS idx_run_items_disk_stats
  ON download_run_items (run_id, assigned_disk_uuid, status, expected_bytes, actual_bytes);
CREATE INDEX IF NOT EXISTS idx_run_items_manifest_item
  ON download_run_items (manifest_item_id);

-- 10. 盘间任务归类移动审计表（记录单条 episode 跨盘归类轨迹，支撑批次核对与防重复校验）
CREATE TABLE IF NOT EXISTS consolidation_move_logs (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id         TEXT NOT NULL,               -- 归类作业 UUID
  run_id         TEXT NOT NULL,               -- 所属下载批次 ID
  run_item_id    INTEGER NOT NULL,            -- download_run_items 主键 ID
  task_group     TEXT NOT NULL,               -- 任务分组名
  local_rel_path TEXT NOT NULL,               -- 盘内相对目录路径
  src_disk_uuid  TEXT NOT NULL,               -- 移出源盘 UUID
  dst_disk_uuid  TEXT NOT NULL,               -- 移入目标盘 UUID
  file_count     INTEGER NOT NULL DEFAULT 0,  -- 移动文件数
  actual_bytes   INTEGER NOT NULL DEFAULT 0,  -- 移动实际字节数
  moved_at       TEXT NOT NULL,               -- 完成时间 RFC3339
  FOREIGN KEY (run_id) REFERENCES download_runs(run_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_consolidation_logs_run_disks
  ON consolidation_move_logs (run_id, src_disk_uuid, dst_disk_uuid);
