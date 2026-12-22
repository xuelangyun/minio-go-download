# 02 SQLite 库表与 PG 查询契约

已完成总纲里程碑与架构目录文档，本册定义 PostgreSQL `minio_event` 多格式业务表映射规则、动态多桶解析算法、标准 SQL 输出列契约、流式配额截断器以及本地 SQLite 全套建表 DDL。

---

## 一、PostgreSQL 真实多格式业务表对照（实测探查）

实测连接 `10.20.100.10:5432/minio_event` 与 MinIO `http://10.20.100.10:9000` 后，已核实的桶列表为：
`ab-ego`、`exo`、`industry-fenjian`、`industry-lingshou`、`industry-zuzhuang`、`kupasi-data`、`lingdong-data`、`lumos`、`market-data`、`real-data`、`review-data`、`rocp-data`、`test-001`、`test-002`、`tianqixindongli`、`xzjd`、`zhenshilmlixiang`。

各业务表路径字段与真实桶映射关系如下：

| 数据集标识 | PG 表名 | 估算行数 | 主键 / ID | 路径字段与 MinIO 拼接规则 | 核查表 |
| :--- | :--- | ---: | :--- | :--- | :--- |
| `galbot_v22`（银河2.2） | `minio_galbot_scene_task_jobs` | ~35.4 万 | `episode_id` (`int4`) | `parent_key` 为 `collect-data/...`；固定桶 **`rocp-data`**，前缀 `parent_key/` | `minio_galbot_scene_task_jobs_check` |
| `kupasi_v21`（银河2.1） | `minio_kupasi_scene_task` | ~28.9 万 | `episode_id` (`text`) | `parent_key` 首段即**真实桶名**（实测含 `kupasi-data` 295672、`industry-zuzhuang` 931、`industry-lingshou` 553、`lingdong-data` 373、`real-data` 80）；剥离首段真实桶名后幂等拼接 `/{episode_id}/` | `minio_kupasi_scene_task_check` |
| `scene_task`（综合表） | `minio_scene_task` | ~23.5 万 | `episode_id` (`text`) | `parent_key` 首段即真实桶名（`rocp-data`/`kupasi-data`/`tianqixindongli`/`lingdong-data`/`industry-zuzhuang`/`industry-lingshou`/`ab-ego`/`real-data`/`review-data`），`data_source` 区分来源 | 无（下载时实时扫描） |
| `xindongli`（新动力） | `minio_xindongli_scene_task` | ~4229 | `episode_id` (`text`) | `parent_key` 首段即桶名 `tianqixindongli` | 无 |
| `lingdong`（灵动） | `minio_lingdong_scene_task` | ~1244 | `episode_id` (`text`) | `parent_key` 首段即桶名 `lingdong-data` | 无 |
| `lumos` | `minio_lumos_scene_task` | ~42 | `episode_id` (`text`) | `parent_key` 首段即桶名 `lumos` | 无 |
| `egoab` | `minio_egoab_task` | ~120 | `episode_id` (`text`) | `parent_key` 首段即桶名 `ab-ego` | 无 |
| `kupasi_img`（图片表） | `minio_kupasi_scene_task_img` | ~2.5 万 | `id` | `bucket` 列独立存放，`parent_path` + `path` 为对象键（非前缀目录，SQL 中可单独适配） | 无 |

### 关键实测缺陷警示
- 银河2.1 样本 `episode_id = 8c8d1b742c2641fbbf98fa644c77c756` 的 `parent_key` 为 `industry-zuzhuang/data_processed/test/output/Factory/Pipe_fittings_connection/assemble_pipeline_supports/`：
  - 若硬编码桶 `kupasi-data` 查询，返回 **0 个对象**（误判为 `empty`）；
  - 正确剥离首段真实桶名 `industry-zuzhuang` 后查询 `data_processed/test/output/.../8c8d1b742c2641fbbf98fa644c77c756/`，可正确列举到 `audio/audio.wav`、`camera/video/camera_head_color.mp4`、`camera/depth/*.mkv` 等真实文件。
- PG 中 `bucket_rocp_data` 等事件表（近 200 万行 JSONB）执行 `LIKE 'prefix/%'` 极慢且桶覆盖不全，**严禁在核查或下载路径中使用 `bucket_*` 事件表作为存在性依据**。

---

## 二、统一动态多桶与前缀解析器（`ResolveBucketAndPrefix`）

所有核查与下载路径统一经过 `internal/minioext/path_resolver.go`，输入为强类型结构体 `PathResolveInput`，输出为 `ResolvedMinioTarget`。

```go
package minioext

import "strings"

// PathResolveInput 统一 MinIO 路径解析入参。
type PathResolveInput struct {
	RawPath        string // SQL 返回的原始 minio_path 或 parent_key
	ExplicitBucket string // 显式指定的桶名（可为空，优先于首段推断）
	DefaultBucket  string // 兜底默认桶名（如银河2.2 为 rocp-data，银河2.1 为 kupasi-data）
	EpisodeID      string // 当前 episode_id（用于必要时拼接末段目录）
	AppendEpisode  bool   // 是否要求末段幂等包含 EpisodeID（银河2.1 为 true，银河2.2 为 false）
}

// ResolvedMinioTarget 解析后的规范 MinIO 桶与前缀。
type ResolvedMinioTarget struct {
	Bucket string // 真实存在的目标 MinIO 桶名
	Prefix string // 不含前导 '/' 且以 '/' 结尾的目录前缀
}

// BucketLookup 提供已存在桶名的快速集合查询（由 ListBuckets TTL 缓存实现）。
type BucketLookup interface {
	HasBucket(name string) bool
}

// ResolveBucketAndPrefix 动态剥离首段真实桶名并幂等拼接 episode_id。
func ResolveBucketAndPrefix(in PathResolveInput, lookup BucketLookup) ResolvedMinioTarget {
	cleaned := strings.Trim(strings.TrimSpace(in.RawPath), "/")
	cleaned = strings.ReplaceAll(cleaned, "\\", "/")
	bucket := strings.TrimSpace(in.ExplicitBucket)

	// 1. 若未显式传桶名，则检查 RawPath 首段是否为 MinIO 中真实存在的桶名
	if bucket == "" && cleaned != "" {
		firstSeg, rest, hasSlash := strings.Cut(cleaned, "/")
		if lookup != nil && lookup.HasBucket(firstSeg) {
			bucket = firstSeg
			if hasSlash {
				cleaned = strings.Trim(rest, "/")
			} else {
				cleaned = ""
			}
		}
	}

	// 2. 若仍未确定桶名则回退到默认桶，并防呆剥离重复的默认桶前缀
	if bucket == "" {
		bucket = strings.TrimSpace(in.DefaultBucket)
	}
	if bucket != "" {
		prefixTag := bucket + "/"
		if strings.HasPrefix(cleaned, prefixTag) {
			cleaned = strings.Trim(strings.TrimPrefix(cleaned, prefixTag), "/")
		} else if cleaned == bucket {
			cleaned = ""
		}
	}

	// 3. 按数据集规则幂等拼接 episode_id（末段已包含时禁止重复拼接）
	ep := strings.Trim(strings.TrimSpace(in.EpisodeID), "/")
	if in.AppendEpisode && ep != "" {
		if cleaned == "" {
			cleaned = ep
		} else if cleaned != ep && !strings.HasSuffix(cleaned, "/"+ep) {
			cleaned = cleaned + "/" + ep
		}
	}

	if cleaned != "" {
		cleaned += "/"
	}
	return ResolvedMinioTarget{
		Bucket: bucket,
		Prefix: cleaned,
	}
}
```

> 说明：在自由 SQL 模式下，若 `minio_path` 已包含 `episode_id`（例如用户在 SQL 中写了 `parent_key || '/' || episode_id`），则 `AppendEpisode` 设为 `false`；若使用银河2.1 原生模板且直接输出 `t.parent_key`，也可直接在 SQL 模板内拼好 `parent_key` + `episode_id` 避免歧义。推荐统一在 SQL 模板中输出完整的 `minio_path`（不含重复斜杠），`ResolveBucketAndPrefix` 仅负责识别剥离真实桶名并规范前缀尾部 `/`。

---

## 三、标准 SQL 输出列契约

无论是内置预设模板还是用户手写自由 SQL，只要 `SELECT` 结果满足以下列契约即可预览、配额抽样并固化为 SQLite 清单。列名匹配大小写不敏感。

| 列名 | 是否必填 | 期望 PG 类型 | 映射用途 |
| :--- | :---: | :--- | :--- |
| `episode_id` | 必填 | `text` / `int4` / `int8`（统一转字符串） | 本地末级目录 `<episode_id>` 及清单内唯一业务标识 |
| `minio_path` | 二选一必填 | `text` / `varchar` | 完整路径（可带桶名首段，如 `rocp-data/collect-data/...` 或 `industry-zuzhuang/.../ep_id`） |
| `bucket` + `minio_prefix` | 二选一必填 | `text` / `varchar` | 显式拆分桶名与对象前缀（优先级高于 `minio_path`） |
| `task_group` | 可选 | `text` / `varchar` | 本地一级分组目录 `<任务分组名>` 及同盘亲和调度分组键；为空时默认使用清单名称或 `default` |
| `sub_task_group` | 可选 | `text` / `varchar` | 本地二级分组目录 `<可选 路径小任务区分>`；为空时**自动省略该层目录** |
| `expected_size` | 可选 | `int8` / `numeric` | 预估字节大小（用于配额截断器、分盘预演容量规划与进度估算，缺失时默认为 `0`） |
| `duration` | 可选 | `float8` / `numeric` | 预估视频时长秒数（用于按时长配额截断与界面统计） |
| `dataset_type` | 可选 | `text` / `varchar` | 数据格式标识（如 `galbot_v22`、`kupasi_v21`、`xindongli` 等） |
| 其他任意列 | 可选 | 任意可序列化类型 | 自动编码为 JSON 字符串存入 `manifest_items.extra_meta_json`，随盘 CSV 导出时可选展示 |

### 自由 SQL 安全校验规则（`internal/query/validator.go`）
1. 去除首尾空白及末尾单个 `;` 后，禁止出现未在字符串字面量内的额外 `;`（防多语句注入）；
2. 仅允许以 `SELECT` 或 `WITH` 开头（忽略前导 SQL 注释 `--` / `/* */`）；
3. 禁止在执行事务外运行，强制执行：
   ```sql
   BEGIN TRANSACTION READ ONLY;
   SET LOCAL statement_timeout = '30s';
   -- 执行查询
   ROLLBACK;
   ```
4. 预览模式统一在外层包裹 `SELECT * FROM (<user_sql>) AS _sub LIMIT $1 OFFSET $2`，确保不会拉爆内存；
5. 保存清单时若开启配额截断器，采用**服务端流式读取**（逐行累加，达标立即 `rows.Close()` 取消查询）。

---

## 四、流式配额截断器（`internal/query/quota.go`）

用于常见需求：“帮我从银河2.2 查询条件里凑够 500GB 或 20 小时的数据”。

```go
// QuotaOptions 定义 SQL 结果流式配额截断条件（0 表示不限制）。
type QuotaOptions struct {
	MaxTotalBytes       int64   // 最大累计字节数（基于 expected_size）
	MaxTotalDurationSec float64 // 最大累计时长秒数（基于 duration）
	MaxRowCount         int64   // 最大条数
	SkipEmptyPath       bool    // 是否跳过路径为空的记录（默认 true）
}
```
截断规则：
- 遍历 PG 结果行时，任一已配置上限达到或下一条加入后超过上限（`MaxTotalBytes > 0 && curBytes + rowSize > MaxTotalBytes`），即刻停止追加；
- **首条例外**：如果当前尚未接收任何记录，且单条记录本身大于 `MaxTotalBytes`，可按策略允许放行该条或跳过（默认放行避免返回空集并在汇总中提示）；
- 同一 `episode_id` 在同一清单内去重（按 `manifest_id + episode_id + minio_prefix` 或 `manifest_id + bucket + minio_prefix` 唯一约束，重复行跳过并计入 `duplicate_skipped` 提示）。

---

## 五、内置预设 SQL 模板（系统启动时幂等写入 `sql_templates`）

### 模板 1：银河2.2（仅正常且完整核查记录）
```sql
SELECT
  j.episode_id::text AS episode_id,
  'rocp-data' AS bucket,
  j.parent_key AS minio_prefix,
  COALESCE(NULLIF(j.task_name, ''), j.job_id::text, 'galbot_v22') AS task_group,
  COALESCE(j.job_id::text, '') AS sub_task_group,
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
ORDER BY j.create_time DESC;
```

### 模板 2：银河2.1（兼容多桶动态首段 + 拼接 `episode_id`）
```sql
SELECT
  t.episode_id AS episode_id,
  CASE
    WHEN rtrim(t.parent_key, '/') LIKE '%/' || t.episode_id
      THEN rtrim(t.parent_key, '/')
    ELSE rtrim(t.parent_key, '/') || '/' || t.episode_id
  END AS minio_path,
  COALESCE(NULLIF(t.task_name, ''), NULLIF(t.english_task_name, ''), 'kupasi_v21') AS task_group,
  COALESCE(NULLIF(t.sub_scene_name, ''), '') AS sub_task_group,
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
ORDER BY t.create_time DESC;
```

### 模板 3：综合表 `minio_scene_task`
```sql
SELECT
  s.episode_id AS episode_id,
  s.parent_key AS minio_path,
  COALESCE(NULLIF(s.task_name, ''), s.data_source, 'scene_task') AS task_group,
  COALESCE(NULLIF(s.sub_scene_name, ''), '') AS sub_task_group,
  COALESCE(s.file_size, 0) AS expected_size,
  COALESCE(s.video_duration, 0) AS duration,
  COALESCE(s.data_source, 'scene_task') AS dataset_type,
  s.scene_name,
  s.sn_code,
  s.create_time
FROM public.minio_scene_task s
WHERE s.del_flag = 0
ORDER BY s.create_time DESC;
```

### 模板 4：新动力 `minio_xindongli_scene_task`
```sql
SELECT
  x.episode_id AS episode_id,
  x.parent_key AS minio_path,
  COALESCE(NULLIF(x.task_name, ''), 'xindongli') AS task_group,
  COALESCE(NULLIF(x.sub_scene_name, ''), '') AS sub_task_group,
  COALESCE(x.file_size, 0) AS expected_size,
  COALESCE(x.duration, 0) AS duration,
  'xindongli' AS dataset_type,
  x.sn_code,
  x.create_time
FROM public.minio_xindongli_scene_task x
WHERE x.del_flag = 0
ORDER BY x.create_time DESC;
```

---

## 六、本地 SQLite 全套建表 DDL 与 WAL 并发规范

### 1. 读写连接隔离原则（彻底避免 `SQLITE_BUSY`）
- 打开 DSN 附加参数：
  - 写连接池 `writeDB`：`MaxOpenConns(1)`、`MaxIdleConns(1)`，初始化执行：
    ```sql
    PRAGMA journal_mode = WAL;
    PRAGMA synchronous = NORMAL;
    PRAGMA busy_timeout = 10000;
    PRAGMA foreign_keys = ON;
    PRAGMA temp_store = MEMORY;
    ```
  - 读连接池 `readDB`：`MaxOpenConns(4)`，初始化附加 `PRAGMA query_only = ON;` 与 `PRAGMA busy_timeout = 5000;`。
- 下载器汇报进度时**禁止逐字节写 SQLite**，进度与速率驻留内存原子计数器供 SSE 每 `500ms` 读取；仅在 `episode` 状态切换（如 `PENDING -> DOWNLOADING -> COMPLETED/FAILED/SKIPPED_EMPTY/REASSIGNED`）时按小事务批量提交到 `writeDB`。

### 2. 完整 SQLite Schema（`internal/sqlite/schema.sql`）

```sql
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

-- 5. 数据集清单明细表（不可变快照，可反复被多个 download_run 引用）
CREATE TABLE IF NOT EXISTS manifest_items (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  manifest_id     TEXT NOT NULL,               -- 所属清单 ID
  episode_id      TEXT NOT NULL,               -- 业务 episode_id
  bucket          TEXT NOT NULL,               -- 已解析的真实 MinIO 桶名
  minio_prefix    TEXT NOT NULL,               -- 已规范化的 MinIO 前缀（以 '/' 结尾）
  task_group      TEXT NOT NULL,               -- 一级目录分组名与同盘亲和分组键
  sub_task_group  TEXT NOT NULL DEFAULT '',    -- 二级可选目录分组名（为空则省略该层）
  expected_size   INTEGER NOT NULL DEFAULT 0,  -- 预估字节大小
  duration_sec    REAL NOT NULL DEFAULT 0,     -- 预估时长（秒）
  dataset_type    TEXT NOT NULL DEFAULT '',    -- 数据格式标识
  extra_meta_json TEXT NOT NULL DEFAULT '{}',  -- SQL 返回的其他扩展列 JSON
  FOREIGN KEY (manifest_id) REFERENCES manifests(manifest_id) ON DELETE CASCADE,
  UNIQUE (manifest_id, bucket, minio_prefix)
);
CREATE INDEX IF NOT EXISTS idx_manifest_items_mid_group
  ON manifest_items (manifest_id, task_group);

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

-- 9. 批次单条 episode 下载执行状态表
CREATE TABLE IF NOT EXISTS download_run_items (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id            TEXT NOT NULL,             -- 所属批次
  manifest_item_id  INTEGER NOT NULL,          -- 对应清单明细 ID
  episode_id        TEXT NOT NULL,             -- 冗余方便查询展示
  bucket            TEXT NOT NULL,             -- MinIO 桶
  minio_prefix      TEXT NOT NULL,             -- MinIO 前缀
  task_group        TEXT NOT NULL,             -- 一级目录
  sub_task_group    TEXT NOT NULL DEFAULT '',  -- 二级可选目录
  assigned_disk_uuid TEXT NOT NULL DEFAULT '', -- 当前分配的 SSD disk_uuid
  local_rel_path    TEXT NOT NULL DEFAULT '',  -- 相对盘数据目录的净化后路径
  status            TEXT NOT NULL,             -- PENDING/DOWNLOADING/COMPLETED/SKIPPED_EMPTY/FAILED
  file_count        INTEGER NOT NULL DEFAULT 0,-- 实际拉取到的文件数量
  expected_bytes    INTEGER NOT NULL DEFAULT 0,-- 预估大小
  actual_bytes      INTEGER NOT NULL DEFAULT 0,-- 实际落盘总字节
  retry_count       INTEGER NOT NULL DEFAULT 0,-- 重试次数
  reassign_count    INTEGER NOT NULL DEFAULT 0,-- 掉盘改派次数
  error_msg         TEXT NOT NULL DEFAULT '',  -- 最近错误信息
  updated_at        TEXT NOT NULL,
  UNIQUE (run_id, manifest_item_id),
  FOREIGN KEY (run_id) REFERENCES download_runs(run_id) ON DELETE CASCADE,
  FOREIGN KEY (manifest_item_id) REFERENCES manifest_items(id)
);
CREATE INDEX IF NOT EXISTS idx_run_items_dispatch
  ON download_run_items (run_id, status, assigned_disk_uuid);
CREATE INDEX IF NOT EXISTS idx_run_items_group
  ON download_run_items (run_id, task_group);
```
