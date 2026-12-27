/** 批次或单盘数据核对请求参数 */
export interface VerifyRunDataRequest {
  /** 指定核对的单盘 UUID（为空表示全批次全部绑定盘） */
  disk_uuid?: string;
  /** 是否递归遍历目录内真实文件总字节（默认 false 仅核验单条数据文件夹存在性） */
  deep_check_size?: boolean;
}

/** 核对缺失项一键重置补下请求参数 */
export interface RequeueMissingItemsRequest {
  /** 指定单盘 UUID（为空表示全批次全部在线绑定盘） */
  disk_uuid?: string;
  /** 可选限定仅复核并重置指定 item_id（为空则扫描范围内全部实盘缺失项） */
  item_ids?: number[];
  /** 已完结批次重置后是否自动拉起补下（暂停批次严格保持暂停） */
  auto_start?: boolean;
}

/** 核对缺失项一键重置补下结果 */
export interface RequeueMissingItemsResult {
  /** 实际重置为 PENDING 待补下的条数 */
  requeued_count: number;
  /** 本次重置涉及的原记账字节数 */
  requeued_bytes: number;
  /** 原盘空间充足、留在原盘补下的条数 */
  kept_on_original_disk: number;
  /** 原盘空间不足、已改派到本批次其他健康盘的条数 */
  reassigned_to_other_disk: number;
  /** 全部在线绑定盘空间不足、转待分配挂起的条数 */
  unassigned_count: number;
  /** 二次实时复核发现实盘已存在而跳过的条数 */
  skipped_present_count?: number;
  /** 二次实时复核发现落在其他在线盘（跨盘偏移）而跳过的条数 */
  skipped_misplaced_count?: number;
  /** 因磁盘离线未执行重置的磁盘名称列表 */
  skipped_offline_disks?: string[];
  /** 已同步刷新（或移空删除）随盘 CSV 的磁盘名称列表 */
  csv_synched_disks?: string[];
  /** 操作后的批次状态 */
  run_status: string;
  /** 是否已自动拉起或注入运行中批次开始补下 */
  auto_started?: boolean;
}

/** 核对异常样本项 */
export interface VerifyIssueSample {
  /** 异常类型：MISSING / MISPLACED / SIZE_MISMATCH / DUPLICATE_RESIDUAL */
  issue_type: string;
  /** download_run_items 主键 ID */
  item_id: number;
  /** 业务 episode_id */
  episode_id: string;
  /** 任务分组名 */
  task_group: string;
  /** 台账记录磁盘 UUID */
  disk_uuid: string;
  /** 台账记录磁盘备注名 */
  disk_label: string;
  /** 盘内相对路径 */
  local_rel_path: string;
  /** 核验完整物理路径 */
  full_path: string;
  /** 台账记录应有字节数 */
  expected_bytes: number;
  /** 深度核对实测磁盘字节数 */
  actual_disk_bytes?: number;
  /** 偏移或残留场景下对应的另一块盘备注名 */
  found_on_disk_label?: string;
  /** 中文异常说明 */
  message: string;
}

/** 单盘核对汇总 */
export interface DiskVerificationSummary {
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 磁盘备注名 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 数据根目录 */
  data_root: string;
  /** 物理盘是否在线且身份匹配 */
  online: boolean;
  /** 离线原因 */
  offline_reason?: string;
  /** 台账归属总条数 */
  total_assigned_items: number;
  /** 台账应落盘 COMPLETED 条数 */
  completed_expected_items: number;
  /** 台账应落盘字节数 */
  completed_expected_bytes: number;
  /** 实盘核验通过条数 */
  verified_items: number;
  /** 实盘核验通过字节数 */
  verified_bytes: number;
  /** 实盘缺失条数 */
  missing_items: number;
  /** 实盘缺失字节数 */
  missing_bytes: number;
  /** 本盘缺失但在其他绑定盘发现的偏移条数 */
  misplaced_items: number;
  /** 深度核对大小不一致条数 */
  size_mismatch_items: number;
  /** 空目录跳过条数 */
  skipped_empty_items: number;
  /** 排队/下载中/失败条数 */
  pending_or_failed_items: number;
  /** 离线未能实盘核验的条数 */
  offline_unchecked_items: number;
  /** 离线未能实盘核验的字节数 */
  offline_unchecked_bytes: number;
  /** 累计归类移入条数 */
  moved_in_items: number;
  /** 累计归类移入字节数 */
  moved_in_bytes: number;
  /** 累计归类移出条数 */
  moved_out_items: number;
  /** 累计归类移出字节数 */
  moved_out_bytes: number;
  /** 已移出源盘仍残留的重复目录数 */
  residual_duplicate_items: number;
  /** 随盘 manifest_<run_id>.csv 是否存在 */
  manifest_csv_exists: boolean;
}

/** 批次或单盘数据核对完整报告 */
export interface RunVerificationReport {
  /** 批次 ID */
  run_id: string;
  /** 批次名称 */
  run_name: string;
  /** 批次状态 */
  run_status: string;
  /** 核对范围单盘 UUID（空表示全批次） */
  scope_disk_uuid?: string;
  /** 是否执行了内部文件大小深度核对 */
  deep_check_size: boolean;
  /** 核对完成时间 */
  checked_at: string;
  /** 核对耗时（毫秒） */
  duration_ms: number;
  /** 核对范围是否全部通过无缺失无残留 */
  all_passed: boolean;
  /** 批次台账总条数 */
  run_total_items: number;
  /** 批次台账总预估字节 */
  run_expected_bytes: number;
  /** 批次台账已完成条数 */
  run_completed_items: number;
  /** 批次台账空跳过条数 */
  run_skipped_empty_items: number;
  /** 批次台账失败条数 */
  run_failed_items: number;
  /** 批次台账未完成条数 */
  run_pending_items: number;
  /** 未分配挂起条数 */
  unassigned_items: number;
  /** 范围合计实盘通过条数 */
  verified_items: number;
  /** 范围合计实盘通过字节数 */
  verified_bytes: number;
  /** 范围合计缺失条数 */
  missing_items: number;
  /** 范围合计缺失字节数 */
  missing_bytes: number;
  /** 范围合计跨盘偏移条数 */
  misplaced_items: number;
  /** 范围合计大小不一致条数 */
  size_mismatch_items: number;
  /** 范围合计离线未验条数 */
  offline_unchecked_items: number;
  /** 范围合计离线未验字节数 */
  offline_unchecked_bytes: number;
  /** 批次累计归类移动条数 */
  moved_total_items: number;
  /** 批次累计归类移动字节数 */
  moved_total_bytes: number;
  /** 范围合计残留重复目录数 */
  residual_duplicate_items: number;
  /** 分盘核对汇总列表 */
  disks: DiskVerificationSummary[];
  /** 异常样本列表 */
  issues: VerifyIssueSample[];
  /** 是否有更多异常未展开 */
  has_more_issues: boolean;
}

/** 生成归类计划请求参数 */
export interface ConsolidatePlanRequest {
  /** 目标下载批次 ID */
  run_id: string;
  /** 额外加入承接归类数据的在线磁盘 UUID */
  extra_disk_uuids?: string[];
  /** 限定参与重算规划的任务组列表（空表示全部跨盘拆分组） */
  selected_groups?: string[];
  /** 不相交磁盘对并发链路数（1~2） */
  parallel_pairs?: number;
}

/** 归类源盘碎片统计 */
export interface ConsolidateGroupSourceSlice {
  /** 源盘 UUID */
  src_disk_uuid: string;
  /** 源盘备注名 */
  src_disk_label: string;
  /** 待移出条数 */
  item_count: number;
  /** 待移出总字节数 */
  total_bytes: number;
}

/** 单个任务组跨盘归类移动计划 */
export interface ConsolidateGroupPlan {
  /** 任务分组名 */
  task_group: string;
  /** 在线盘合计已完成条数 */
  total_items: number;
  /** 在线盘合计已完成字节数 */
  total_bytes: number;
  /** 归类前分布的在线盘数 */
  original_disks: number;
  /** 目标聚拢盘 UUID */
  target_disk_uuid: string;
  /** 目标聚拢盘备注名 */
  target_label: string;
  /** 需搬移条数 */
  move_items: number;
  /** 需搬移字节数 */
  move_bytes: number;
  /** 是否达成 100% 单盘聚拢 */
  fully_merged: boolean;
  /** 可随同改派至目标盘的同组未下载条数 */
  reassign_pending_items?: number;
  /** 可随同改派的未下载预估字节 */
  reassign_pending_bytes?: number;
  /** 各源盘待移出碎片列表 */
  sources: ConsolidateGroupSourceSlice[];
}

/** 归类计划单盘空间前后对比 */
export interface ConsolidateDiskPlanSummary {
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 磁盘备注名 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 数据根目录 */
  data_root: string;
  /** 介质类型 */
  media_type: string;
  /** 是否为额外接入的承接盘 */
  is_extra_disk: boolean;
  /** 当前剩余空间字节 */
  free_bytes: number;
  /** 安全预留字节 */
  reserve_bytes: number;
  /** 本批次该盘尚未下载的待处理预估字节 */
  pending_bytes?: number;
  /** 当前可用预算字节（已扣预留与本批次待下） */
  usable_bytes: number;
  /** 计划移入条数 */
  move_in_items: number;
  /** 计划移入字节数 */
  move_in_bytes: number;
  /** 计划移出条数 */
  move_out_items: number;
  /** 计划移出字节数 */
  move_out_bytes: number;
  /** 计划移出中因其他批次共享而不删除源目录的字节数 */
  shared_out_bytes?: number;
  /** 预计完成后剩余字节 */
  projected_free: number;
  /** 归类前任务组数 */
  groups_before: number;
  /** 归类后预计任务组数 */
  groups_after: number;
}

/** 盘间任务归类预演报告 */
export interface ConsolidatePlanPreview {
  /** 批次 ID */
  run_id: string;
  /** 批次名称 */
  run_name: string;
  /** 批次状态 */
  run_status: string;
  /** 不相交磁盘对并发链路数 */
  parallel_pairs: number;
  /** 内存缓冲预算字节 */
  mem_budget_bytes: number;
  /** 在线盘涉及任务组总数 */
  total_online_groups: number;
  /** 归类前跨盘拆分组数 */
  split_groups_before: number;
  /** 归类后预计跨盘拆分组数 */
  split_groups_after: number;
  /** 计划移动任务组数 */
  total_move_groups: number;
  /** 计划移动总条数 */
  total_move_items: number;
  /** 计划移动总字节数 */
  total_move_bytes: number;
  /** 归类前整组同盘率（0~1） */
  single_disk_rate_before: number;
  /** 归类后整组同盘率（0~1） */
  single_disk_rate_after: number;
  /** 已跳过的离线盘备注名列表 */
  offline_skipped_disks?: string[];
  /** 参与归类的各在线盘空间前后对比 */
  disks: ConsolidateDiskPlanSummary[];
  /** 待移动任务组计划（按搬移字节升序） */
  groups: ConsolidateGroupPlan[];
}

/** 启动归类移动作业请求参数 */
export interface StartConsolidateRequest {
  /** 目标下载批次 ID */
  run_id: string;
  /** 额外加入承接归类数据的在线磁盘 UUID */
  extra_disk_uuids?: string[];
  /** 指定执行的任务组（空则执行全部计划组） */
  selected_groups?: string[];
  /** 不相交磁盘对并发链路数（1~2） */
  parallel_pairs?: number;
}

/** 归类执行期间单盘实时可视化遥测 */
export interface ConsolidationDiskTelemetry {
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 磁盘备注名 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 介质类型 */
  media_type: string;
  /** 当前角色：IDLE / READING / WRITING */
  role: 'IDLE' | 'READING' | 'WRITING' | string;
  /** 当前处理的任务名 */
  current_task: string;
  /** 当前处理的相对路径 */
  current_rel_path: string;
  /** 当前处理的完整物理路径 */
  current_full_path: string;
  /** 对端协作盘备注名 */
  peer_disk_label: string;
  /** 实时速率（MB/s） */
  speed_mbps: number;
  /** 已移入条数 */
  moved_in_items: number;
  /** 已移入字节数 */
  moved_in_bytes: number;
  /** 已移出条数 */
  moved_out_items: number;
  /** 已移出字节数 */
  moved_out_bytes: number;
  /** 实时剩余空间字节 */
  free_bytes: number;
  /** 总容量字节 */
  total_bytes: number;
}

/** 归类执行期间单个任务组进度 */
export interface ConsolidationGroupProgress {
  /** 任务分组名 */
  task_group: string;
  /** 目标盘备注名 */
  target_label: string;
  /** 状态：PENDING / RUNNING / DONE / SKIPPED */
  state: string;
  /** 计划搬移条数 */
  total_items: number;
  /** 已完成条数 */
  done_items: number;
  /** 计划搬移字节数 */
  total_bytes: number;
  /** 已完成字节数 */
  done_bytes: number;
}

/** 盘间任务归类作业实时遥测快照 */
export interface ConsolidationJobTelemetry {
  /** 归类作业 UUID */
  job_id: string;
  /** 所属下载批次 ID */
  run_id: string;
  /** 所属批次名称 */
  run_name: string;
  /** 状态：RUNNING / PAUSED / COMPLETED / CANCELLED / FAILED */
  status: string;
  /** 计划总任务组数 */
  total_groups: number;
  /** 已完成任务组数 */
  done_groups: number;
  /** 计划移动总条数 */
  total_items: number;
  /** 已移动完成条数 */
  done_items: number;
  /** 计划移动总字节数 */
  total_bytes: number;
  /** 已移动完成字节数 */
  done_bytes: number;
  /** 当前归类内存缓冲占用字节 */
  mem_used_bytes: number;
  /** 归类内存缓冲预算上限 */
  mem_budget_bytes: number;
  /** 当前聚合吞吐速率（MB/s） */
  speed_mbps: number;
  /** 预计剩余秒数（-1 表示未知） */
  eta_seconds: number;
  /** 当前阶段摘要 */
  current_step: string;
  /** 最近错误 */
  last_error: string;
  /** 启动时间 */
  started_at: string;
  /** 结束时间 */
  finished_at: string;
  /** 归类完成后本批次数据已全部迁空的源盘备注名列表 */
  emptied_disk_labels?: string[];
  /** 各参与盘实时状态 */
  disks: ConsolidationDiskTelemetry[];
  /** 各任务组执行进度 */
  groups: ConsolidationGroupProgress[];
}
