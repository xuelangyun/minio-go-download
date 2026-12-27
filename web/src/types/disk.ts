/** 盘根目录身份标识文件结构 */
export interface DiskIdentityFile {
  /** 磁盘唯一 UUID */
  disk_uuid: string;
  /** 备注名 */
  label: string;
  /** 数据子目录 */
  data_subdir: string;
  /** 首次注册时间 */
  created_at: string;
  /** 应用签名 */
  app_signature: string;
}

/** OS 扫描到的挂载卷 */
export interface DetectedVolume {
  /** 挂载点路径 */
  mount_point: string;
  /** 设备名或卷标 */
  device_name: string;
  /** 文件系统类型 */
  file_system: string;
  /** 驱动器类型 */
  drive_type: string;
  /** 存储介质类型（SSD/HDD，Linux 通过 sysfs rotational 自动识别） */
  media_type?: string;
  /** 总容量字节 */
  total_bytes: number;
  /** 可用容量字节 */
  free_bytes: number;
  /** 是否受保护系统盘 */
  is_system_disk: boolean;
  /** 系统盘保护说明 */
  system_reason: string;
  /** 是否只读挂载 */
  is_read_only: boolean;
  /** 根目录身份文件 */
  identity: DiskIdentityFile | null;
  /** 匹配到的已注册 UUID */
  registered_uuid: string;
  /** 本次扫描是否触发自动重绑 */
  auto_rebound: boolean;
}

/** 操作系统块设备实时 IO 遥测（Linux 通过 sysfs 零 CGO 采集） */
export interface DiskIOStats {
  /** 当前平台是否支持块设备 IO 采集（Linux 为 true） */
  supported: boolean;
  /** 物理块设备名（如 sdah / nvme0n1） */
  device_name: string;
  /** 磁盘 IO 繁忙度百分比（0~100，对应 iostat %util） */
  util_pct: number;
  /** 物理盘实时写吞吐（MB/s，含内核回写与后台 IO） */
  write_mbps: number;
  /** 物理盘实时读吞吐（MB/s） */
  read_mbps: number;
  /** 平均写延迟（毫秒，对应 iostat w_await） */
  write_await_ms: number;
  /** 当前进行中的块设备 IO 队列深度 */
  in_flight: number;
}

/** 磁盘挂载参数与内核块队列自动调优结果（Linux 在线生效） */
export interface DiskWriteTuning {
  /** 当前平台是否支持挂载与块层自动调优 */
  supported: boolean;
  /** 是否已实际修改任意挂载或块队列参数 */
  applied: boolean;
  /** 识别到的底层物理块设备名 */
  device_name?: string;
  /** 识别到的介质类型（HDD/SSD） */
  media_type?: string;
  /** 识别到的总线类型（USB/NVMe/SAS-SATA） */
  bus_type?: string;
  /** 识别到的文件系统类型 */
  file_system?: string;
  /** 是否执行了在线 remount 补齐 noatime,nodiratime */
  remounted: boolean;
  /** 调优后的关键挂载选项摘要 */
  mount_opts?: string;
  /** 本次实际应用的参数变更项列表 */
  applied_list?: string[];
  /** 跳过调优的原因说明 */
  skipped_note?: string;
}

/** 已注册磁盘实时在线视图 */
export interface RegisteredDiskView {
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 备注名称 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 数据子目录 */
  data_subdir: string;
  /** 安全预留空间字节 */
  reserve_bytes: number;
  /** 单盘并发写流数 */
  max_concurrency: number;
  /** 最近一次顺序写测速（MB/s） */
  last_speed_mbps: number;
  /** 是否启用参与调度 */
  enabled: boolean;
  /** 创建时间 */
  created_at: string;
  /** 更新时间 */
  updated_at: string;
  /** 实际数据根目录 */
  data_root: string;
  /** 实时识别的存储介质类型（SSD/HDD） */
  media_type?: string;
  /** 是否在线可写 */
  online: boolean;
  /** 实时总容量 */
  total_bytes: number;
  /** 实时可用容量 */
  free_bytes: number;
  /** 扣除预留后的可用额度 */
  usable_bytes: number;
  /** 是否系统盘 */
  is_system_disk: boolean;
  /** 身份文件是否匹配 */
  identity_valid: boolean;
  /** 离线原因 */
  offline_reason: string;
  /** 操作系统块设备实时 IO（Linux 可用） */
  io?: DiskIOStats;
  /** 最近一次自动写入参数调优状态（Linux 可用） */
  write_tuning?: DiskWriteTuning;
}

/** 注册磁盘或手动目录请求 */
export interface RegisterDiskRequest {
  /** 挂载点或目录路径 */
  mount_point: string;
  /** 备注名 */
  label: string;
  /** 数据子目录 */
  data_subdir: string;
  /** 预留空间字节 */
  reserve_bytes: number;
  /** 单盘并发数 */
  max_concurrency: number;
  /** 是否启用 */
  enabled: boolean;
  /** 是否允许覆盖已有身份文件 */
  force_overwrite_identity: boolean;
}

/** 更新磁盘配置请求 */
export interface UpdateDiskRequest {
  /** 备注名 */
  label: string;
  /** 数据子目录 */
  data_subdir: string;
  /** 预留空间字节 */
  reserve_bytes: number;
  /** 单盘并发写流数 */
  max_concurrency: number;
  /** 是否启用 */
  enabled: boolean;
}

/** 单盘测速请求 */
export interface DiskBenchmarkRequest {
  /** 测速写入总大小（MB） */
  size_mb: number;
}

/** 单盘测速结果 */
export interface DiskBenchmarkResult {
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 磁盘备注名 */
  label?: string;
  /** 挂载点 */
  mount_point?: string;
  /** 介质类型（HDD/SSD） */
  media_type?: string;
  /** 写入字节数 */
  bytes_written: number;
  /** 耗时毫秒 */
  elapsed_ms: number;
  /** 整体顺序写落盘速率（MB/s） */
  speed_mbps: number;
  /** 剔除前 20% 缓存预热后的稳态落盘速率（MB/s） */
  steady_speed_mbps?: number;
  /** 是否启用直写（Linux O_DIRECT / Windows NO_BUFFERING）绕过系统页缓存 */
  direct_io?: boolean;
  /** 是否触发低速降级警告 */
  usb2_warning: boolean;
  /** 警告提示 */
  warning_message: string;
  /** 单盘失败错误（批量测速时返回） */
  error?: string;
}

/** 多盘同步并发测速请求 */
export interface DiskBatchBenchmarkRequest {
  /** 待测磁盘 UUID 列表（为空时默认测全部在线启用盘） */
  disk_uuids: string[];
  /** 单盘写入总大小（MB） */
  size_mb: number;
}

/** 多盘同步并发测速汇总结果 */
export interface DiskBatchBenchmarkResult {
  /** 参与并发测速的磁盘总数 */
  disk_count: number;
  /** 测速成功磁盘数 */
  success_count: number;
  /** 全部成功盘累计写入字节 */
  total_bytes: number;
  /** 并发墙钟总耗时（毫秒） */
  wall_elapsed_ms: number;
  /** 真实并发聚合总速率（总字节 / 墙钟耗时，MB/s） */
  aggregate_speed_mbps: number;
  /** 各盘速率算术之和（MB/s） */
  sum_speed_mbps: number;
  /** 是否检测到疑似硬盘盒/单线共享带宽瓶颈 */
  bottleneck_warning: boolean;
  /** 中文瓶颈诊断结论 */
  summary_message: string;
  /** 每块盘的详细测速结果 */
  results: DiskBenchmarkResult[];
}

/** 分盘预演请求 */
export interface PlanDownloadRequest {
  /** 目标清单 ID */
  manifest_id: string;
  /** 有序候选 SSD UUID 列表 */
  disk_uuids: string[];
  /** 可选覆盖预留空间 */
  override_reserve_bytes: number;
}

/** 单盘预演汇总 */
export interface DiskPlanSummary {
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 备注名 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 剩余字节 */
  free_bytes: number;
  /** 预留字节 */
  reserve_bytes: number;
  /** 可用额度 */
  usable_bytes: number;
  /** 分配条数 */
  assigned_items: number;
  /** 分配字节 */
  assigned_bytes: number;
  /** 整组落盘的分组列表 */
  full_groups: string[];
  /** 拆分到多盘的分组列表 */
  split_groups: string[];
}

/** 二级亲和分盘预演报告 */
export interface DownloadPlanPreview {
  /** 清单 ID */
  manifest_id: string;
  /** 总条数 */
  total_items: number;
  /** 总预估字节 */
  total_bytes: number;
  /** 无法分配条目数 */
  unassigned_items: number;
  /** 缺口字节数 */
  unassigned_bytes: number;
  /** 整组同盘率（0~1） */
  single_disk_group_rate: number;
  /** 各盘预演详情 */
  disk_plans: DiskPlanSummary[];
}
