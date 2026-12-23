package model

// PgColumnMeta PostgreSQL 单列元数据。
type PgColumnMeta struct {
	Name            string `json:"name"`             // 字段名
	DataType        string `json:"data_type"`        // 字段数据类型
	Nullable        bool   `json:"nullable"`         // 是否允许为空
	OrdinalPosition int    `json:"ordinal_position"` // 列序号
}

// PgTableMeta PostgreSQL 单表及其列元数据。
type PgTableMeta struct {
	Schema        string         `json:"schema"`         // 模式名，默认 public
	Name          string         `json:"name"`           // 表名
	EstimatedRows int64          `json:"estimated_rows"` // pg_class 估算行数
	Columns       []PgColumnMeta `json:"columns"`        // 表字段列表
}

// SqlTemplate SQL 查询模板实体。
type SqlTemplate struct {
	TemplateID  string `json:"template_id"`  // 模板唯一 ID
	Name        string `json:"name"`         // 模板显示名称
	DatasetType string `json:"dataset_type"` // 关联数据集类型
	SQLText     string `json:"sql_text"`     // 完整 SQL 语句
	Description string `json:"description"`  // 模板用途说明
	IsBuiltin   bool   `json:"is_builtin"`   // 是否系统内置模板（不可删除）
	CreatedAt   string `json:"created_at"`   // 创建时间（RFC3339）
	UpdatedAt   string `json:"updated_at"`   // 更新时间（RFC3339）
}

// SaveSqlTemplateRequest 新增或更新自定义 SQL 模板请求。
type SaveSqlTemplateRequest struct {
	TemplateID  string `json:"template_id"`  // 为空则新建，非空则更新自定义模板
	Name        string `json:"name"`         // 模板名称
	DatasetType string `json:"dataset_type"` // 关联数据集类型
	SQLText     string `json:"sql_text"`     // SQL 语句正文
	Description string `json:"description"`  // 模板描述
}

// QuotaOptions SQL 结果流式配额截断条件（0 表示不限制）。
type QuotaOptions struct {
	MaxTotalBytes       int64   `json:"max_total_bytes"`        // 最大累计字节数（基于 expected_size）
	MaxTotalDurationSec float64 `json:"max_total_duration_sec"` // 最大累计时长秒数（基于 duration）
	MaxRowCount         int64   `json:"max_row_count"`          // 最大条数
	SkipEmptyPath       bool    `json:"skip_empty_path"`        // 是否跳过路径为空的记录
}

// SqlPreviewColumn 描述 SQL 预览结果中的单个列。
type SqlPreviewColumn struct {
	Name         string `json:"name"`          // 列名
	DataType     string `json:"data_type"`     // PG 数据类型名称
	ContractRole string `json:"contract_role"` // 契约角色：episode_id/minio_path/bucket/minio_prefix/task_group/parent_dir/folder_name/local_rel_path/expected_size/duration/dataset_type/extra
}

// SqlPreviewCell 描述单个单元格的强类型文本化展示值。
type SqlPreviewCell struct {
	IsNull bool   `json:"is_null"` // 是否为 SQL NULL
	Text   string `json:"text"`    // 格式化后的值字符串
}

// SqlPreviewRequest SQL 预览请求参数。
type SqlPreviewRequest struct {
	SQLText   string       `json:"sql_text"`   // 待预览 SQL
	Page      int          `json:"page"`       // 页码（从 1 开始）
	PageSize  int          `json:"page_size"`  // 每页行数（默认 50，上限 500）
	WithStats bool         `json:"with_stats"` // 是否同步计算满足配额或全量的预估总量
	Quota     QuotaOptions `json:"quota"`      // 可选配额截断条件
}

// SqlPreviewResult SQL 预览响应载荷（禁止使用 map 数组）。
type SqlPreviewResult struct {
	Columns             []SqlPreviewColumn `json:"columns"`               // 列定义列表
	Rows                [][]SqlPreviewCell `json:"rows"`                  // 行数据矩阵
	MissingRequiredCols []string           `json:"missing_required_cols"` // 缺失的必填契约列
	ContractValid       bool               `json:"contract_valid"`        // 是否满足固化清单条件
	EstimatedTotalRows  int64              `json:"estimated_total_rows"`  // 估算命中总行数
	EstimatedTotalBytes int64              `json:"estimated_total_bytes"` // 估算总字节数
	EstimatedDuration   float64            `json:"estimated_duration"`    // 估算总时长（秒）
	ElapsedMs           int64              `json:"elapsed_ms"`            // 查询耗时（毫秒）
	ExecutedSQL         string             `json:"executed_sql"`          // 实际执行 SQL
}

// CommitManifestRequest 将 SQL 查询结果固化为 SQLite 清单的请求参数。
type CommitManifestRequest struct {
	Name        string       `json:"name"`         // 清单名称
	Description string       `json:"description"`  // 备注说明
	SQLText     string       `json:"sql_text"`     // 来源 SQL
	DatasetType string       `json:"dataset_type"` // 可选默认数据集类型
	Quota       QuotaOptions `json:"quota"`        // 流式配额截断条件
}
