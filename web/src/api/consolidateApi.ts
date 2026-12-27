import { requestJson } from './http';
import type { EmptyResult } from '../types/common';
import type {
  ConsolidatePlanPreview,
  ConsolidatePlanRequest,
  ConsolidationJobTelemetry,
  StartConsolidateRequest,
} from '../types/consolidate';

/** 生成按最小搬移数据量优先的跨盘任务归类移动计划 */
export function planConsolidation(req: ConsolidatePlanRequest): Promise<ConsolidatePlanPreview> {
  return requestJson<ConsolidatePlanPreview, ConsolidatePlanRequest>('/consolidate/plan', 'POST', req, 120000);
}

/** 确认并启动内存缓冲跨盘归类移动作业 */
export function startConsolidationJob(req: StartConsolidateRequest): Promise<ConsolidationJobTelemetry> {
  return requestJson<ConsolidationJobTelemetry, StartConsolidateRequest>('/consolidate/jobs', 'POST', req, 120000);
}

/** 查询当前活跃/暂停或最近一次归类作业快照 */
export function fetchCurrentConsolidationJob(): Promise<ConsolidationJobTelemetry | null> {
  return requestJson<ConsolidationJobTelemetry | null>('/consolidate/jobs/current', 'GET');
}

/** 暂停运行中的跨盘归类作业 */
export function pauseConsolidationJob(jobId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/consolidate/jobs/${encodeURIComponent(jobId)}/pause`, 'POST', undefined, 120000);
}

/** 继续执行已暂停的跨盘归类作业 */
export function resumeConsolidationJob(jobId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/consolidate/jobs/${encodeURIComponent(jobId)}/resume`, 'POST');
}

/** 取消归类作业（已成功移动项保留在目标盘，未完成项保留在源盘） */
export function cancelConsolidationJob(jobId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/consolidate/jobs/${encodeURIComponent(jobId)}/cancel`, 'POST', undefined, 120000);
}
