/** 创建下载批次请求参数 */
export interface CreateDownloadRunRequest {
  /** 来源清单 ID */
  manifest_id: string;
  /** 批次名称 */
  run_name: string;
  /** 有序参与 SSD UUID 列表 */
  disk_uuids: string[];
  /** 掉盘等待秒数（默认 30，0 立即切盘，-1 无限等待） */
  disconnect_wait_sec: number;
  /** 空间不足时是否允许先启动已分配项 */
  allow_partial_start: boolean;
}

/** 下载执行批次摘要 */
export interface DownloadRunSummary {
  /** 批次 UUID */
  run_id: string;
  /** 来源清单 ID */
  manifest_id: string;
  /** 来源清单名称 */
  manifest_name: string;
  /** 批次名称 */
  run_name: string;
  /** 状态枚举 */
  status: string;
  /** 掉盘等待秒数 */
  disconnect_wait_sec: number;
  /** 总条数 */
  total_items: number;
  /** 已完成条数 */
  completed_items: number;
  /** 空目录跳过条数 */
  skipped_empty_items: number;
  /** 失败条数 */
  failed_items: number;
  /** 预估总字节 */
  expected_bytes: number;
  /** 已下载字节 */
  downloaded_bytes: number;
  /** 最近错误 */
  last_error: string;
  /** 创建时间 */
  created_at: string;
  /** 启动时间 */
  started_at: string;
  /** 结束时间 */
  finished_at: string;
}

/** 批次绑定磁盘快照 */
export interface DownloadRunDisk {
  /** 记录 ID */
  id: number;
  /** 批次 ID */
  run_id: string;
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 备注名 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 数据根目录 */
  data_root: string;
  /** 调度优先级 */
  priority_order: number;
  /** 运行状态枚举 */
  runtime_state: string;
  /** 分配条数 */
  assigned_items: number;
  /** 完成条数 */
  completed_items: number;
  /** 分配字节 */
  assigned_bytes: number;
  /** 已写字节 */
  written_bytes: number;
}

/** 单批次详情与绑定磁盘 */
export interface DownloadRunDetail {
  /** 批次摘要 */
  run: DownloadRunSummary;
  /** 绑定磁盘数组 */
  disks: DownloadRunDisk[];
}

/** 单条 episode 下载执行明细 */
export interface DownloadRunItemView {
  /** 主键 ID */
  id: number;
  /** 批次 ID */
  run_id: string;
  /** 清单明细 ID */
  manifest_item_id: number;
  /** 业务 episode_id */
  episode_id: string;
  /** MinIO 桶 */
  bucket: string;
  /** MinIO 前缀 */
  minio_prefix: string;
  /** 分盘亲和分组键 */
  task_group: string;
  /** 本地相对父目录（支持任意多级） */
  parent_dir: string;
  /** 单条记录专属文件夹名 */
  folder_name: string;
  /** 数据集类型 */
  dataset_type: string;
  /** 时长秒数 */
  duration_sec: number;
  /** 扩展元数据 JSON */
  extra_meta_json: string;
  /** 分配磁盘 UUID */
  assigned_disk_uuid: string;
  /** 分配磁盘备注名 */
  assigned_disk_label: string;
  /** 相对盘数据目录路径 */
  local_rel_path: string;
  /** 状态枚举 */
  status: string;
  /** 文件数 */
  file_count: number;
  /** 预估字节 */
  expected_bytes: number;
  /** 实际字节 */
  actual_bytes: number;
  /** 重试次数 */
  retry_count: number;
  /** 掉盘改派次数 */
  reassign_count: number;
  /** 最近错误 */
  error_msg: string;
  /** 更新时间 */
  updated_at: string;
}

/** 强制切盘操作结果 */
export interface ReassignResult {
  /** 成功改派条目数 */
  reassigned_count: number;
  /** 未分配挂起条目数 */
  unassigned_count: number;
  /** 批次当前状态 */
  run_status: string;
}

/** 重试失败项操作结果 */
export interface RetryFailedResult {
  /** 重新入队条目数 */
  retried_count: number;
}
