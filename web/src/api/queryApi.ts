import { requestJson } from './http';
import type { EmptyResult } from '../types/common';
import type { ManifestSummary } from '../types/manifest';
import type {
  CommitManifestRequest,
  PgTableMeta,
  SaveSqlTemplateRequest,
  SqlPreviewRequest,
  SqlPreviewResult,
  SqlTemplate,
} from '../types/query';

/** 获取 PG public schema 全部表与列元数据 */
export function fetchPgTables(): Promise<PgTableMeta[]> {
  return requestJson<PgTableMeta[]>('/pg/tables', 'GET');
}

/** 列出所有 SQL 查询模板 */
export function fetchSqlTemplates(): Promise<SqlTemplate[]> {
  return requestJson<SqlTemplate[]>('/templates', 'GET');
}

/** 保存自定义 SQL 模板 */
export function saveSqlTemplate(req: SaveSqlTemplateRequest): Promise<SqlTemplate> {
  return requestJson<SqlTemplate, SaveSqlTemplateRequest>('/templates', 'POST', req);
}

/** 删除自定义 SQL 模板 */
export function deleteSqlTemplate(templateId: string): Promise<EmptyResult> {
  return requestJson<EmptyResult>(`/templates/${encodeURIComponent(templateId)}`, 'DELETE');
}

/** 执行只读 SQL 预览 */
export function previewSql(req: SqlPreviewRequest): Promise<SqlPreviewResult> {
  return requestJson<SqlPreviewResult, SqlPreviewRequest>('/query/preview', 'POST', req, 60000);
}

/** 流式固化 SQL 结果为 SQLite 清单快照 */
export function commitManifest(req: CommitManifestRequest): Promise<ManifestSummary> {
  return requestJson<ManifestSummary, CommitManifestRequest>('/query/commit-manifest', 'POST', req, 180000);
}
