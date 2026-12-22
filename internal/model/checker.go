package model

// 核查数据集类型常量。
const (
	DatasetGalbotV22 = "galbot_v22"
	DatasetKupasiV21 = "kupasi_v21"
)

// 核查模式常量。
const (
	CheckModeIncremental = "incremental"
	CheckModeStale       = "stale"
	CheckModeForce       = "force"
)

// 核查任务运行状态常量。
const (
	CheckJobRunning   = "RUNNING"
	CheckJobPaused    = "PAUSED"
	CheckJobCompleted = "COMPLETED"
	CheckJobStopped   = "STOPPED"
	CheckJobFailed    = "FAILED"
)

// CheckerTableStats 单张 PG 核查表当前各状态计数统计。
type CheckerTableStats struct {
	DatasetType  string `json:"dataset_type"`  // 数据集类型（galbot_v22 / kupasi_v21）
	TableName    string `json:"table_name"`    // PG 核查表名称
	SourceTotal  int64  `json:"source_total"`  // 原业务表记录总数
	TotalChecked int64  `json:"total_checked"` // 核查表已记录总数
	NormalCount  int64  `json:"normal_count"`  // normal 正常数
	MissingMcap  int64  `json:"missing_mcap"`  // missing_mcap 缺 mcap 数
	MissingVideo int64  `json:"missing_video"` // missing_video 缺视频数
	PartialOther int64  `json:"partial_other"` // partial_other 仅其他文件数
	EmptyCount   int64  `json:"empty_count"`   // empty 空目录数
	ErrorCount   int64  `json:"error_count"`   // error 异常数
}

// CheckJobSummary 本地 SQLite check_jobs 核查任务摘要。
type CheckJobSummary struct {
	CheckJobID     string `json:"check_job_id"`    // 核查任务 UUID
	DatasetType    string `json:"dataset_type"`    // 数据集类型（galbot_v22 / kupasi_v21）
	Mode           string `json:"mode"`            // 核查模式（incremental / stale / force）
	StaleDays      int    `json:"stale_days"`      // stale 模式复检阈值天数
	IncludeDeleted bool   `json:"include_deleted"` // 银河2.1 是否包含 del_flag=1
	RetryErrors    bool   `json:"retry_errors"`    // 是否重试历史 error 记录
	Workers        int    `json:"workers"`         // 并发核查线程数
	BatchSize      int    `json:"batch_size"`      // 每批写入 PG 的记录数
	StartTime      string `json:"start_time"`      // 可选起始时间筛选
	EndTime        string `json:"end_time"`        // 可选截止时间筛选
	LimitCount     int64  `json:"limit_count"`     // 最多扫描条数（0 表示不限制）
	Status         string `json:"status"`          // 任务状态
	TotalTarget    int64  `json:"total_target"`    // 目标待核查总数
	ScannedCount   int64  `json:"scanned_count"`   // 已完成核查数
	NormalCount    int64  `json:"normal_count"`    // normal 计数
	MissingMcap    int64  `json:"missing_mcap"`    // missing_mcap 计数
	MissingVideo   int64  `json:"missing_video"`   // missing_video 计数
	PartialOther   int64  `json:"partial_other"`   // partial_other 计数
	EmptyCount     int64  `json:"empty_count"`     // empty 计数
	ErrorCount     int64  `json:"error_count"`     // error 计数
	LastError      string `json:"last_error"`      // 最近一次任务级错误
	StartedAt      string `json:"started_at"`      // 启动时间
	FinishedAt     string `json:"finished_at"`     // 结束时间
}

// StartCheckJobRequest 启动 PG 核查任务请求参数。
type StartCheckJobRequest struct {
	DatasetType    string   `json:"dataset_type"`    // 数据集类型：galbot_v22 / kupasi_v21
	Mode           string   `json:"mode"`            // 模式：incremental / stale / force
	StaleDays      int      `json:"stale_days"`      // stale 模式天数（默认 7）
	IncludeDeleted bool     `json:"include_deleted"` // 银河2.1 是否包含 del_flag=1
	RetryErrors    bool     `json:"retry_errors"`    // 是否重试历史 error 记录
	RetryEmpty     bool     `json:"retry_empty"`     // 是否同时重试历史 empty 记录（用于跨桶修复）
	Workers        int      `json:"workers"`         // 并发工作协程数（默认 12）
	BatchSize      int      `json:"batch_size"`      // 批量 Upsert 大小（默认 200）
	StartTime      string   `json:"start_time"`      // 可选过滤起始时间
	EndTime        string   `json:"end_time"`        // 可选过滤截止时间
	LimitCount     int64    `json:"limit_count"`     // 可选扫描条数上限（0 不限制）
	EpisodeIDs     []string `json:"episode_ids"`     // 可选定向重刷 episode_id 列表
}
