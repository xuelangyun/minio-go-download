/** PG 单列元数据 */
export interface PgColumnMeta {
  /** 字段名称 */
  name: string;
  /** 字段类型 */
  data_type: string;
  /** 是否允许为空 */
  nullable: boolean;
  /** 列序号 */
  ordinal_position: number;
}

/** PG 单表及其列元数据 */
export interface PgTableMeta {
  /** 模式名称 */
  schema: string;
  /** 表名称 */
  name: string;
  /** 估算总行数 */
  estimated_rows: number;
  /** 列定义列表 */
  columns: PgColumnMeta[];
}

/** SQL 查询模板实体 */
export interface SqlTemplate {
  /** 模板唯一 ID */
  template_id: string;
  /** 模板名称 */
  name: string;
  /** 关联数据集类型 */
  dataset_type: string;
  /** 完整 SQL 语句 */
  sql_text: string;
  /** 模板描述 */
  description: string;
  /** 是否内置模板 */
  is_builtin: boolean;
  /** 创建时间 */
  created_at: string;
  /** 更新时间 */
  updated_at: string;
}

/** 保存自定义 SQL 模板请求 */
export interface SaveSqlTemplateRequest {
  /** 模板 ID（新建时传空） */
  template_id: string;
  /** 模板名称 */
  name: string;
  /** 数据集类型 */
  dataset_type: string;
  /** SQL 正文 */
  sql_text: string;
  /** 说明 */
  description: string;
}

/** SQL 流式配额截断配置（0 表示不限制） */
export interface QuotaOptions {
  /** 最大累计字节数 */
  max_total_bytes: number;
  /** 最大累计时长秒数 */
  max_total_duration_sec: number;
  /** 最大条数 */
  max_row_count: number;
  /** 是否跳过空路径记录 */
  skip_empty_path: boolean;
}

/** SQL 预览列定义元数据 */
export interface SqlPreviewColumn {
  /** 列名称 */
  name: string;
  /** PG 字段类型名称 */
  data_type: string;
  /** 契约角色标识 */
  contract_role: string;
}

/** SQL 预览单个单元格值 */
export interface SqlPreviewCell {
  /** 是否为 SQL NULL */
  is_null: boolean;
  /** 格式化显示文本 */
  text: string;
}

/** SQL 预览请求参数 */
export interface SqlPreviewRequest {
  /** 待预览 SQL */
  sql_text: string;
  /** 页码 */
  page: number;
  /** 每页行数 */
  page_size: number;
  /** 是否统计总量 */
  with_stats: boolean;
  /** 可选配额截断条件 */
  quota: QuotaOptions;
}

/** SQL 预览响应载荷 */
export interface SqlPreviewResult {
  /** 列定义列表 */
  columns: SqlPreviewColumn[];
  /** 强类型行矩阵 */
  rows: SqlPreviewCell[][];
  /** 缺失必填契约列 */
  missing_required_cols: string[];
  /** 是否满足固化清单条件 */
  contract_valid: boolean;
  /** 估算总行数 */
  estimated_total_rows: number;
  /** 估算总字节数 */
  estimated_total_bytes: number;
  /** 估算总时长（秒） */
  estimated_duration: number;
  /** 查询耗时（毫秒） */
  elapsed_ms: number;
  /** 实际执行的 SQL */
  executed_sql: string;
}

/** 固化 SQLite 数据集清单请求 */
export interface CommitManifestRequest {
  /** 清单名称 */
  name: string;
  /** 备注描述 */
  description: string;
  /** 来源 SQL */
  sql_text: string;
  /** 默认数据集类型 */
  dataset_type: string;
  /** 配额截断条件 */
  quota: QuotaOptions;
}
