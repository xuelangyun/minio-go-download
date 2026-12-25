import { requestJson } from './http';
import type { EmptyResult, PageResult } from '../types/common';
import type { DownloadPlanPreview, PlanDownloadRequest } from '../types/disk';
import type {
  CreateDownloadRunRequest,
  DownloadRunDetail,
  DownloadRunItemView,
  DownloadRunSummary,
  ReassignResult,
  RemoveDiskPreview,
  RemoveDiskRequest,
  ResumeRunRequest,
  RetryFailedResult,
} from '../types/download';

/** 执行二级亲和分盘 Dry-Run 预演 */
export function planDownload(req: PlanDownloadRequest): Promise<DownloadPlanPreview> {
  return requestJson<DownloadPlanPreview, PlanDownloadRequest>('/downloads/plan', 'POST', req);
}

/** 创建并启动新的独立下载执行批次 */
export function createDownloadRun(req: CreateDownloadRunRequest): Promise<DownloadRunSummary> {
  return requestJson<DownloadRunSummary, CreateDownloadRunRequest>('/downloads/runs', 'POST', req);
}

/** 分页查询下载批次列表（支持过滤已取消批次防干扰） */
export function fetchDownloadRuns(
  page: number,
  pageSize: number,
  options?: { hideCancelled?: boolean },
): Promise<PageResult<DownloadRunSummary>> {
  const qs = new URLSearchParams({ page: String(page), page_size: String(pageSize) });
  if (options?.hideCancelled) {
    qs.set('hide_cancelled', 'true');
  }
  return requestJson<PageResult<DownloadRunSummary>>(`/downloads/runs?${qs.toString()}`, 'GET');
}

/** 获取单批次详情与各绑定盘状态 */
export function fetchDownloadRunDetail(runId: string): Promise<DownloadRunDetail> {
  return requestJson<DownloadRunDetail>(`/downloads/runs/${encodeURIComponent(runId)}`, 'GET');
}

/** 分页筛选查询批次 episode 明细 */
export function fetchDownloadRunItems(
  runId: string,
  params: {
    page: number;
    page_size: number;
    status?: string;
    disk_uuid?: string;
    task_group?: string;
    keyword?: string;
  },
): Promise<PageResult<DownloadRunItemView>> {
  const qs = new URLSearchParams({
    page: String(params.page),
    page_size: String(params.page_size),
  });
  if (params.status) qs.set('status', params.status);
  if (params.disk_uuid) qs.set('disk_uuid', params.disk_uuid);
  if (params.task_group) qs.set('task_group', params.task_group);
  if (params.keyword) qs.set('keyword', params.keyword);
  return requestJson<PageResult<DownloadRunItemView>>(
    `/downloads/runs/${encodeURIComponent(runId)}/items?${qs.toString()}`,
    'GET',
  );
}

/** 暂停下载批次 */
export function pauseDownloadRun(runId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/downloads/runs/${encodeURIComponent(runId)}/pause`, 'POST');
}

/** 恢复下载批次（支持可选指定 disk_uuids 精准追加目标盘并重分配） */
export function resumeDownloadRun(runId: string, req?: ResumeRunRequest): Promise<EmptyResult> {
  return requestJson<EmptyResult, ResumeRunRequest>(
    `/downloads/runs/${encodeURIComponent(runId)}/resume`,
    'POST',
    req,
  );
}

/** 取消下载批次 */
export function cancelDownloadRun(runId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/downloads/runs/${encodeURIComponent(runId)}/cancel`, 'POST');
}

/** 删除已终结（已取消/已完成/部分失败）的下载批次记录，不触碰磁盘文件 */
export function deleteDownloadRun(runId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/downloads/runs/${encodeURIComponent(runId)}`, 'DELETE');
}

/** 人工立即将掉线盘未完成项切盘改派 */
export function forceFailoverDisk(runId: string, diskUuid: string): Promise<ReassignResult> {
  return requestJson<ReassignResult>(
    `/downloads/runs/${encodeURIComponent(runId)}/disks/${encodeURIComponent(diskUuid)}/force-failover`,
    'POST',
  );
}

/** 人工重插盘后触发立即探测上线 */
export function retryOnlineDisk(runId: string, diskUuid: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(
    `/downloads/runs/${encodeURIComponent(runId)}/disks/${encodeURIComponent(diskUuid)}/retry-online`,
    'POST',
  );
}

/** 手动暂停运行中批次的指定磁盘（保留其队列，不影响其他盘继续下载） */
export function pauseRunDisk(runId: string, diskUuid: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(
    `/downloads/runs/${encodeURIComponent(runId)}/disks/${encodeURIComponent(diskUuid)}/pause`,
    'POST',
  );
}

/** 恢复运行中批次里已手动暂停的指定磁盘继续下载 */
export function resumeRunDisk(runId: string, diskUuid: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(
    `/downloads/runs/${encodeURIComponent(runId)}/disks/${encodeURIComponent(diskUuid)}/resume`,
    'POST',
  );
}

/** 预检移出指定磁盘时将影响的未完成项与已完成目录核对清单 */
export function previewRemoveRunDisk(runId: string, diskUuid: string): Promise<RemoveDiskPreview> {
  return requestJson<RemoveDiskPreview>(
    `/downloads/runs/${encodeURIComponent(runId)}/disks/${encodeURIComponent(diskUuid)}/remove-preview`,
    'GET',
  );
}

/** 无需整批暂停，将指定磁盘移出当前批次并改派其未完成项（可选物理删除本批次已完成数据并重新改派） */
export function removeRunDisk(
  runId: string,
  diskUuid: string,
  req?: RemoveDiskRequest,
): Promise<ReassignResult> {
  return requestJson<ReassignResult, RemoveDiskRequest>(
    `/downloads/runs/${encodeURIComponent(runId)}/disks/${encodeURIComponent(diskUuid)}/remove`,
    'POST',
    req,
  );
}

/** 重试本批次全部 FAILED 项 */
export function retryFailedRunItems(runId: string): Promise<RetryFailedResult> {
  return requestJson<RetryFailedResult>(`/downloads/runs/${encodeURIComponent(runId)}/retry-failed`, 'POST');
}
