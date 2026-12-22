# 03 MinIO 核查引擎设计

本册定义一体化集成的 PostgreSQL / MinIO 核查引擎（纯 Go 零 CGO 实现），替代现有 Python 脚本中的 `minio_scanner.py` 与 `video_probe.py`，并在 Web 界面提供实时进度监控与可控调度。

---

## 一、核查边界与两类数据集口径差异

已锁定规则：**仅维护现有两张 PG 核查表**，不新建全局通用核查表；对两张原业务表保持严格只读。

| 对比维度 | 银河2.2 (`galbot_v22`) | 银河2.1 (`kupasi_v21`) |
| :--- | :--- | :--- |
| 原业务表（只读） | `public.minio_galbot_scene_task_jobs` | `public.minio_kupasi_scene_task` |
| 核查结果表（可写） | `public.minio_galbot_scene_task_jobs_check` | `public.minio_kupasi_scene_task_check` |
| `episode_id` 类型 | `int4` | `text` |
| 默认扫描范围 | 扫描全部记录（含 `del_flag = 1` 用于排查 MinIO 残留） | 默认仅扫描 `del_flag = 0`；可勾选 `include_deleted` 一起扫描 |
| MinIO 桶与前缀解析 | 固定桶 `rocp-data`，前缀 = 规范化 `parent_key/`（`AppendEpisode = false`） | **动态多桶修复**：调用 `ResolveBucketAndPrefix` 动态剥离 `parent_key` 首段真实桶名（`kupasi-data`、`industry-zuzhuang`、`industry-lingshou`、`lingdong-data`、`real-data` 等），并幂等拼接 `/{episode_id}/`（`AppendEpisode = true`） |
| `mcap` 统计口径 | 统计以 `.mcap` 结尾（忽略大小写）**且排除 `data.mcap`** 的原始录制文件 | 统计目录内**全部 `.mcap` 文件**（含 `data.mcap`，忽略大小写） |
| 视频统计口径 | 递归统计 `.mp4`、`.mov`、`.mkv`、`.avi` | 递归统计 `.mp4`、`.mov`、`.mkv`、`.avi`（含 `camera/video/` 等子目录） |
| 代表视频选择优先级 | `camera_head_left_color.mp4` > 含 `head_left` > `camera_head_right_color.mp4`/含 `head_right` > `camera_hand_left_color.mp4`/含 `hand_left` > `camera_hand_right_color.mp4`/含 `hand_right` > 其他非空视频 | `camera_head_color.mp4` / `camera_head_left_color.mp4` > 含 `head_left` > 含 `head_color` / `camera_head` > 含 `head_right` > 含 `hand_left` > 含 `hand_right` > 其他非空视频 |
| 状态枚举 | `normal` / `missing_mcap` / `missing_video` / `partial_other` / `empty` / `error` | 同左 |

> 重要历史问题说明：现有 PG 中 `minio_kupasi_scene_task_check` 统计显示 `empty=230520、missing_mcap=67002、error=86、partial_other=1`，其中一部分错误来自旧脚本硬编码 `kupasi-data` 桶导致跨桶路径查空。Go 核查引擎上线后，用户可通过核查中心选择「强制重刷 / 仅重试错误与空目录」对跨桶记录快速校正。

---

## 二、PG 核查表兼容 DDL（幂等初始化）

启动核查任务前幂等执行 `CREATE TABLE IF NOT EXISTS`，完全兼容现有表结构与索引：

- **`public.minio_galbot_scene_task_jobs_check`**：主键 `episode_id int4`，字段包含 `mcap_count int4`、`mcap_size int8`、`video_count int4`、`video_size int8`、`video_duration float8`、`video_source_file varchar(255)`、`total_file_count int4`、`total_size int8`、`check_status varchar(32)`、`error_msg text`、`checked_at timestamp(0)`、`updated_at timestamp(0)`。
- **`public.minio_kupasi_scene_task_check`**：与上述字段一致，仅主键为 `episode_id text`。

### 批量 Upsert SQL 写法
使用 `pgx.Batch` 批量提交（每批默认 `200` 条，单事务提交），避免拼接超长 SQL：

```sql
INSERT INTO public.minio_kupasi_scene_task_check (
  episode_id, mcap_count, mcap_size,
  video_count, video_size, video_duration, video_source_file,
  total_file_count, total_size, check_status, error_msg,
  checked_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NOW())
ON CONFLICT (episode_id) DO UPDATE SET
  mcap_count        = EXCLUDED.mcap_count,
  mcap_size         = EXCLUDED.mcap_size,
  video_count       = EXCLUDED.video_count,
  video_size        = EXCLUDED.video_size,
  video_duration    = EXCLUDED.video_duration,
  video_source_file = EXCLUDED.video_source_file,
  total_file_count  = EXCLUDED.total_file_count,
  total_size        = EXCLUDED.total_size,
  check_status      = EXCLUDED.check_status,
  error_msg         = EXCLUDED.error_msg,
  checked_at        = EXCLUDED.checked_at,
  updated_at        = NOW();
```

---

## 三、纯 Go 零 CGO HTTP Range 视频时长探测器（`internal/videoprobe`）

由于采用 `CGO_ENABLED=0` 单二进制交付，**不依赖 ffmpeg / libav / PyAV**，通过 HTTP Range 仅读取视频文件头/尾数 KB 即可在 `1~5ms` 内完成探测。

### 1. 探测流程
1. 根据数据集适配器规则选取优先级最高且 `Size > 0` 的代表视频（若最高优先级文件为 0 字节，仍选它并记录错误 `代表视频文件大小为0`）。
2. 若后缀为 `.mp4` / `.mov`：调用 `ProbeMP4Duration`。
3. 若后缀为 `.mkv`：调用 `ProbeMKVDuration`。
4. 若解析失败，返回具名错误（`VideoDurationResult.ErrorMsg`），`check_status` 置为 `error`，不影响同批次其他记录。

### 2. MP4 / MOV（ISO-BMFF）解析算法（`mp4_probe.go`）
- **预读策略**：首次发起 `Range: bytes=0-65535`（64KB），覆盖绝大多数 `faststart` 视频。
- **Box 遍历跳转**：
  - 每个 Box 头至少 `8` 字节：`size(uint32 BE)` + `type(4 ASCII)`。
  - 若 `size == 1`，再读取后 `8` 字节作为 `largesize(uint64 BE)`，头部长度变为 `16`。
  - 若 `size == 0`，表示 Box 持续至文件末尾（`fileSize - offset`）。
  - 防死循环保护：最多跳转 `maxBoxHops = 32` 次；`boxSize < headerLen` 立即终止报错。
- **定位 `moov`（兼容头尾两种封装）**：
  - 遇到 `type == "moov"`：若完整落在首次缓存中则零额外请求解析；否则发起 Range 读取 `min(boxSize, 262144)`（256KB）解析子 Box。
  - 遇到 `mdat` 且 `moov` 在文件末尾时：直接通过 `offset += boxSize` 跳到文件尾部（一次 Range 跳转即可到达 `moov`）。
- **解析 `mvhd`**：
  - `version == 0`：payload 偏移 `+12` 读取 `timescale(uint32 BE)`、`+16` 读取 `duration(uint32 BE)`。
  - `version == 1`：payload 偏移 `+20` 读取 `timescale(uint32 BE)`、`+24` 读取 `duration(uint64 BE)`。
  - 时长计算：`round(float64(duration) / float64(timescale) * 1000) / 1000`（保留 3 位小数，需校验 `timescale > 0 && duration > 0`）。

### 3. MKV（Matroska / EBML）解析算法（`mkv_probe.go`）
- **预读策略**：发起 `Range: bytes=0-65535`（64KB）。
- **VINT 变长整数解码**：
  - 首字节统计前导零个数 `n`（`0..7`），总长度 `len = n + 1`；
  - Element ID 保留标志位原样读取；Data Size 需屏蔽首字节最高位标志位。
- **逐层定位**：
  - 顶层寻找 Segment (`0x18538067`) -> 进入其子元素寻找 Info (`0x1549A966`)；
  - 在 `Info` 内解析：
    - TimestampScale (`0x2AD7B1`)：无符号大端整数，默认 `1000000`（纳秒/tick）；
    - Duration (`0x4489`)：IEEE 754 大端浮点数（支持 4 字节 `float32` 与 8 字节 `float64`）；
  - 时长计算：`seconds = duration * float64(timestampScale) / 1e9`，保留 3 位小数。
- **兜底保护**：若 `Info` 位于文件尾部（罕见），扫描 EBML `SeekHead` (`0x114D9B74`) 定位偏移后再发起一次 Range 请求读取。

---

## 四、核查引擎并发架构与任务状态机（`internal/checker/engine.go`）

### 1. 运行模式
- `incremental`：仅扫描核查表中尚不存在的记录（`c.episode_id IS NULL`），可选附加 `OR c.check_status = 'error'` 自动重试历史异常。
- `stale`：扫描未核查、历史 `error`、或 `c.checked_at < NOW() - make_interval(days => $stale_days)` 的记录。
- `force`：按过滤条件（可选 `start_time`、`end_time`、`episode_ids`、`limit`）全量重刷。

### 2. 流式防爆内存与可控停止
- **双 PG 连接职责分离**：
  - `readConn`：开启事务并使用服务端游标（`DECLARE ... CURSOR` 或 `FETCH 2000`），避免一次把 35 万行拉入内存；
  - `writePool`：主协程按 `batch_size`（默认 `200`）收集 Worker Pool 结果后批量 Upsert 落库，同时更新 SQLite `check_jobs` 进度计数。
- **同时只允许运行一个核查任务**：防止同一 PG 核查表并发冲突与打满 MinIO `ListObjectsV2` 元数据压力。
- **暂停 / 优雅停止**：监听 `ctx.Done()`，立即停止派发新记录，等待在途请求完成并把已完成批次提交到 PG，再将 `check_jobs.status` 置为 `STOPPED` 或 `PAUSED`，后续通过 `incremental` 模式天然断点续传。

### 3. 状态判定函数
```go
// EvaluateCheckStatus 根据目录真实对象统计判定核查状态枚举。
func EvaluateCheckStatus(totalFileCount, mcapCount, videoCount int, errMsg string) string {
	if errMsg != "" {
		return "error"
	}
	if totalFileCount == 0 {
		return "empty"
	}
	if mcapCount > 0 && videoCount > 0 {
		return "normal"
	}
	if mcapCount == 0 && videoCount > 0 {
		return "missing_mcap"
	}
	if mcapCount > 0 && videoCount == 0 {
		return "missing_video"
	}
	return "partial_other"
}
```
