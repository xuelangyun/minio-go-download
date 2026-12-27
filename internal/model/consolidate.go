package model

// 盘间任务归类作业状态枚举常量。
const (
	ConsolidateStatusRunning   = "RUNNING"
	ConsolidateStatusPaused    = "PAUSED"
	ConsolidateStatusCompleted = "COMPLETED"
	ConsolidateStatusCancelled = "CANCELLED"
	ConsolidateStatusFailed    = "FAILED"
)

// 盘间归类单盘实时角色常量。
const (
	ConsolidateRoleIdle    = "IDLE"
	ConsolidateRoleReading = "READING"
	ConsolidateRoleWriting = "WRITING"
)

// 核对异常样本类型常量。
const (
	VerifyIssueMissing           = "MISSING"
	VerifyIssueMisplaced         = "MISPLACED"
	VerifyIssueSizeMismatch      = "SIZE_MISMATCH"
	VerifyIssueDuplicateResidual = "DUPLICATE_RESIDUAL"
)

// VerifyRunDataRequest 批次或指定单盘数据核对请求参数。
type VerifyRunDataRequest struct {
	DiskUUID      string `json:"disk_uuid,omitempty"`       // 指定核对的单盘 UUID（为空表示核对全批次全部绑定盘）
	DeepCheckSize bool   `json:"deep_check_size,omitempty"` // true 时递归统计目录内真实文件总字节，false 仅校验文件夹存在性
}

// RequeueMissingItemsRequest 将核对确认实盘缺失的 COMPLETED 条目重置为 PENDING 补下的请求参数。
type RequeueMissingItemsRequest struct {
	DiskUUID  string  `json:"disk_uuid,omitempty"`  // 指定单盘 UUID（为空表示全批次全部在线绑定盘）
	ItemIDs   []int64 `json:"item_ids,omitempty"`   // 可选限定仅复核并重置指定 item_id（为空则扫描范围内全部实盘缺失项）
	AutoStart bool    `json:"auto_start,omitempty"` // 已完结批次重置后是否自动拉起补下（暂停批次严格保持暂停）
}

// RequeueMissingItemsResult 核对缺失项一键重置补下操作结果。
type RequeueMissingItemsResult struct {
	RequeuedCount          int64    `json:"requeued_count"`                    // 实际重置为 PENDING 待补下的条数
	RequeuedBytes          int64    `json:"requeued_bytes"`                    // 本次重置涉及的原记账字节数
	KeptOnOriginalDisk     int64    `json:"kept_on_original_disk"`             // 原盘空间充足、留在原盘补下的条数
	ReassignedToOtherDisk  int64    `json:"reassigned_to_other_disk"`          // 原盘空间不足、已改派到本批次其他健康盘的条数
	UnassignedCount        int64    `json:"unassigned_count"`                  // 全部在线绑定盘空间不足、转待分配挂起的条数
	SkippedPresentCount    int64    `json:"skipped_present_count,omitempty"`   // 二次实时复核发现实盘已存在而跳过的条数
	SkippedMisplacedCount  int64    `json:"skipped_misplaced_count,omitempty"` // 二次实时复核发现落在其他在线盘（跨盘偏移）而跳过的条数
	SkippedOfflineDisks    []string `json:"skipped_offline_disks,omitempty"`   // 因磁盘离线未执行重置的磁盘名称列表
	CSVSynchedDisks        []string `json:"csv_synched_disks,omitempty"`       // 已同步刷新（或移空删除）随盘 CSV 的磁盘名称列表
	RunStatus              string   `json:"run_status"`                        // 操作后的批次状态
	AutoStarted            bool     `json:"auto_started,omitempty"`            // 是否已自动拉起或注入运行中批次开始补下
}

// VerifyIssueSample 核对发现的单条异常样本明细。
type VerifyIssueSample struct {
	IssueType        string `json:"issue_type"`                    // 异常类型：MISSING/MISPLACED/SIZE_MISMATCH/DUPLICATE_RESIDUAL
	ItemID           int64  `json:"item_id"`                       // download_run_items 主键 ID
	EpisodeID        string `json:"episode_id"`                    // 业务 episode_id
	TaskGroup        string `json:"task_group"`                    // 所属任务分组名
	DiskUUID         string `json:"disk_uuid"`                     // 台账记录磁盘 UUID（或残留旧盘 UUID）
	DiskLabel        string `json:"disk_label"`                    // 台账记录磁盘备注名
	LocalRelPath     string `json:"local_rel_path"`                // 盘内相对路径
	FullPath         string `json:"full_path"`                     // 核验的完整物理路径
	ExpectedBytes    int64  `json:"expected_bytes"`                // 台账记录应有字节数
	ActualDiskBytes  int64  `json:"actual_disk_bytes,omitempty"`   // 深度核对实测磁盘字节数
	FoundOnDiskLabel string `json:"found_on_disk_label,omitempty"` // 跨盘偏移场景下实际找到该目录的磁盘备注名
	Message          string `json:"message"`                       // 面向用户的中文异常说明
}

// DiskVerificationSummary 单块磁盘的核对结果汇总。
type DiskVerificationSummary struct {
	DiskUUID               string `json:"disk_uuid"`                // 磁盘 UUID
	Label                  string `json:"label"`                    // 磁盘备注名
	MountPoint             string `json:"mount_point"`              // 当前挂载点或历史快照
	DataRoot               string `json:"data_root"`                // 数据根目录
	Online                 bool   `json:"online"`                   // 核对时刻物理盘是否在线且身份匹配
	OfflineReason          string `json:"offline_reason,omitempty"` // 离线或身份不匹配原因
	TotalAssignedItems     int64  `json:"total_assigned_items"`     // 台账归属本盘总条数
	CompletedExpectedItems int64  `json:"completed_expected_items"` // 台账应落盘 COMPLETED 条数
	CompletedExpectedBytes int64  `json:"completed_expected_bytes"` // 台账应落盘字节数
	VerifiedItems          int64  `json:"verified_items"`           // 实盘核验通过条数
	VerifiedBytes          int64  `json:"verified_bytes"`           // 实盘核验通过字节数（深度核对时为实测字节）
	MissingItems           int64  `json:"missing_items"`            // 实盘缺失条数
	MissingBytes           int64  `json:"missing_bytes"`            // 实盘缺失字节数
	MisplacedItems         int64  `json:"misplaced_items"`          // 本盘缺失但在其他绑定盘发现的偏移条数
	SizeMismatchItems      int64  `json:"size_mismatch_items"`      // 深度核对大小不一致条数
	SkippedEmptyItems      int64  `json:"skipped_empty_items"`      // 空目录跳过条数
	PendingOrFailedItems   int64  `json:"pending_or_failed_items"`  // 排队/下载中/失败条数
	OfflineUncheckedItems  int64  `json:"offline_unchecked_items"`  // 因盘离线未能实盘核验的 COMPLETED 条数
	OfflineUncheckedBytes  int64  `json:"offline_unchecked_bytes"`  // 因盘离线未能实盘核验的字节数
	MovedInItems           int64  `json:"moved_in_items"`           // 累计归类移入条数
	MovedInBytes           int64  `json:"moved_in_bytes"`           // 累计归类移入字节数
	MovedOutItems          int64  `json:"moved_out_items"`          // 累计归类移出条数
	MovedOutBytes          int64  `json:"moved_out_bytes"`          // 累计归类移出字节数
	ResidualDuplicateItems int64  `json:"residual_duplicate_items"` // 已移出源盘仍残留的重复目录数
	ManifestCSVExists      bool   `json:"manifest_csv_exists"`      // 随盘 manifest_<run_id>.csv 是否存在
}

// RunVerificationReport 批次或指定盘数据核对完整报告。
type RunVerificationReport struct {
	RunID                  string                    `json:"run_id"`                    // 批次 ID
	RunName                string                    `json:"run_name"`                  // 批次名称
	RunStatus              string                    `json:"run_status"`                // 批次状态
	ScopeDiskUUID          string                    `json:"scope_disk_uuid,omitempty"` // 核对范围单盘 UUID（空表示全批次）
	DeepCheckSize          bool                      `json:"deep_check_size"`           // 是否执行了内部文件大小深度核对
	CheckedAt              string                    `json:"checked_at"`                // 核对完成时间 RFC3339
	DurationMs             int64                     `json:"duration_ms"`               // 核对总耗时（毫秒）
	AllPassed              bool                      `json:"all_passed"`                // 所选核对范围内是否全部通过无缺失无残留
	RunTotalItems          int64                     `json:"run_total_items"`           // 批次台账总条数
	RunExpectedBytes       int64                     `json:"run_expected_bytes"`        // 批次台账总预估字节
	RunCompletedItems      int64                     `json:"run_completed_items"`       // 批次台账 COMPLETED 总条数
	RunSkippedEmptyItems   int64                     `json:"run_skipped_empty_items"`   // 批次台账空跳过总条数
	RunFailedItems         int64                     `json:"run_failed_items"`          // 批次台账失败总条数
	RunPendingItems        int64                     `json:"run_pending_items"`         // 批次台账未完成总条数
	UnassignedItems        int64                     `json:"unassigned_items"`          // 未分配挂起条数
	VerifiedItems          int64                     `json:"verified_items"`            // 范围合计实盘通过条数
	VerifiedBytes          int64                     `json:"verified_bytes"`            // 范围合计实盘通过字节数
	MissingItems           int64                     `json:"missing_items"`             // 范围合计缺失条数
	MissingBytes           int64                     `json:"missing_bytes"`             // 范围合计缺失字节数
	MisplacedItems         int64                     `json:"misplaced_items"`           // 范围合计跨盘偏移条数
	SizeMismatchItems      int64                     `json:"size_mismatch_items"`       // 范围合计大小不一致条数
	OfflineUncheckedItems  int64                     `json:"offline_unchecked_items"`   // 范围合计离线未验条数
	OfflineUncheckedBytes  int64                     `json:"offline_unchecked_bytes"`   // 范围合计离线未验字节数
	MovedTotalItems        int64                     `json:"moved_total_items"`         // 批次累计归类移动条数
	MovedTotalBytes        int64                     `json:"moved_total_bytes"`         // 批次累计归类移动字节数
	ResidualDuplicateItems int64                     `json:"residual_duplicate_items"`  // 范围合计残留重复目录数
	Disks                  []DiskVerificationSummary `json:"disks"`                     // 各盘核对汇总列表
	Issues                 []VerifyIssueSample       `json:"issues"`                    // 异常样本列表（最多前 200 条）
	HasMoreIssues          bool                      `json:"has_more_issues"`           // 是否还有更多异常未在样本中展开
}

// DiskTaskGroupReportRow Excel 报表导出使用的单盘任务组聚合统计行。
type DiskTaskGroupReportRow struct {
	DiskUUID          string `json:"disk_uuid"`           // 磁盘 UUID（空字符串表示待分配）
	TaskGroup         string `json:"task_group"`          // 任务分组名
	AssignedItems     int64  `json:"assigned_items"`      // 分配总条数
	CompletedItems    int64  `json:"completed_items"`     // 已完成条数
	SkippedEmptyItems int64  `json:"skipped_empty_items"` // 空跳过条数
	FailedItems       int64  `json:"failed_items"`        // 失败条数
	PendingItems      int64  `json:"pending_items"`       // 待处理或下载中条数
	EffectiveBytes    int64  `json:"effective_bytes"`     // 有效统计字节数（已完成优先取 actual_bytes）
	ActualBytes       int64  `json:"actual_bytes"`        // 已落盘实际字节数
	ExpectedBytes     int64  `json:"expected_bytes"`      // 清单预估字节数
}

// ConsolidatePlanRequest 生成盘间任务归类移动计划请求参数。
type ConsolidatePlanRequest struct {
	RunID          string   `json:"run_id"`                     // 目标下载批次 ID
	ExtraDiskUUIDs []string `json:"extra_disk_uuids,omitempty"` // 额外加入承接归类数据的已注册在线磁盘 UUID
	SelectedGroups []string `json:"selected_groups,omitempty"`  // 限定参与重算规划的任务组列表（空表示全部跨盘拆分组）
	ParallelPairs  int      `json:"parallel_pairs,omitempty"`   // 不相交磁盘对并发链路数（1~2，默认 1）
}

// ConsolidateGroupSourceSlice 单个任务组在某块源盘上的待移出碎片统计。
type ConsolidateGroupSourceSlice struct {
	SrcDiskUUID  string `json:"src_disk_uuid"`  // 源盘 UUID
	SrcDiskLabel string `json:"src_disk_label"` // 源盘备注名
	ItemCount    int64  `json:"item_count"`     // 需移出条数
	TotalBytes   int64  `json:"total_bytes"`    // 需移出总字节数
}

// ConsolidateGroupPlan 单个任务组的跨盘归类移动计划（按搬移字节量升序排列）。
type ConsolidateGroupPlan struct {
	TaskGroup            string                        `json:"task_group"`                       // 任务分组名
	TotalItems           int64                         `json:"total_items"`                      // 在线盘合计已完成条数
	TotalBytes           int64                         `json:"total_bytes"`                      // 在线盘合计已完成字节数
	OriginalDisks        int                           `json:"original_disks"`                   // 归类前分布的在线盘数
	TargetDiskUUID       string                        `json:"target_disk_uuid"`                 // 目标聚拢盘 UUID
	TargetLabel          string                        `json:"target_label"`                     // 目标聚拢盘备注名
	MoveItems            int64                         `json:"move_items"`                       // 需搬移条数
	MoveBytes            int64                         `json:"move_bytes"`                       // 需搬移字节数
	FullyMerged          bool                          `json:"fully_merged"`                     // 是否达成 100% 单盘聚拢
	ReassignPendingItems int64                         `json:"reassign_pending_items,omitempty"` // 可随同改派至目标盘的同组未下载条数
	ReassignPendingBytes int64                         `json:"reassign_pending_bytes,omitempty"` // 可随同改派的未下载预估字节
	Sources              []ConsolidateGroupSourceSlice `json:"sources"`                          // 各源盘待移出碎片列表
}

// ConsolidateDiskPlanSummary 归类计划中的单盘空间与任务数前后对比摘要。
type ConsolidateDiskPlanSummary struct {
	DiskUUID       string `json:"disk_uuid"`                  // 磁盘 UUID
	Label          string `json:"label"`                      // 磁盘备注名
	MountPoint     string `json:"mount_point"`                // 挂载点
	DataRoot       string `json:"data_root"`                  // 数据根目录
	MediaType      string `json:"media_type"`                 // 介质类型（SSD/HDD）
	IsExtraDisk    bool   `json:"is_extra_disk"`              // 是否为本次额外接入的空闲盘
	FreeBytes      int64  `json:"free_bytes"`                 // 当前物理剩余字节
	ReserveBytes   int64  `json:"reserve_bytes"`              // 安全预留字节
	PendingBytes   int64  `json:"pending_bytes,omitempty"`    // 本批次该盘尚未下载的待处理预估字节
	UsableBytes    int64  `json:"usable_bytes"`               // 当前可写入预算字节（已扣预留与本批次待下）
	MoveInItems    int64  `json:"move_in_items"`              // 计划移入条数
	MoveInBytes    int64  `json:"move_in_bytes"`              // 计划移入字节数
	MoveOutItems   int64  `json:"move_out_items"`             // 计划移出条数
	MoveOutBytes   int64  `json:"move_out_bytes"`             // 计划移出字节数
	SharedOutBytes int64  `json:"shared_out_bytes,omitempty"` // 计划移出中因其他批次共享而不删除源目录的字节数
	ProjectedFree  int64  `json:"projected_free"`             // 预计完成后剩余字节
	GroupsBefore   int    `json:"groups_before"`              // 归类前任务组数
	GroupsAfter    int    `json:"groups_after"`               // 归类后预计任务组数
}

// ConsolidatePlanPreview 盘间任务归类预演报告。
type ConsolidatePlanPreview struct {
	RunID                 string                       `json:"run_id"`                  // 批次 ID
	RunName               string                       `json:"run_name"`                // 批次名称
	RunStatus             string                       `json:"run_status"`              // 批次当前状态
	ParallelPairs         int                          `json:"parallel_pairs"`          // 建议并发不相交磁盘对数
	MemBudgetBytes        int64                        `json:"mem_budget_bytes"`        // 归类缓冲内存预算上限
	TotalOnlineGroups     int                          `json:"total_online_groups"`     // 在线盘涉及任务组总数
	SplitGroupsBefore     int                          `json:"split_groups_before"`     // 归类前跨盘拆分组数
	SplitGroupsAfter      int                          `json:"split_groups_after"`      // 归类后预计跨盘拆分组数
	TotalMoveGroups       int                          `json:"total_move_groups"`       // 涉及移动的任务组数
	TotalMoveItems        int64                        `json:"total_move_items"`        // 计划移动总条数
	TotalMoveBytes        int64                        `json:"total_move_bytes"`        // 计划移动总字节数
	SingleDiskRateBefore  float64                      `json:"single_disk_rate_before"` // 归类前整组同盘率（0~1）
	SingleDiskRateAfter   float64                      `json:"single_disk_rate_after"`  // 归类后整组同盘率（0~1）
	OfflineSkippedDisks   []string                     `json:"offline_skipped_disks"`   // 已跳过的离线盘备注名列表
	Disks                 []ConsolidateDiskPlanSummary `json:"disks"`                   // 参与归类的各在线盘空间前后对比
	Groups                []ConsolidateGroupPlan       `json:"groups"`                  // 待移动任务组计划（按搬移字节升序）
}

// StartConsolidateRequest 确认并启动跨盘任务归类作业请求参数。
type StartConsolidateRequest struct {
	RunID          string   `json:"run_id"`                     // 目标下载批次 ID
	ExtraDiskUUIDs []string `json:"extra_disk_uuids,omitempty"` // 额外加入承接归类数据的已注册在线磁盘 UUID
	SelectedGroups []string `json:"selected_groups,omitempty"`  // 指定执行的任务组（为空则执行全部计划组）
	ParallelPairs  int      `json:"parallel_pairs,omitempty"`   // 不相交磁盘对并发链路数（1~2，默认 1）
}

// ConsolidationDiskTelemetry 归类执行期间单盘实时可视化状态。
type ConsolidationDiskTelemetry struct {
	DiskUUID        string  `json:"disk_uuid"`         // 磁盘 UUID
	Label           string  `json:"label"`             // 磁盘备注名
	MountPoint      string  `json:"mount_point"`       // 挂载点
	MediaType       string  `json:"media_type"`        // 介质类型
	Role            string  `json:"role"`              // IDLE / READING / WRITING
	CurrentTask     string  `json:"current_task"`      // 当前正在处理的 task_group
	CurrentRelPath  string  `json:"current_rel_path"`  // 当前正在处理的相对路径
	CurrentFullPath string  `json:"current_full_path"` // 当前正在处理的完整物理路径
	PeerDiskLabel   string  `json:"peer_disk_label"`   // 对端协作盘名称
	SpeedMBps       float64 `json:"speed_mbps"`        // 实时吞吐速率（MB/s）
	MovedInItems    int64   `json:"moved_in_items"`    // 本作业已移入条数
	MovedInBytes    int64   `json:"moved_in_bytes"`    // 本作业已移入字节数
	MovedOutItems   int64   `json:"moved_out_items"`   // 本作业已移出条数
	MovedOutBytes   int64   `json:"moved_out_bytes"`   // 本作业已移出字节数
	FreeBytes       int64   `json:"free_bytes"`        // 实时剩余空间字节
	TotalBytes      int64   `json:"total_bytes"`       // 磁盘总容量字节
}

// ConsolidationGroupProgress 归类执行期间单个任务组的进度快照。
type ConsolidationGroupProgress struct {
	TaskGroup      string `json:"task_group"`       // 任务分组名
	TargetLabel    string `json:"target_label"`     // 目标盘备注名
	State          string `json:"state"`            // PENDING / RUNNING / DONE / SKIPPED
	TotalItems     int64  `json:"total_items"`      // 计划搬移条数
	DoneItems      int64  `json:"done_items"`       // 已完成搬移条数
	TotalBytes     int64  `json:"total_bytes"`      // 计划搬移字节数
	DoneBytes      int64  `json:"done_bytes"`       // 已完成搬移字节数
}

// ConsolidationJobTelemetry 盘间任务归类作业实时遥测帧（复用全局 500ms SSE）。
type ConsolidationJobTelemetry struct {
	JobID          string                       `json:"job_id"`          // 归类作业 UUID
	RunID          string                       `json:"run_id"`          // 所属下载批次 ID
	RunName        string                       `json:"run_name"`        // 所属批次名称
	Status         string                       `json:"status"`          // RUNNING/PAUSED/COMPLETED/CANCELLED/FAILED
	TotalGroups    int                          `json:"total_groups"`    // 计划总任务组数
	DoneGroups     int                          `json:"done_groups"`     // 已完成任务组数
	TotalItems     int64                        `json:"total_items"`     // 计划移动总条数
	DoneItems      int64                        `json:"done_items"`      // 已移动完成条数
	TotalBytes     int64                        `json:"total_bytes"`     // 计划移动总字节数
	DoneBytes      int64                        `json:"done_bytes"`      // 已移动完成字节数
	MemUsedBytes   int64                        `json:"mem_used_bytes"`  // 当前归类内存缓冲占用字节
	MemBudgetBytes int64                        `json:"mem_budget_bytes"`// 归类内存缓冲预算上限
	SpeedMBps      float64                      `json:"speed_mbps"`      // 当前聚合吞吐速率（MB/s）
	ETASeconds     int64                        `json:"eta_seconds"`     // 预计剩余秒数（-1 表示未知）
	CurrentStep    string                       `json:"current_step"`    // 当前执行阶段摘要
	LastError      string                       `json:"last_error"`      // 最近错误信息
	StartedAt         string                       `json:"started_at"`                    // 启动时间 RFC3339
	FinishedAt        string                       `json:"finished_at"`                   // 结束时间 RFC3339
	EmptiedDiskLabels []string                     `json:"emptied_disk_labels,omitempty"` // 归类完成后本批次数据已全部迁空的源盘备注名列表
	Disks             []ConsolidationDiskTelemetry `json:"disks"`                         // 各参与盘实时状态
	Groups            []ConsolidationGroupProgress `json:"groups"`                        // 各任务组进度列表
}
