/** PG 核查表状态统计 */
export interface CheckerTableStats {
  /** 数据集类型（galbot_v22 / kupasi_v21） */
  dataset_type: string;
  /** PG 核查表名称 */
  table_name: string;
  /** 源表总记录数 */
  source_total: number;
  /** 已核查总数 */
  total_checked: number;
  /** normal 正常数 */
  normal_count: number;
  /** missing_mcap 数 */
  missing_mcap: number;
  /** missing_video 数 */
  missing_video: number;
  /** partial_other 数 */
  partial_other: number;
  /** empty 空目录数 */
  empty_count: number;
  /** error 异常数 */
  error_count: number;
}

/** 本地核查任务历史摘要 */
export interface CheckJobSummary {
  /** 核查任务 UUID */
  check_job_id: string;
  /** 数据集类型 */
  dataset_type: string;
  /** 运行模式 */
  mode: string;
  /** stale 复检天数 */
  stale_days: number;
  /** 银河2.1 是否包含 del_flag=1 */
  include_deleted: boolean;
  /** 是否重试历史 error */
  retry_errors: boolean;
  /** 并发数 */
  workers: number;
  /** 批量 Upsert 大小 */
  batch_size: number;
  /** 过滤起始时间 */
  start_time: string;
  /** 过滤截止时间 */
  end_time: string;
  /** 扫描上限 */
  limit_count: number;
  /** 状态 */
  status: string;
  /** 目标总数 */
  total_target: number;
  /** 已扫描数 */
  scanned_count: number;
  /** normal 数 */
  normal_count: number;
  /** missing_mcap 数 */
  missing_mcap: number;
  /** missing_video 数 */
  missing_video: number;
  /** partial_other 数 */
  partial_other: number;
  /** empty 数 */
  empty_count: number;
  /** error 数 */
  error_count: number;
  /** 最近错误 */
  last_error: string;
  /** 启动时间 */
  started_at: string;
  /** 结束时间 */
  finished_at: string;
}

/** 启动 PG 核查任务请求 */
export interface StartCheckJobRequest {
  /** 数据集类型 */
  dataset_type: string;
  /** 核查模式（incremental/stale/force） */
  mode: string;
  /** stale 复检天数 */
  stale_days: number;
  /** 银河2.1 是否包含 del_flag=1 */
  include_deleted: boolean;
  /** 是否重试 error */
  retry_errors: boolean;
  /** 是否同时重试 empty */
  retry_empty: boolean;
  /** 并发协程数 */
  workers: number;
  /** 批量写入大小 */
  batch_size: number;
  /** 起始时间 */
  start_time: string;
  /** 截止时间 */
  end_time: string;
  /** 最多条数 */
  limit_count: number;
  /** 可选定向 episode_id 列表 */
  episode_ids: string[];
}
