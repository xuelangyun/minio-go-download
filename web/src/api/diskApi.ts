import { requestJson } from './http';
import type { EmptyResult } from '../types/common';
import type {
  DetectedVolume,
  DiskBatchBenchmarkRequest,
  DiskBatchBenchmarkResult,
  DiskBenchmarkRequest,
  DiskBenchmarkResult,
  RegisterDiskRequest,
  RegisteredDiskView,
  UpdateDiskRequest,
} from '../types/disk';

/** 实时扫描 OS 挂载卷并自动重绑漂移盘符 */
export function scanVolumes(): Promise<DetectedVolume[]> {
  return requestJson<DetectedVolume[]>('/disks/scan', 'GET');
}

/** 获取已注册 SSD 台账及实时在线状态 */
export function fetchDisks(): Promise<RegisteredDiskView[]> {
  return requestJson<RegisteredDiskView[]>('/disks', 'GET');
}

/** 注册挂载盘或手动目录 */
export function registerDisk(req: RegisterDiskRequest): Promise<RegisteredDiskView> {
  return requestJson<RegisteredDiskView, RegisterDiskRequest>('/disks/register', 'POST', req);
}

/** 更新磁盘配置参数 */
export function updateDisk(diskUuid: string, req: UpdateDiskRequest): Promise<RegisteredDiskView> {
  return requestJson<RegisteredDiskView, UpdateDiskRequest>(`/disks/${encodeURIComponent(diskUuid)}`, 'PATCH', req);
}

/** 从台账移除磁盘 */
export function deleteDisk(diskUuid: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/disks/${encodeURIComponent(diskUuid)}`, 'DELETE');
}

/** 对指定磁盘执行高精度顺序写测速 */
export function benchmarkDisk(diskUuid: string, req: DiskBenchmarkRequest): Promise<DiskBenchmarkResult> {
  return requestJson<DiskBenchmarkResult, DiskBenchmarkRequest>(
    `/disks/${encodeURIComponent(diskUuid)}/benchmark`,
    'POST',
    req,
    300000,
  );
}

/** 对多块磁盘同步起跑并发测速，验证聚合带宽与硬盘盒/总线瓶颈 */
export function benchmarkDisksBatch(req: DiskBatchBenchmarkRequest): Promise<DiskBatchBenchmarkResult> {
  return requestJson<DiskBatchBenchmarkResult, DiskBatchBenchmarkRequest>(
    '/disks/benchmark/batch',
    'POST',
    req,
    360000,
  );
}
