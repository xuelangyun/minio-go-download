package model

// DiskTelemetry 单盘实时运行态遥测。
type DiskTelemetry struct {
	DiskUUID           string  `json:"disk_uuid"`            // 磁盘 UUID
	Label              string  `json:"label"`                // 磁盘备注名
	MountPoint         string  `json:"mount_point"`          // 挂载点
	MediaType          string  `json:"media_type"`           // 磁盘介质类型（SSD/HDD，未知为空）
	BenchmarkSpeedMBps float64 `json:"benchmark_speed_mbps,omitempty"` // 最近一次顺序写基准测速值（MB/s，0 表示未测速）
	RuntimeState       string  `json:"runtime_state"`        // ONLINE/WAITING_RECONNECT/OFFLINE/FULL
	SpeedMBps          float64      `json:"speed_mbps"`           // 瞬时写入速率（MB/s）
	TotalBytes         int64        `json:"total_bytes"`          // 磁盘总容量字节（用于计算空间水位百分比）
	FreeBytes          int64        `json:"free_bytes"`           // 实时剩余空间
	ReserveBytes       int64        `json:"reserve_bytes"`        // 安全预留空间
	AssignedBytes      int64        `json:"assigned_bytes"`       // 本盘当前分配预估总字节
	WrittenBytes       int64        `json:"written_bytes"`        // 本批次累计已写字节
	ETASeconds         int64        `json:"eta_seconds"`          // 本盘预计剩余秒数（0 表示本盘已完成，-1 表示未知或未在下载）
	AssignedItems      int64        `json:"assigned_items"`       // 当前归属总条数
	CompletedItems     int64        `json:"completed_items"`      // 已完成条数
	ActiveFiles        int          `json:"active_files"`         // 当前并发写入文件数
	SerialWriteActive  bool         `json:"serial_write_active"`  // 是否启用单盘大内存缓冲串行顺序写
	SerialPendingJobs  int64        `json:"serial_pending_jobs"`  // 串行写队列当前待落盘任务块数
	BufferUsedBytes    int64        `json:"buffer_used_bytes"`    // 当前内存缓冲占用字节
	BufferCapBytes     int64        `json:"buffer_cap_bytes"`     // 当前内存缓冲配额上限字节
	IO                 *DiskIOStats `json:"io,omitempty"`         // 操作系统块设备实时 IO 遥测（Linux 可用）
	ReconnectRemainSec int          `json:"reconnect_remain_sec"` // WAITING_RECONNECT 状态剩余等待秒数
	LastError          string       `json:"last_error"`           // 最近错误提示
}

// ActiveRunTelemetry 当前运行下载批次的实时摘要。
type ActiveRunTelemetry struct {
	RunID             string          `json:"run_id"`              // 批次 ID
	RunName           string          `json:"run_name"`            // 批次名称
	Status            string          `json:"status"`              // 批次状态
	TotalSpeedMBps    float64         `json:"total_speed_mbps"`    // 所有盘总瞬时速率（MB/s）
	AvgSpeedMBps      float64         `json:"avg_speed_mbps"`      // 平均速率（MB/s）
	TotalItems        int64           `json:"total_items"`         // 总条数
	CompletedItems    int64           `json:"completed_items"`     // 已完成条数
	SkippedEmptyItems int64           `json:"skipped_empty_items"` // 空目录跳过条数
	FailedItems       int64           `json:"failed_items"`        // 失败条数
	UnassignedItems   int64           `json:"unassigned_items"`    // 未分配挂起条数
	UnassignedBytes   int64           `json:"unassigned_bytes"`    // 未分配挂起预估字节
	ExpectedBytes     int64           `json:"expected_bytes"`      // 预估总字节
	DownloadedBytes   int64           `json:"downloaded_bytes"`    // 累计已写字节
	ETASeconds        int64           `json:"eta_seconds"`         // 预计剩余秒数（-1 表示未知）
	Disks             []DiskTelemetry `json:"disks"`               // 各盘遥测数组
}

// ShutdownStatus 服务端安全退出实时进度（正常运行时为 nil，触发停机后通过 500ms SSE 推送至前端）。
type ShutdownStatus struct {
	Active        bool   `json:"active"`          // 是否正在执行安全退出流程
	Mode          string `json:"mode"`            // drain（等待在途落盘）或 immediate（立即中止）
	InFlightItems int    `json:"in_flight_items"` // 剩余正在下载的在途 Episode 条数
	ActiveFiles   int    `json:"active_files"`    // 剩余活跃写入文件路数
	ElapsedSec    int    `json:"elapsed_sec"`     // 已进入安全退出流程的秒数
	TimeoutSec    int    `json:"timeout_sec"`     // Drain 最长等待秒数（0 表示立即中止模式）
	Reason        string `json:"reason"`          // 退出触发来源
}

// TelemetryFrame SSE 每 500ms 推送一次的顶层帧。
type TelemetryFrame struct {
	TimestampMs         int64                      `json:"timestamp_ms"`                 // 服务器毫秒时间戳
	ActiveRuns          []ActiveRunTelemetry       `json:"active_runs"`                  // 当前活跃下载批次列表
	ActiveCheck         *CheckJobSummary           `json:"active_check"`                 // 当前活跃 PG 核查任务（无则为 nil）
	ActiveConsolidation *ConsolidationJobTelemetry `json:"active_consolidation,omitempty"` // 当前活跃或暂停的盘间归类作业
	Shutdown            *ShutdownStatus            `json:"shutdown,omitempty"`           // 安全退出收尾实时状态（正常运行时为 nil）
}
