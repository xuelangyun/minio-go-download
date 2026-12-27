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

/** 恢复下载批次或换盘重分配请求参数（可选） */
export interface ResumeRunRequest {
  /** 显式指定要追加或重新激活的目标盘 UUID 列表（有序，不会拉入未勾选的其他盘） */
  disk_uuids?: string[];
  /** 是否按各在线盘真实剩余空间同步修剪超配盘尾部的待下队列并重分配 */
  rebalance_oversubscribed?: boolean;
}

/** 移出单盘并改派请求参数 */
export interface RemoveDiskRequest {
  /** 是否同时物理删除本批次该盘已完成目录与随盘 CSV 后全部重新改派 */
  delete_completed_data?: boolean;
}

/** 移出磁盘前待核对的已完成目录预览条目 */
export interface RemoveDiskItemPreview {
  /** download_run_items 主键 ID */
  item_id: number;
  /** 业务 episode_id */
  episode_id: string;
  /** 相对数据根目录路径 */
  local_rel_path: string;
  /** 物理完整路径 */
  full_path: string;
  /** 文件数 */
  file_count: number;
  /** 已落盘字节 */
  actual_bytes: number;
  /** 物理目录当前是否存在 */
  exists_on_disk: boolean;
  /** 同盘其他未取消批次也引用该目录（删除时自动跳过物理删除防误删） */
  shared_by_other_run?: boolean;
}

/** 移出磁盘前的待影响数据与待删目录核对预览 */
export interface RemoveDiskPreview {
  /** 批次 ID */
  run_id: string;
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 磁盘备注名 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 数据根目录 */
  data_root: string;
  /** 当前磁盘是否在线可安全删除 */
  disk_online: boolean;
  /** 未完成条数 */
  pending_items: number;
  /** 已完成条数 */
  completed_items: number;
  /** 空目录跳过条数 */
  skipped_empty_items: number;
  /** 失败条数 */
  failed_items: number;
  /** 已完成总字节 */
  completed_bytes: number;
  /** 随盘清单路径 */
  manifest_csv_path: string;
  /** 随盘清单当前是否存在 */
  manifest_csv_exists: boolean;
  /** 同时正在使用该盘的其他活跃批次名称 */
  other_active_run_names?: string[];
  /** 待删除目录核对样本（最多前 100 条） */
  completed_sample: RemoveDiskItemPreview[];
  /** 是否还有更多已完成目录 */
  has_more_completed: boolean;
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

/** 单盘在当前批次中承接的单个 task_group 分布统计 */
export interface DiskTaskGroupStat {
  /** 任务分组名 */
  task_group: string;
  /** 该盘承接的该组条目数 */
  item_count: number;
  /** 该盘承接的该组预估总字节 */
  expected_bytes: number;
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
  /** 非活跃批次详情接口实时核验该 UUID 物理盘当前是否在位 */
  disk_online?: boolean;
  /** 实时核验不在位原因（如已换盘/未挂载） */
  disk_offline_reason?: string;
  /** 本盘承接的 task_group 分布（按预估字节降序，仅详情接口按需填充） */
  task_groups?: DiskTaskGroupStat[];
}

/** 单批次详情与绑定磁盘 */
export interface DownloadRunDetail {
  /** 批次摘要 */
  run: DownloadRunSummary;
  /** 绑定磁盘数组 */
  disks: DownloadRunDisk[];
  /** 独立统计的待分配 PENDING 条目数 */
  unassigned_items?: number;
  /** 独立统计的待分配 PENDING 预估字节 */
  unassigned_bytes?: number;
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

/** 强制切盘或单盘移出操作结果 */
export interface ReassignResult {
  /** 成功改派条目数 */
  reassigned_count: number;
  /** 未分配挂起条目数 */
  unassigned_count: number;
  /** 批次当前状态 */
  run_status: string;
  /** 该盘是否已从本批次彻底移除 */
  disk_removed?: boolean;
  /** 本次物理删除并重新改派的已完成条目数 */
  deleted_completed_items?: number;
  /** 本次物理删除释放的已完成数据字节数 */
  deleted_completed_bytes?: number;
}

/** 重试失败项操作结果 */
export interface RetryFailedResult {
  /** 重新重置为待处理的失败条目数 */
  retried_count: number;
  /** 操作后的批次状态 */
  run_status?: string;
  /** 是否已自动启动下载（暂停批次保持暂停为 false） */
  auto_started?: boolean;
}
