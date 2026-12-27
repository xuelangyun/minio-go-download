package model

// DiskIdentityFile 存放在每块 SSD 根目录的身份标识文件结构。
type DiskIdentityFile struct {
	DiskUUID     string `json:"disk_uuid"`     // 全局唯一磁盘标识（UUID v4）
	Label        string `json:"label"`         // 用户备注名，如 SSD-A(4T)
	DataSubdir   string `json:"data_subdir"`   // 盘内数据子目录，如 minio_data
	CreatedAt    string `json:"created_at"`    // 首次注册时间（RFC3339）
	AppSignature string `json:"app_signature"` // 固定值 "minio-downloader-v1"
}

// DetectedVolume 操作系统扫描到的单个挂载卷信息。
type DetectedVolume struct {
	MountPoint     string            `json:"mount_point"`     // 挂载点路径（Win 盘符或 Linux 目录）
	DeviceName     string            `json:"device_name"`     // 设备名或卷标
	FileSystem     string            `json:"file_system"`     // 文件系统类型（NTFS/exFAT/ext4 等）
	DriveType      string            `json:"drive_type"`      // 驱动器类型（fixed/removable/manual）
	MediaType      string            `json:"media_type"`      // 存储介质类型（SSD/HDD，Linux 通过 sysfs rotational 自动识别）
	TotalBytes     int64             `json:"total_bytes"`     // 总容量字节
	FreeBytes      int64             `json:"free_bytes"`      // 当前可用容量字节
	IsSystemDisk   bool              `json:"is_system_disk"`  // 是否受保护的系统盘
	SystemReason   string            `json:"system_reason"`   // 系统盘保护原因说明
	IsReadOnly     bool              `json:"is_read_only"`    // 是否只读挂载
	Identity       *DiskIdentityFile `json:"identity"`        // 读取到的 .minio_dl_disk.json 身份文件
	RegisteredUUID string            `json:"registered_uuid"` // 匹配到的已注册磁盘 UUID
	AutoRebound    bool              `json:"auto_rebound"`    // 是否本次扫描触发了盘符漂移自动重绑
}

// RegisteredDisk SQLite registered_disks 表持久化实体。
type RegisteredDisk struct {
	DiskUUID       string  `json:"disk_uuid"`       // 磁盘唯一 UUID
	Label          string  `json:"label"`           // 人工备注名
	MountPoint     string  `json:"mount_point"`     // 最近一次识别到的挂载点
	DataSubdir     string  `json:"data_subdir"`     // 盘内数据根目录相对名
	ReserveBytes   int64   `json:"reserve_bytes"`   // 安全预留空间字节
	MaxConcurrency int     `json:"max_concurrency"` // 单盘并发文件写流数
	LastSpeedMBps  float64 `json:"last_speed_mbps"` // 最近一次顺序写测速值（MB/s）
	Enabled        bool    `json:"enabled"`         // 是否参与下载调度
	CreatedAt      string  `json:"created_at"`      // 创建时间
	UpdatedAt      string  `json:"updated_at"`      // 更新时间
}

// DiskIOStats 操作系统块设备实时 IO 遥测（Linux 通过 sysfs /sys/block/<dev>/stat 零 CGO 采集）。
type DiskIOStats struct {
	Supported    bool    `json:"supported"`      // 当前平台是否支持块设备 IO 采集（Linux 为 true）
	DeviceName   string  `json:"device_name"`    // 物理块设备名（如 sdah / nvme0n1）
	UtilPct      float64 `json:"util_pct"`       // 磁盘 IO 繁忙度百分比（0~100，对应 iostat %util）
	WriteMBps    float64 `json:"write_mbps"`     // 物理盘实时写吞吐（MB/s，含内核回写与后台 IO）
	ReadMBps     float64 `json:"read_mbps"`      // 物理盘实时读吞吐（MB/s）
	WriteAwaitMs float64 `json:"write_await_ms"` // 平均写延迟（毫秒，对应 iostat w_await）
	InFlight     int64   `json:"in_flight"`      // 当前进行中的块设备 IO 队列深度
}

// DiskWriteTuning 磁盘挂载参数与内核块队列自动调优结果（Linux 在线生效，其他平台返回不支持）。
type DiskWriteTuning struct {
	Supported   bool     `json:"supported"`              // 当前平台是否支持挂载与块层自动调优
	Applied     bool     `json:"applied"`                // 是否已实际修改任意挂载或块队列参数
	DeviceName  string   `json:"device_name,omitempty"`  // 识别到的底层物理块设备名（如 sdag / nvme0n1）
	MediaType   string   `json:"media_type,omitempty"`   // 识别到的介质类型（HDD / SSD）
	BusType     string   `json:"bus_type,omitempty"`     // 识别到的总线类型（USB / NVMe / SAS-SATA）
	FileSystem  string   `json:"file_system,omitempty"`  // 识别到的文件系统类型（如 xfs / ext4 / ntfs3 / fuseblk）
	Remounted   bool     `json:"remounted"`              // 是否已执行在线 remount 补齐 noatime,nodiratime
	MountOpts   string   `json:"mount_opts,omitempty"`   // 调优后的关键挂载选项摘要
	AppliedList []string `json:"applied_list,omitempty"` // 本次实际应用的参数变更项列表
	SkippedNote string   `json:"skipped_note,omitempty"` // 跳过调优的原因说明（如非 root、系统盘或伪文件系统）
}

// RegisteredDiskView 附带实时在线状态、空间水位与实时 IO 的磁盘视图。
type RegisteredDiskView struct {
	RegisteredDisk
	DataRoot      string           `json:"data_root"`              // 实际数据根目录 <mount>/<data_subdir>
	MediaType     string           `json:"media_type"`             // 实时识别的存储介质类型（SSD/HDD，未知为空）
	Online        bool             `json:"online"`                 // 当前是否在线可写
	TotalBytes    int64            `json:"total_bytes"`            // 实时总容量字节
	FreeBytes     int64            `json:"free_bytes"`             // 实时可用容量字节
	UsableBytes   int64            `json:"usable_bytes"`           // 扣除预留空间后的可调度字节
	IsSystemDisk  bool             `json:"is_system_disk"`         // 是否命中系统盘保护规则
	IdentityValid bool             `json:"identity_valid"`         // 根身份文件是否与台账 UUID 一致
	OfflineReason string           `json:"offline_reason"`         // 离线或异常原因说明
	IO            *DiskIOStats     `json:"io,omitempty"`           // 实时块设备 IO 指标（Linux 可用）
	WriteTuning   *DiskWriteTuning `json:"write_tuning,omitempty"` // 最近一次自动写入参数调优状态（Linux 可用）
}

// RegisterDiskRequest 注册挂载盘或手动目录请求参数。
type RegisterDiskRequest struct {
	MountPoint             string `json:"mount_point"`              // 挂载点或目录路径
	Label                  string `json:"label"`                    // 磁盘备注名
	DataSubdir             string `json:"data_subdir"`              // 盘内数据子目录（默认 minio_data）
	ReserveBytes           int64  `json:"reserve_bytes"`            // 安全预留空间（默认 5GB）
	MaxConcurrency         int    `json:"max_concurrency"`          // 单盘并发数（默认 3）
	Enabled                bool   `json:"enabled"`                  // 是否启用
	ForceOverwriteIdentity bool   `json:"force_overwrite_identity"` // 目标存在其他 UUID 时是否强制覆盖
}

// UpdateDiskRequest 更新已注册磁盘配置请求参数。
type UpdateDiskRequest struct {
	Label          string `json:"label"`           // 备注名
	DataSubdir     string `json:"data_subdir"`     // 盘内数据子目录
	ReserveBytes   int64  `json:"reserve_bytes"`   // 安全预留空间字节
	MaxConcurrency int    `json:"max_concurrency"` // 单盘并发写流数
	Enabled        bool   `json:"enabled"`         // 是否启用
}

// DiskBenchmarkRequest 单盘顺序写测速请求参数。
type DiskBenchmarkRequest struct {
	SizeMB int `json:"size_mb"` // 测速写入总大小（MB，默认 1024，范围 64~4096）
}

// DiskBenchmarkResult 单盘顺序写测速结果。
type DiskBenchmarkResult struct {
	DiskUUID        string  `json:"disk_uuid"`               // 磁盘 UUID
	Label           string  `json:"label,omitempty"`         // 磁盘备注名
	MountPoint      string  `json:"mount_point,omitempty"`   // 挂载点
	MediaType       string  `json:"media_type,omitempty"`    // 介质类型（HDD/SSD）
	BytesWritten    int64   `json:"bytes_written"`           // 实际写入字节数
	ElapsedMs       int64   `json:"elapsed_ms"`              // 耗时（毫秒）
	SpeedMBps       float64 `json:"speed_mbps"`              // 整体顺序写落盘速率（MB/s）
	SteadySpeedMBps float64 `json:"steady_speed_mbps"`       // 剔除前 20% 缓存预热后的稳态落盘速率（MB/s）
	DirectIO        bool    `json:"direct_io"`               // 是否启用直写（Linux O_DIRECT / Windows NO_BUFFERING）绕过系统页缓存
	USB2Warning     bool    `json:"usb2_warning"`            // 是否触发低速警告
	WarningMessage  string  `json:"warning_message"`         // 速率偏低时的排查建议
	Error           string  `json:"error,omitempty"`         // 单盘测速失败原因（批量测速时返回）
}

// DiskBatchBenchmarkRequest 多盘同步并发测速请求参数。
type DiskBatchBenchmarkRequest struct {
	DiskUUIDs []string `json:"disk_uuids"` // 待测磁盘 UUID 列表（为空时默认测全部在线已启用磁盘）
	SizeMB    int      `json:"size_mb"`    // 单盘写入总大小（MB，默认 1024，范围 64~4096）
}

// DiskBatchBenchmarkResult 多盘同步并发测速汇总结果。
type DiskBatchBenchmarkResult struct {
	DiskCount          int                   `json:"disk_count"`           // 参与并发测速的磁盘总数
	SuccessCount       int                   `json:"success_count"`        // 测速成功磁盘数
	TotalBytes         int64                 `json:"total_bytes"`          // 全部成功盘累计写入字节
	WallElapsedMs      int64                 `json:"wall_elapsed_ms"`      // 并发墙钟总耗时（毫秒）
	AggregateSpeedMBps float64               `json:"aggregate_speed_mbps"` // 真实并发聚合总速率（总字节 / 墙钟耗时，MB/s）
	SumSpeedMBps       float64               `json:"sum_speed_mbps"`       // 各盘速率算术之和（MB/s）
	BottleneckWarning  bool                  `json:"bottleneck_warning"`   // 是否检测到疑似硬盘盒/单线共享带宽瓶颈
	SummaryMessage     string                `json:"summary_message"`      // 中文瓶颈诊断结论
	Results            []DiskBenchmarkResult `json:"results"`              // 每块盘的详细测速结果
}

// PlanDownloadRequest 分盘预演请求参数。
type PlanDownloadRequest struct {
	ManifestID           string   `json:"manifest_id"`            // 目标清单 ID
	DiskUUIDs            []string `json:"disk_uuids"`             // 按优先级排序的候选 SSD UUID 列表
	OverrideReserveBytes int64    `json:"override_reserve_bytes"` // 0 表示使用各盘自身配置
}

// DiskPlanSummary 单块 SSD 在预演中的分配统计。
type DiskPlanSummary struct {
	DiskUUID      string   `json:"disk_uuid"`      // 磁盘 UUID
	Label         string   `json:"label"`          // 磁盘备注名
	MountPoint    string   `json:"mount_point"`    // 当前挂载点
	FreeBytes     int64    `json:"free_bytes"`     // 当前剩余字节
	ReserveBytes  int64    `json:"reserve_bytes"`  // 安全预留字节
	UsableBytes   int64    `json:"usable_bytes"`   // 本次可用额度
	AssignedItems int64    `json:"assigned_items"` // 分配 episode 数
	AssignedBytes int64    `json:"assigned_bytes"` // 分配预估总字节
	FullGroups    []string `json:"full_groups"`    // 整组落在该盘的 task_group
	SplitGroups   []string `json:"split_groups"`   // 因超容被拆分到多盘的 task_group
}

// DownloadPlanPreview 二级亲和分盘预演报告。
type DownloadPlanPreview struct {
	ManifestID          string            `json:"manifest_id"`            // 清单 ID
	TotalItems          int64             `json:"total_items"`            // 清单总 episode 数
	TotalBytes          int64             `json:"total_bytes"`            // 预估总字节
	UnassignedItems     int64             `json:"unassigned_items"`       // 总容量不足时无法分配的条目数
	UnassignedBytes     int64             `json:"unassigned_bytes"`       // 缺口字节数
	SingleDiskGroupRate float64           `json:"single_disk_group_rate"` // 整组同盘率（0~1）
	DiskPlans           []DiskPlanSummary `json:"disk_plans"`             // 各盘预演详情
}
