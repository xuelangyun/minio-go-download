/** SQLite 数据集清单摘要 */
export interface ManifestSummary {
  /** 清单 UUID */
  manifest_id: string;
  /** 清单名称 */
  name: string;
  /** 备注说明 */
  description: string;
  /** 来源 SQL */
  source_sql: string;
  /** 截断配额 JSON */
  quota_json: string;
  /** 主数据集类型 */
  dataset_type: string;
  /** 总 episode 数 */
  total_items: number;
  /** 任务分组数 */
  total_groups: number;
  /** 预估总字节 */
  total_expected_size: number;
  /** 预估总时长（秒） */
  total_duration_sec: number;
  /** 固化时去重跳过的重复记录数 */
  duplicate_skipped: number;
  /** 历史关联下载批次数 */
  run_count: number;
  /** 创建时间 */
  created_at: string;
  /** 更新时间 */
  updated_at: string;
}

/** 单个 task_group 分布统计 */
export interface ManifestGroupStat {
  /** 任务分组名 */
  task_group: string;
  /** 组内 episode 数 */
  item_count: number;
  /** 组内预估字节 */
  expected_bytes: number;
  /** 组内预估时长（秒） */
  duration_sec: number;
}

/** 清单详情与任务分组分布 */
export interface ManifestDetail extends ManifestSummary {
  /** 各任务分组分布列表 */
  groups: ManifestGroupStat[];
}

/** 清单明细快照条目（业务标识、亲和分组与本地目录结构分离） */
export interface ManifestItem {
  /** 主键 ID */
  id: number;
  /** 所属清单 ID */
  manifest_id: string;
  /** 业务记录原始 ID（纯溯源标识） */
  episode_id: string;
  /** 解析后的真实 MinIO 桶 */
  bucket: string;
  /** 规范化 MinIO 前缀 */
  minio_prefix: string;
  /** 分盘亲和分组键（同组优先落同一块 SSD） */
  task_group: string;
  /** 本地相对父目录（支持任意多级 '/' 分隔） */
  parent_dir: string;
  /** 单条记录专属文件夹名 */
  folder_name: string;
  /** 规范化后的最终本地相对路径 */
  local_rel_path: string;
  /** 预估大小 */
  expected_size: number;
  /** 预估时长（秒） */
  duration_sec: number;
  /** 数据集类型 */
  dataset_type: string;
  /** SQL 扩展列 JSON */
  extra_meta_json: string;
}

/** 修改清单名称与描述请求 */
export interface UpdateManifestRequest {
  /** 新名称 */
  name: string;
  /** 新备注 */
  description: string;
}
