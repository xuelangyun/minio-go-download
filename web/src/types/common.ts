/** 统一 HTTP JSON 响应包装器 */
export interface ApiResponse<T> {
  /** 0 表示成功，非 0 表示业务错误码 */
  code: number;
  /** 中文提示信息 */
  message: string;
  /** 强类型业务载荷 */
  data: T;
}

/** 通用分页查询响应结构 */
export interface PageResult<T> {
  /** 当前页记录数组 */
  items: T[];
  /** 满足条件的总记录数 */
  total: number;
  /** 当前页码（从 1 开始） */
  page: number;
  /** 每页条数 */
  page_size: number;
}

/** 无载荷响应占位类型 */
export type EmptyResult = Record<string, never>;

/** 服务端安全退出请求参数 */
export interface SystemShutdownRequest {
  /** 是否等待正在下载的在途 Episode 落盘后再退出（默认 true） */
  drain_in_flight?: boolean;
  /** 已处于安全退出收尾阶段时，设为 true 可立即强制中止剩余在途传输 */
  force_abort_now?: boolean;
  /** Drain 最长等待秒数（默认 180 秒，超时后自动转为强制中止） */
  drain_timeout_sec?: number;
}

/** 服务端安全退出接口返回结构 */
export interface SystemShutdownResult {
  /** 是否已受理安全退出请求 */
  accepted: boolean;
  /** 是否已处于安全退出流程中 */
  already_shutting_down: boolean;
  /** 当前是否处于等待在途落盘的 Drain 模式 */
  drain_in_flight: boolean;
  /** 本次请求是否触发了从等待切换为立即中止 */
  force_aborted?: boolean;
  /** 触发时活跃下载批次数 */
  active_runs_count: number;
  /** 触发时正在下载的在途 Episode 条数 */
  in_flight_items: number;
  /** 触发时是否有运行中的核查任务 */
  has_active_check: boolean;
  /** 状态说明 */
  message: string;
}
