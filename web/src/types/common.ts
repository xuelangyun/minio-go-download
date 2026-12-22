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
