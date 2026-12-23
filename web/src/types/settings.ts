/** PostgreSQL 连接配置 */
export interface PgConnectionConfig {
  /** 数据库主机地址 */
  host: string;
  /** 数据库端口 */
  port: number;
  /** 数据库名称 */
  database: string;
  /** 登录用户名 */
  user: string;
  /** 登录密码（获取时为掩码） */
  password: string;
  /** SSL 模式 */
  ssl_mode: string;
  /** 最大连接池数 */
  max_conns: number;
}

/** MinIO 连接配置 */
export interface MinioConnectionConfig {
  /** 服务地址 */
  endpoint: string;
  /** AccessKey */
  access_key: string;
  /** SecretKey（获取时为掩码） */
  secret_key: string;
  /** 是否启用 HTTPS */
  use_ssl: boolean;
  /** 可选区域 */
  region: string;
}

/** 单盘串行顺序写模式：auto(机械盘自动启用) / on(强制开启) / off(关闭直写) */
export type SerialWriteMode = 'auto' | 'on' | 'off';

/** 全局下载吞吐与容错调优参数 */
export interface DownloadTuningConfig {
  /** 默认单盘安全预留空间（字节） */
  default_reserve_bytes: number;
  /** 默认单盘大文件并发写流数（1~16） */
  default_disk_concurrency: number;
  /** 单盘并发 Episode 流水线数（1~6，支持运行中实时热更新） */
  episode_concurrency_per_disk: number;
  /** 单盘小文件独立并发槽位数（1~16，支持运行中实时热更新） */
  small_file_concurrency: number;
  /** 大小文件分流阈值（字节，默认 4MB，小于该值走小文件轻量槽） */
  small_file_threshold_bytes: number;
  /** 是否启用逐文件强制 f.Sync() 落盘（默认关闭，支持运行中热切换） */
  enable_file_fsync: boolean;
  /** 默认掉盘等待原盘恢复秒数 */
  default_disconnect_wait_sec: number;
  /** 是否启用大文件多 Range 并发写 */
  enable_multi_range: boolean;
  /** 触发多 Range 分段阈值（字节） */
  multi_range_threshold_bytes: number;
  /** 多 Range 分段并发数 */
  multi_range_parts: number;
  /** 单文件顺序写缓冲区大小（字节） */
  write_buffer_bytes: number;
  /** 网络抖动单文件最大重试次数 */
  max_retries: number;
  /** 单盘串行顺序写模式（auto/on/off） */
  serial_write_mode: SerialWriteMode;
  /** 单盘大内存有界缓冲配额上限（MB，128~4096） */
  disk_mem_buffer_mb: number;
  /** 串行写超大文件单次突发提交块大小（MB，16/32/64） */
  serial_flush_chunk_mb: number;
}

/** 运行时配置脱敏视图 */
export interface RuntimeSettingsView {
  /** PG 配置 */
  pg: PgConnectionConfig;
  /** MinIO 配置 */
  minio: MinioConnectionConfig;
  /** 下载调优配置 */
  download_tuning: DownloadTuningConfig;
}

/** 更新运行时配置请求参数 */
export type UpdateSettingsRequest = RuntimeSettingsView;

/** PG 连通性测试结果 */
export interface ConnectionTestResult {
  /** 是否连通成功 */
  ok: boolean;
  /** 耗时毫秒 */
  latency_ms: number;
  /** 服务端版本 */
  server_version: string;
  /** 只读事务探针是否正常 */
  read_only_ok: boolean;
  /** 错误原因 */
  error: string;
}

/** MinIO 连通性测试结果 */
export interface MinioTestResult {
  /** 是否连通成功 */
  ok: boolean;
  /** 耗时毫秒 */
  latency_ms: number;
  /** 可见桶列表 */
  buckets: string[];
  /** 错误原因 */
  error: string;
}
