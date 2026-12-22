package model

// ServerConfig HTTP 服务与运行目录配置。
type ServerConfig struct {
	Host    string `yaml:"host" json:"host"`         // 监听地址
	Port    int    `yaml:"port" json:"port"`         // 监听端口
	DataDir string `yaml:"data_dir" json:"data_dir"` // 本地数据目录（存放 SQLite 与日志）
}

// PgConnectionConfig PostgreSQL 连接配置。
type PgConnectionConfig struct {
	Host     string `yaml:"host" json:"host"`           // 数据库主机地址
	Port     int    `yaml:"port" json:"port"`           // 数据库端口
	Database string `yaml:"database" json:"database"`   // 数据库名称
	User     string `yaml:"user" json:"user"`           // 登录用户名
	Password string `yaml:"password" json:"password"`   // 登录密码
	SSLMode  string `yaml:"ssl_mode" json:"ssl_mode"`   // SSL 模式，默认 disable
	MaxConns int32  `yaml:"max_conns" json:"max_conns"` // 连接池最大连接数
}

// MinioConnectionConfig MinIO 连接配置。
type MinioConnectionConfig struct {
	Endpoint  string `yaml:"endpoint" json:"endpoint"`     // 服务地址（支持带 http(s):// 或纯 host:port）
	AccessKey string `yaml:"access_key" json:"access_key"` // 访问密钥 AccessKey
	SecretKey string `yaml:"secret_key" json:"secret_key"` // 访问密钥 SecretKey
	UseSSL    bool   `yaml:"use_ssl" json:"use_ssl"`       // 是否启用 HTTPS
	Region    string `yaml:"region" json:"region"`         // 可选区域名称
}

// DownloadTuningConfig 全局下载吞吐与容错调优参数。
type DownloadTuningConfig struct {
	DefaultReserveBytes      int64 `yaml:"default_reserve_bytes" json:"default_reserve_bytes"`             // 默认单盘安全预留空间（默认 5GB）
	DefaultDiskConcurrency   int   `yaml:"default_disk_concurrency" json:"default_disk_concurrency"`       // 默认单盘并发写流数（建议 2~4）
	DefaultDisconnectWaitSec int   `yaml:"default_disconnect_wait_sec" json:"default_disconnect_wait_sec"` // 默认掉盘等待原盘恢复秒数
	EnableMultiRange         bool  `yaml:"enable_multi_range" json:"enable_multi_range"`                   // 是否启用大文件多 Range 并发分段写
	MultiRangeThresholdBytes int64 `yaml:"multi_range_threshold_bytes" json:"multi_range_threshold_bytes"` // 触发多 Range 分段的大文件阈值
	MultiRangeParts          int   `yaml:"multi_range_parts" json:"multi_range_parts"`                     // 大文件分段并发数
	WriteBufferBytes         int   `yaml:"write_buffer_bytes" json:"write_buffer_bytes"`                   // 单文件顺序写缓冲区大小（默认 4MB）
	MaxRetries               int   `yaml:"max_retries" json:"max_retries"`                                 // 网络抖动单文件最大重试次数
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
