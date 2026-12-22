import { requestJson } from './http';
import type { EmptyResult, PageResult } from '../types/common';
import type { CheckerTableStats, CheckJobSummary, StartCheckJobRequest } from '../types/checker';

/** 获取银河2.2 与 银河2.1 两张 PG 核查表当前各状态统计 */
export function fetchCheckerStats(): Promise<CheckerTableStats[]> {
  return requestJson<CheckerTableStats[]>('/checker/stats', 'GET');
}

/** 分页查询本地核查任务历史 */
export function fetchCheckJobs(page: number, pageSize: number): Promise<PageResult<CheckJobSummary>> {
  const qs = new URLSearchParams({ page: String(page), page_size: String(pageSize) });
  return requestJson<PageResult<CheckJobSummary>>(`/checker/jobs?${qs.toString()}`, 'GET');
}

/** 启动银河2.1 或 银河2.2 核查任务 */
export function startCheckJob(req: StartCheckJobRequest): Promise<CheckJobSummary> {
  return requestJson<CheckJobSummary, StartCheckJobRequest>('/checker/jobs', 'POST', req);
}

/** 优雅停止正在运行的核查任务 */
export function stopCheckJob(jobId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/checker/jobs/${encodeURIComponent(jobId)}/stop`, 'POST');
}
