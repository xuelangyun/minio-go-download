import { requestJson } from './http';
import type { EmptyResult, PageResult } from '../types/common';
import type {
  ManifestDetail,
  ManifestItem,
  ManifestSummary,
  UpdateManifestRequest,
} from '../types/manifest';

/** 分页查询 SQLite 数据集清单快照 */
export function fetchManifests(page: number, pageSize: number, keyword = ''): Promise<PageResult<ManifestSummary>> {
  const qs = new URLSearchParams({
    page: String(page),
    page_size: String(pageSize),
    keyword,
  });
  return requestJson<PageResult<ManifestSummary>>(`/manifests?${qs.toString()}`, 'GET');
}

/** 获取清单详情及 task_group 分布 */
export function fetchManifestDetail(manifestId: string): Promise<ManifestDetail> {
  return requestJson<ManifestDetail>(`/manifests/${encodeURIComponent(manifestId)}`, 'GET');
}

/** 分页查询清单内明细 */
export function fetchManifestItems(
  manifestId: string,
  page: number,
  pageSize: number,
  taskGroup = '',
  keyword = '',
): Promise<PageResult<ManifestItem>> {
  const qs = new URLSearchParams({
    page: String(page),
    page_size: String(pageSize),
    task_group: taskGroup,
    keyword,
  });
  return requestJson<PageResult<ManifestItem>>(`/manifests/${encodeURIComponent(manifestId)}/items?${qs.toString()}`, 'GET');
}

/** 修改清单名称与描述 */
export function updateManifest(manifestId: string, req: UpdateManifestRequest): Promise<ManifestSummary> {
  return requestJson<ManifestSummary, UpdateManifestRequest>(`/manifests/${encodeURIComponent(manifestId)}`, 'PATCH', req);
}

/** 删除指定清单 */
export function deleteManifest(manifestId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/manifests/${encodeURIComponent(manifestId)}`, 'DELETE');
}
