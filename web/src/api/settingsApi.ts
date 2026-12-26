import { requestJson } from './http';
import type { SystemShutdownRequest, SystemShutdownResult } from '../types/common';
import type {
  ConnectionTestResult,
  DownloadTuningConfig,
  MinioConnectionConfig,
  MinioTestResult,
  PgConnectionConfig,
  RuntimeSettingsView,
  UpdateSettingsRequest,
} from '../types/settings';

/** 获取当前脱敏运行时设置 */
export function fetchSettings(): Promise<RuntimeSettingsView> {
  return requestJson<RuntimeSettingsView>('/settings', 'GET');
}

/** 保存并热更新系统设置 */
export function updateSettings(req: UpdateSettingsRequest): Promise<RuntimeSettingsView> {
  return requestJson<RuntimeSettingsView, UpdateSettingsRequest>('/settings', 'PUT', req);
}

/** 仅热更新下载调优参数并实时作用于运行中的下载批次（不重建 PG/MinIO 连接池） */
export function updateDownloadTuning(req: DownloadTuningConfig): Promise<DownloadTuningConfig> {
  return requestJson<DownloadTuningConfig, DownloadTuningConfig>('/settings/download-tuning', 'PATCH', req);
}

/** 测试 PG 连接与只读权限 */
export function testPgConnection(cfg: PgConnectionConfig): Promise<ConnectionTestResult> {
  return requestJson<ConnectionTestResult, PgConnectionConfig>('/settings/test-pg', 'POST', cfg, 15000);
}

/** 测试 MinIO 连接并获取桶列表 */
export function testMinioConnection(cfg: MinioConnectionConfig): Promise<MinioTestResult> {
  return requestJson<MinioTestResult, MinioConnectionConfig>('/settings/test-minio', 'POST', cfg, 15000);
}

/** 触发服务端安全退出（默认等待在途 Episode 落盘后再退出；收尾中可传 force_abort_now: true 立即中止） */
export function requestSafeShutdown(req?: SystemShutdownRequest): Promise<SystemShutdownResult> {
  return requestJson<SystemShutdownResult, SystemShutdownRequest | undefined>('/system/shutdown', 'POST', req, 15000);
}
