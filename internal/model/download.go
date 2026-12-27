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

// ResumeRunRequest 恢复下载批次或换盘重分配请求参数（可选，空请求体向后兼容）。
type ResumeRunRequest struct {
	// DiskUUIDs 显式指定要追加或重新激活参与重分配的磁盘 UUID 列表（有序）。
	// 为 nil 时沿用旧行为；显式传入时严格仅处理该列表中的盘，绝不自动拉入未勾选的其他在线盘。
	DiskUUIDs []string `json:"disk_uuids"`
	// RebalanceOversubscribed 为 true 时，会按各在线盘当前真实剩余空间修剪超配盘尾部的未下载 PENDING 队列，
	// 将超出容量的待下条目重分配到新盘/空余盘或退回待分配（不影响已完成与正在下载的在途条目）。
	RebalanceOversubscribed bool `json:"rebalance_oversubscribed,omitempty"`
}

// RemoveDiskRequest 人工将指定磁盘移出当前批次并改派的请求参数（空请求体向后兼容，默认仅移出未完成项）。
type RemoveDiskRequest struct {
	// DeleteCompletedData 为 true 时，在物理删除本批次该盘上已完成的数据目录与随盘 CSV 后，
	// 将已完成/空跳过/失败项一并重置为 PENDING 并改派到其他健康盘（或挂起等待加盘）。
	DeleteCompletedData bool `json:"delete_completed_data"`
}

// RemoveDiskItemPreview 移出前待核对的已完成数据目录预览项。
type RemoveDiskItemPreview struct {
	ItemID           int64  `json:"item_id"`                       // download_run_items 主键 ID
	EpisodeID        string `json:"episode_id"`                    // 业务 episode_id
	LocalRelPath     string `json:"local_rel_path"`                // 相对盘数据目录的路径
	FullPath         string `json:"full_path"`                     // 物理磁盘完整目录路径
	FileCount        int    `json:"file_count"`                    // 文件数
	ActualBytes      int64  `json:"actual_bytes"`                  // 已落盘字节
	ExistsOnDisk     bool   `json:"exists_on_disk"`                // 物理目录当前是否存在
	SharedByOtherRun bool   `json:"shared_by_other_run,omitempty"` // 同盘其他未取消批次也引用该目录（勾选删除时自动保留物理文件防误删）
}

// RemoveDiskPreview 移出磁盘前的待影响数据汇总与待删目录核对预览。
type RemoveDiskPreview struct {
	RunID               string                  `json:"run_id"`                 // 批次 ID
	DiskUUID            string                  `json:"disk_uuid"`              // 磁盘 UUID
	Label               string                  `json:"label"`                  // 磁盘备注名
	MountPoint          string                  `json:"mount_point"`            // 挂载点
	DataRoot            string                  `json:"data_root"`              // 数据根目录
	DiskOnline          bool                    `json:"disk_online"`            // 当前盘是否在线可安全执行物理删除
	PendingItems        int64                   `json:"pending_items"`          // 未完成（PENDING + DOWNLOADING）条数
	CompletedItems      int64                   `json:"completed_items"`        // 已完成（COMPLETED）条数
	SkippedEmptyItems   int64                   `json:"skipped_empty_items"`    // 空目录跳过（SKIPPED_EMPTY）条数
	FailedItems         int64                   `json:"failed_items"`           // 失败（FAILED）条数
	CompletedBytes      int64                   `json:"completed_bytes"`        // 已完成总字节
	ManifestCSVPath     string                  `json:"manifest_csv_path"`      // 随盘清单路径
	ManifestCSVExists   bool                    `json:"manifest_csv_exists"`    // 随盘清单当前是否存在
	OtherActiveRunNames []string                `json:"other_active_run_names"` // 同时也在使用该盘的其他活跃批次名称
	CompletedSample     []RemoveDiskItemPreview `json:"completed_sample"`       // 待删除已完成目录样本（最多前 100 条）
	HasMoreCompleted    bool                    `json:"has_more_completed"`     // 是否还有更多已完成目录未在样本中展开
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

// DiskTaskGroupStat 单盘在当前批次中承接的单个 task_group 分布统计。
type DiskTaskGroupStat struct {
	TaskGroup     string `json:"task_group"`     // 任务分组名
	ItemCount     int64  `json:"item_count"`     // 该盘承接的该组条目数
	ExpectedBytes int64  `json:"expected_bytes"` // 该盘承接的该组预估总字节
}

// DownloadRunDisk 批次绑定磁盘持久化记录。
type DownloadRunDisk struct {
	ID                int64               `json:"id"`                            // 自增主键
	RunID             string              `json:"run_id"`                        // 所属批次 ID
	DiskUUID          string              `json:"disk_uuid"`                     // 绑定磁盘 UUID
	Label             string              `json:"label"`                         // 磁盘备注名（展示用）
	MountPoint        string              `json:"mount_point"`                   // 运行时挂载点快照
	DataRoot          string              `json:"data_root"`                     // 实际数据根目录
	PriorityOrder     int                 `json:"priority_order"`                // 调度优先级（越小越先选）
	RuntimeState      string              `json:"runtime_state"`                 // 运行状态枚举
	AssignedItems     int64               `json:"assigned_items"`                // 分配条目数
	CompletedItems    int64               `json:"completed_items"`               // 完成条目数
	AssignedBytes     int64               `json:"assigned_bytes"`                // 分配预估字节
	WrittenBytes      int64               `json:"written_bytes"`                 // 实际写入字节
	DiskOnline        *bool               `json:"disk_online,omitempty"`         // 非活跃批次详情接口实时核验该 UUID 物理盘当前是否在位
	DiskOfflineReason string              `json:"disk_offline_reason,omitempty"` // 实时核验不在位原因（如已换盘/未挂载）
	TaskGroups        []DiskTaskGroupStat `json:"task_groups,omitempty"`         // 本盘承接的 task_group 分布（按预估字节降序，仅详情接口按需填充）
}

// DownloadRunDetail 单批次详情与绑定磁盘列表。
type DownloadRunDetail struct {
	Run             DownloadRunSummary `json:"run"`                        // 批次摘要
	Disks           []DownloadRunDisk  `json:"disks"`                      // 绑定磁盘状态列表
	UnassignedItems int64              `json:"unassigned_items,omitempty"` // 独立统计的待分配 PENDING 条目数（供前端总大小对账）
	UnassignedBytes int64              `json:"unassigned_bytes,omitempty"` // 独立统计的待分配 PENDING 预估字节（供前端总大小对账）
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

// ReassignResult 强制切盘、单盘移出或改派操作结果。
type ReassignResult struct {
	ReassignedCount       int64  `json:"reassigned_count"`                  // 成功改派到其他健康盘的条目数
	UnassignedCount       int64  `json:"unassigned_count"`                  // 无可用盘挂起待分配条目数
	RunStatus             string `json:"run_status"`                        // 改派后的批次状态
	DiskRemoved           bool   `json:"disk_removed,omitempty"`            // 该盘是否已从本批次彻底移除（无已完成/失败历史记录时为 true）
	DeletedCompletedItems int64  `json:"deleted_completed_items,omitempty"` // 本次物理删除并重新改派的已完成条目数
	DeletedCompletedBytes int64  `json:"deleted_completed_bytes,omitempty"` // 本次物理删除释放的已完成数据字节数
}

// RetryFailedResult 重试失败项操作结果。
type RetryFailedResult struct {
	RetriedCount int64  `json:"retried_count"`          // 重新重置为待处理的失败条目数
	RunStatus    string `json:"run_status,omitempty"`   // 操作后的批次状态
	AutoStarted  bool   `json:"auto_started,omitempty"` // 是否已自动启动下载（PAUSED 批次保持暂停为 false）
}
