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

/** 服务端安全退出接口返回结构 */
export interface SystemShutdownResult {
  /** 是否已受理安全退出请求 */
  accepted: boolean;
  /** 是否已处于安全退出流程中 */
  already_shutting_down: boolean;
  /** 触发时活跃下载批次数 */
  active_runs_count: number;
  /** 触发时是否有运行中的核查任务 */
  has_active_check: boolean;
  /** 状态说明 */
  message: string;
}
