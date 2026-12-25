package model

// ServerConfig HTTP 服务与运行目录配置。
type ServerConfig struct {
	Host    string `json:"host"`     // 监听地址
	Port    int    `json:"port"`     // 监听端口
	DataDir string `json:"data_dir"` // 本地数据目录（存放 SQLite 与日志）
}

// PgConnectionConfig PostgreSQL 连接配置。
type PgConnectionConfig struct {
	Host     string `json:"host"`      // 数据库主机地址
	Port     int    `json:"port"`      // 数据库端口
	Database string `json:"database"`  // 数据库名称
	User     string `json:"user"`      // 登录用户名
	Password string `json:"password"`  // 登录密码
	SSLMode  string `json:"ssl_mode"`  // SSL 模式，默认 disable
	MaxConns int32  `json:"max_conns"` // 连接池最大连接数
}

// MinioConnectionConfig MinIO 连接配置。
type MinioConnectionConfig struct {
	Endpoint  string `json:"endpoint"`   // 服务地址（支持带 http(s):// 或纯 host:port）
	AccessKey string `json:"access_key"` // 访问密钥 AccessKey
	SecretKey string `json:"secret_key"` // 访问密钥 SecretKey
	UseSSL    bool   `json:"use_ssl"`    // 是否启用 HTTPS
	Region    string `json:"region"`     // 可选区域名称
}

const (
	// SerialWriteModeAuto 自动模式：Linux 下识别为 HDD 机械盘自动启用大内存有界缓冲 + 单盘串行顺序写，SSD 保持零开销直写。
	SerialWriteModeAuto = "auto"
	// SerialWriteModeOn 强制对所有目标盘启用大内存有界缓冲 + 单盘串行顺序写。
	SerialWriteModeOn = "on"
	// SerialWriteModeOff 关闭串行写缓冲，所有目标盘走常规直写。
	SerialWriteModeOff = "off"
)

// DownloadTuningConfig 全局下载吞吐与容错调优参数。
type DownloadTuningConfig struct {
	DefaultReserveBytes       int64  `json:"default_reserve_bytes"`        // 默认单盘安全预留空间（默认 5GB）
	DefaultDiskConcurrency    int    `json:"default_disk_concurrency"`     // 默认单盘大文件并发写流数（1~16，默认 4）
	EpisodeConcurrencyPerDisk int    `json:"episode_concurrency_per_disk"` // 单盘并发 Episode 流水线数（1~16，默认 2，支持运行中热更新）
	SmallFileConcurrency      int    `json:"small_file_concurrency"`       // 单盘小文件独立并发流数（1~16，默认 6，不抢占大文件槽位）
	SmallFileThresholdBytes   int64  `json:"small_file_threshold_bytes"`   // 大小文件分流阈值（默认 4MB，小于该值走小文件轻量槽）
	EnableFileFsync           bool   `json:"enable_file_fsync"`            // 是否启用逐文件强制 f.Sync() 落盘（默认 false，依赖 .staging + 原子 Rename 保障完整性）
	DefaultDisconnectWaitSec  int    `json:"default_disconnect_wait_sec"`  // 默认掉盘等待原盘恢复秒数
	EnableMultiRange          bool   `json:"enable_multi_range"`           // 是否启用大文件多 Range 并发分段写
	MultiRangeThresholdBytes  int64  `json:"multi_range_threshold_bytes"`  // 触发多 Range 分段的大文件阈值
	MultiRangeParts           int    `json:"multi_range_parts"`            // 大文件分段并发数
	WriteBufferBytes          int    `json:"write_buffer_bytes"`           // 单文件顺序写缓冲区大小（默认 8MB）
	MaxRetries                int    `json:"max_retries"`                  // 网络抖动单文件最大重试次数
	SerialWriteMode           string `json:"serial_write_mode"`            // 单盘串行顺序写模式（auto/on/off，默认 auto）
	DiskMemBufferMB           int    `json:"disk_mem_buffer_mb"`           // 单盘大内存有界缓冲配额上限（MB，128~4096，默认 1024）
	SerialFlushChunkMB        int    `json:"serial_flush_chunk_mb"`        // 串行写超大文件单次突发提交块大小（MB，16/32/64，默认 32）
}

// RuntimeSettingsView 返回给前端的脱敏运行时配置视图。
type RuntimeSettingsView struct {
	PG             PgConnectionConfig    `json:"pg"`              // PG 配置（密码已掩码）
	MinIO          MinioConnectionConfig `json:"minio"`           // MinIO 配置（密钥已掩码）
	DownloadTuning DownloadTuningConfig  `json:"download_tuning"` // 全局下载调优配置
}

// UpdateSettingsRequest 更新运行时配置的请求体。
type UpdateSettingsRequest struct {
	PG             PgConnectionConfig    `json:"pg"`              // 待保存的 PG 配置（密码为空或掩码时保留旧值）
	MinIO          MinioConnectionConfig `json:"minio"`           // 待保存的 MinIO 配置（密钥为空或掩码时保留旧值）
	DownloadTuning DownloadTuningConfig  `json:"download_tuning"` // 待保存的下载调优参数
}

// ConnectionTestResult PG 连通性测试结果。
type ConnectionTestResult struct {
	OK            bool   `json:"ok"`             // 是否连通成功
	LatencyMs     int64  `json:"latency_ms"`     // 探针耗时（毫秒）
	ServerVersion string `json:"server_version"` // PG 服务端版本字符串
	ReadOnlyOK    bool   `json:"read_only_ok"`   // 只读事务探针是否正常
	Error         string `json:"error"`          // 失败时的错误原因
}

// MinioTestResult MinIO 连通性测试结果。
type MinioTestResult struct {
	OK        bool     `json:"ok"`         // 是否连通成功
	LatencyMs int64    `json:"latency_ms"` // 探针耗时（毫秒）
	Buckets   []string `json:"buckets"`    // 当前凭证可见的桶名列表
	Error     string   `json:"error"`      // 失败时的错误原因
}
