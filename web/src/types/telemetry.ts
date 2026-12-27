import type { CheckJobSummary } from './checker';
import type { ConsolidationJobTelemetry } from './consolidate';
import type { DiskIOStats } from './disk';

/** 单盘实时运行态遥测 */
export interface DiskTelemetry {
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 磁盘备注名 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 磁盘介质类型（SSD/HDD） */
  media_type?: string;
  /** 最近一次单盘顺序写基准测速值（MB/s，0 或未返回表示未测速） */
  benchmark_speed_mbps?: number;
  /** 运行状态枚举 */
  runtime_state: string;
  /** 瞬时写入速率（MB/s） */
  speed_mbps: number;
  /** 磁盘总容量字节（用于计算空间水位百分比） */
  total_bytes?: number;
  /** 实时剩余空间字节 */
  free_bytes: number;
  /** 安全预留空间字节 */
  reserve_bytes: number;
  /** 本盘当前分配预估总字节 */
  assigned_bytes?: number;
  /** 本批次累计已写字节 */
  written_bytes: number;
  /** 本盘预计剩余秒数（0 表示本盘已完成，-1 表示未知或未在下载） */
  eta_seconds?: number;
  /** 归属总条数 */
  assigned_items: number;
  /** 已完成条数 */
  completed_items: number;
  /** 当前活跃并发写文件数 */
  active_files: number;
  /** 是否启用单盘大内存缓冲串行顺序写 */
  serial_write_active?: boolean;
  /** 串行写队列待落盘任务块数 */
  serial_pending_jobs?: number;
  /** 当前内存缓冲占用字节 */
  buffer_used_bytes?: number;
  /** 当前内存缓冲配额上限字节 */
  buffer_cap_bytes?: number;
  /** 操作系统块设备实时 IO（Linux 可用） */
  io?: DiskIOStats;
  /** WAITING_RECONNECT 剩余等待秒数（-1 无限等待） */
  reconnect_remain_sec: number;
  /** 最近错误 */
  last_error: string;
}

/** 活跃下载批次实时摘要 */
export interface ActiveRunTelemetry {
  /** 批次 ID */
  run_id: string;
  /** 批次名称 */
  run_name: string;
  /** 批次状态 */
  status: string;
  /** 所有盘总瞬时速率（MB/s） */
  total_speed_mbps: number;
  /** 平均速率（MB/s） */
  avg_speed_mbps: number;
  /** 总条数 */
  total_items: number;
  /** 已完成条数 */
  completed_items: number;
  /** 空目录跳过条数 */
  skipped_empty_items: number;
  /** 失败条数 */
  failed_items: number;
  /** 未分配挂起条数 */
  unassigned_items?: number;
  /** 未分配挂起预估字节 */
  unassigned_bytes?: number;
  /** 预估总字节 */
  expected_bytes: number;
  /** 已下载字节 */
  downloaded_bytes: number;
  /** 预计剩余秒数（-1 未知） */
  eta_seconds: number;
  /** 各盘实时遥测 */
  disks: DiskTelemetry[];
}

/** 服务端安全退出实时收尾状态 */
export interface ShutdownStatus {
  /** 是否正在执行安全退出 */
  active: boolean;
  /** 退出模式：drain（等在途落盘）或 immediate（立即中止） */
  mode: 'drain' | 'immediate' | string;
  /** 剩余正在下载的在途 Episode 条数 */
  in_flight_items: number;
  /** 剩余活跃写入文件路数 */
  active_files: number;
  /** 已进入安全退出流程秒数 */
  elapsed_sec: number;
  /** Drain 最长等待秒数（0 表示立即中止模式） */
  timeout_sec: number;
  /** 退出触发来源 */
  reason: string;
}

/** 500ms SSE 实时遥测顶层帧 */
export interface TelemetryFrame {
  /** 服务器毫秒时间戳 */
  timestamp_ms: number;
  /** 当前活跃下载批次 */
  active_runs: ActiveRunTelemetry[];
  /** 当前活跃 PG 核查任务 */
  active_check: CheckJobSummary | null;
  /** 当前活跃或暂停的盘间任务归类作业 */
  active_consolidation?: ConsolidationJobTelemetry | null;
  /** 服务端安全退出实时进度（正常运行时为空） */
  shutdown?: ShutdownStatus | null;
}
