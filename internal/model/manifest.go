package model

// ManifestSummary SQLite 数据集清单摘要。
type ManifestSummary struct {
	ManifestID        string  `json:"manifest_id"`         // 清单 UUID
	Name              string  `json:"name"`                // 清单名称
	Description       string  `json:"description"`         // 备注说明
	SourceSQL         string  `json:"source_sql"`          // 生成清单的原始 SQL
	QuotaJSON         string  `json:"quota_json"`          // 截断配额 JSON 字符串
	DatasetType       string  `json:"dataset_type"`        // 主数据集类型
	TotalItems        int64   `json:"total_items"`         // 清单总 episode 数
	TotalGroups       int64   `json:"total_groups"`        // 任务分组数
	TotalExpectedSize int64   `json:"total_expected_size"` // 预估总字节大小
	TotalDurationSec  float64 `json:"total_duration_sec"`  // 预估总时长（秒）
	DuplicateSkipped  int64   `json:"duplicate_skipped"`   // 固化时去重跳过的重复记录数
	RunCount          int64   `json:"run_count"`           // 关联历史下载批次数
	CreatedAt         string  `json:"created_at"`          // 创建时间（RFC3339）
	UpdatedAt         string  `json:"updated_at"`          // 更新时间（RFC3339）
}

// ManifestGroupStat 单个 task_group 在清单中的分布统计。
type ManifestGroupStat struct {
	TaskGroup     string  `json:"task_group"`     // 任务分组名
	ItemCount     int64   `json:"item_count"`     // 组内 episode 条数
	ExpectedBytes int64   `json:"expected_bytes"` // 组内预估总字节
	DurationSec   float64 `json:"duration_sec"`   // 组内预估总时长（秒）
}

// ManifestGroupPlanStat 分盘预演与创建批次所需的按组聚合轻量统计。
type ManifestGroupPlanStat struct {
	TaskGroup     string // 任务分组名
	ItemCount     int64  // 组内 episode 条数
	ExpectedBytes int64  // 组内预估总字节（非负）
	FirstItemID   int64  // 组内最小 manifest_items.id，用于保序
}

// ManifestItemLite 仅包含分盘溢出拆组所需的轻量字段，避免全量加载大文本列。
type ManifestItemLite struct {
	ID           int64 // manifest_items.id
	ExpectedSize int64 // 预估字节大小（非负）
}

// ManifestDetail 清单详情及 task_group 分布汇总。
type ManifestDetail struct {
	ManifestSummary
	Groups []ManifestGroupStat `json:"groups"` // 各任务分组统计列表
}

// ManifestItem 清单内单条不可变下载记录快照（业务标识、亲和分组与本地目录结构分离）。
type ManifestItem struct {
	ID            int64   `json:"id"`              // 自增主键
	ManifestID    string  `json:"manifest_id"`     // 所属清单 ID
	EpisodeID     string  `json:"episode_id"`      // 业务记录原始 ID（纯溯源标识）
	Bucket        string  `json:"bucket"`          // 已解析的真实 MinIO 桶名
	MinioPrefix   string  `json:"minio_prefix"`    // 已规范化的 MinIO 前缀（以 '/' 结尾）
	TaskGroup     string  `json:"task_group"`      // 分盘亲和分组键（不强制耦合本地目录）
	ParentDir     string  `json:"parent_dir"`      // 本地相对父目录（支持任意多级 '/' 分隔，留空无父目录）
	FolderName    string  `json:"folder_name"`     // 单条记录专属文件夹名（净化后的单段目录名）
	LocalRelPath  string  `json:"local_rel_path"`  // 规范化后的最终本地相对路径（<parent_dir>/<folder_name>）
	ExpectedSize  int64   `json:"expected_size"`   // 预估字节大小
	DurationSec   float64 `json:"duration_sec"`    // 预估时长（秒）
	DatasetType   string  `json:"dataset_type"`    // 数据格式标识
	ExtraMetaJSON string  `json:"extra_meta_json"` // SQL 扩展列 JSON 字符串
}

// UpdateManifestRequest 修改清单名称与描述的请求体。
type UpdateManifestRequest struct {
	Name        string `json:"name"`        // 新清单名称
	Description string `json:"description"` // 新备注描述
}
