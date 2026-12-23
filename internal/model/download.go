package model

// 下载批次状态枚举常量。
const (
	RunStatusPlanning       = "PLANNING"
	RunStatusRunning        = "RUNNING"
	RunStatusPaused         = "PAUSED"
	RunStatusPausedWaitDisk = "PAUSED_WAIT_DISK"
	RunStatusCompleted      = "COMPLETED"
	RunStatusPartialFailed  = "PARTIAL_FAILED"
	RunStatusCancelled      = "CANCELLED"
)

// 单条 episode 下载状态枚举常量。
const (
	ItemStatusPending      = "PENDING"
	ItemStatusDownloading  = "DOWNLOADING"
	ItemStatusCompleted    = "COMPLETED"
	ItemStatusSkippedEmpty = "SKIPPED_EMPTY"
	ItemStatusFailed       = "FAILED"
)

// 单盘运行状态枚举常量。
const (
	DiskStateOnline           = "ONLINE"
	DiskStatePaused           = "PAUSED"
	DiskStateWaitingReconnect = "WAITING_RECONNECT"
	DiskStateOffline          = "OFFLINE"
	DiskStateFull             = "FULL"
)

// CreateDownloadRunRequest 创建下载批次请求参数。
type CreateDownloadRunRequest struct {
	ManifestID        string   `json:"manifest_id"`         // 清单 ID
	RunName           string   `json:"run_name"`            // 批次名称
	DiskUUIDs         []string `json:"disk_uuids"`          // 参与本批次的 SSD UUID（有序）
	DisconnectWaitSec int      `json:"disconnect_wait_sec"` // 掉盘等待秒数（默认 30，0=立即切盘，-1=无限等待）
	AllowPartialStart bool     `json:"allow_partial_start"` // 空间不足时是否仍允许先启动已分配项
}

// DownloadRunSummary 下载执行批次摘要信息。
type DownloadRunSummary struct {
	RunID             string `json:"run_id"`              // 批次 UUID
	ManifestID        string `json:"manifest_id"`         // 来源清单 ID
	ManifestName      string `json:"manifest_name"`       // 来源清单名称
	RunName           string `json:"run_name"`            // 批次名称
	Status            string `json:"status"`              // 批次状态枚举
	DisconnectWaitSec int    `json:"disconnect_wait_sec"` // 掉盘等待原盘恢复秒数
	TotalItems        int64  `json:"total_items"`         // 总条数
	CompletedItems    int64  `json:"completed_items"`     // 已完成条数
	SkippedEmptyItems int64  `json:"skipped_empty_items"` // 空目录跳过条数
	FailedItems       int64  `json:"failed_items"`        // 失败条数
	ExpectedBytes     int64  `json:"expected_bytes"`      // 预估总字节
	DownloadedBytes   int64  `json:"downloaded_bytes"`    // 累计已写字节
	LastError         string `json:"last_error"`          // 最近错误信息
	CreatedAt         string `json:"created_at"`          // 创建时间
	StartedAt         string `json:"started_at"`          // 启动时间
	FinishedAt        string `json:"finished_at"`         // 结束时间
}

// DownloadRunDisk 批次绑定磁盘持久化记录。
type DownloadRunDisk struct {
	ID             int64  `json:"id"`              // 自增主键
	RunID          string `json:"run_id"`          // 所属批次 ID
	DiskUUID       string `json:"disk_uuid"`       // 绑定磁盘 UUID
	Label          string `json:"label"`           // 磁盘备注名（展示用）
	MountPoint     string `json:"mount_point"`     // 运行时挂载点快照
	DataRoot       string `json:"data_root"`       // 实际数据根目录
	PriorityOrder  int    `json:"priority_order"`  // 调度优先级（越小越先选）
	RuntimeState   string `json:"runtime_state"`   // 运行状态枚举
	AssignedItems  int64  `json:"assigned_items"`  // 分配条目数
	CompletedItems int64  `json:"completed_items"` // 完成条目数
	AssignedBytes  int64  `json:"assigned_bytes"`  // 分配预估字节
	WrittenBytes   int64  `json:"written_bytes"`   // 实际写入字节
}

// DownloadRunDetail 单批次详情与绑定磁盘列表。
type DownloadRunDetail struct {
	Run   DownloadRunSummary `json:"run"`   // 批次摘要
	Disks []DownloadRunDisk  `json:"disks"` // 绑定磁盘状态列表
}

// DownloadRunItemView 批次内单条 episode 下载执行明细。
type DownloadRunItemView struct {
	ID                int64   `json:"id"`                  // 自增主键
	RunID             string  `json:"run_id"`              // 所属批次 ID
	ManifestItemID    int64   `json:"manifest_item_id"`    // 清单明细 ID
	EpisodeID         string  `json:"episode_id"`          // 业务 episode_id
	Bucket            string  `json:"bucket"`              // MinIO 桶名
	MinioPrefix       string  `json:"minio_prefix"`        // MinIO 前缀
	TaskGroup         string  `json:"task_group"`          // 分盘亲和分组键
	ParentDir         string  `json:"parent_dir"`          // 本地相对父目录（支持任意多级）
	FolderName        string  `json:"folder_name"`         // 单条记录专属文件夹名
	DatasetType       string  `json:"dataset_type"`        // 数据集类型
	DurationSec       float64 `json:"duration_sec"`        // 时长（秒）
	ExtraMetaJSON     string  `json:"extra_meta_json"`     // 扩展元数据 JSON
	AssignedDiskUUID  string  `json:"assigned_disk_uuid"`  // 当前分配磁盘 UUID
	AssignedDiskLabel string  `json:"assigned_disk_label"` // 当前分配磁盘备注名
	LocalRelPath      string  `json:"local_rel_path"`      // 相对盘数据目录的净化后路径
	Status            string  `json:"status"`              // 执行状态枚举
	FileCount         int     `json:"file_count"`          // 实际拉取文件数
	ExpectedBytes     int64   `json:"expected_bytes"`      // 预估大小
	ActualBytes       int64   `json:"actual_bytes"`        // 实际落盘总字节
	RetryCount        int     `json:"retry_count"`         // 重试次数
	ReassignCount     int     `json:"reassign_count"`      // 掉盘改派次数
	ErrorMsg          string  `json:"error_msg"`           // 最近错误信息
	UpdatedAt         string  `json:"updated_at"`          // 更新时间
}

// DownloadItemFilter 分页查询批次下载明细的过滤条件。
type DownloadItemFilter struct {
	RunID     string // 所属批次 ID
	Status    string // 状态筛选（可选）
	DiskUUID  string // 磁盘筛选（可选）
	TaskGroup string // 任务分组筛选（可选）
	Keyword   string // episode_id 或路径关键字筛选（可选）
	Page      int    // 页码
	PageSize  int    // 每页条数
}

// ReassignResult 强制切盘或改派操作结果。
type ReassignResult struct {
	ReassignedCount int64  `json:"reassigned_count"` // 成功改派到其他健康盘的条目数
	UnassignedCount int64  `json:"unassigned_count"` // 无可用盘挂起待分配条目数
	RunStatus       string `json:"run_status"`       // 改派后的批次状态
}

// RetryFailedResult 重试失败项操作结果。
type RetryFailedResult struct {
	RetriedCount int64 `json:"retried_count"` // 重新入队的失败条目数
}
