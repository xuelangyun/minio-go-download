import React from 'react';
import {
  Button,
  Card,
  Checkbox,
  Form,
  Input,
  Modal,
  Segmented,
  Select,
  Skeleton,
  Space,
  message,
} from 'antd';
import {
  PlayCircleOutlined,
  SaveOutlined,
  SnippetsOutlined,
} from '@ant-design/icons';
import {
  commitManifest,
  deleteSqlTemplate,
  fetchPgTables,
  fetchSqlTemplates,
  previewSql,
  saveSqlTemplate,
} from '../../api/queryApi';
import type { PgTableMeta, QuotaOptions, SqlPreviewResult, SqlTemplate } from '../../types/query';
import { useAppStore } from '../../stores/appStore';
import { TemplateSidebar } from './TemplateSidebar';
import { QuotaFilterBar } from './QuotaFilterBar';
import { PreviewResultGrid } from './PreviewResultGrid';
import { SaveManifestModal } from './SaveManifestModal';

// 独立懒加载 CodeMirror 6 编辑器，避免进入工作台时阻塞模板侧栏与操作栏首帧渲染
const SqlEditorPanel = React.lazy(() =>
  import('./SqlEditorPanel').then((m) => ({ default: m.SqlEditorPanel })),
);

// 会话级缓存 PG 表结构元数据，避免每次切回工作台重复查询 PostgreSQL
let cachedPgTables: PgTableMeta[] | null = null;

interface QuickFilterState {
  dataset: 'galbot_v22' | 'kupasi_v21' | 'scene_task' | 'xindongli';
  taskKeyword: string;
  startDate: string;
  endDate: string;
  onlyNormal: boolean;
}

interface TemplateFormValues {
  name: string;
  dataset_type: string;
  description: string;
}

/** 按快捷筛选条件生成标准输出列契约的只读 SQL */
function buildQuickFilterSQL(f: QuickFilterState): string {
  const esc = (s: string) => s.replace(/'/g, "''").trim();
  const kw = esc(f.taskKeyword);
  const start = esc(f.startDate);
  const end = esc(f.endDate);

  if (f.dataset === 'galbot_v22') {
    const conds = ['j.del_flag = 0'];
    if (f.onlyNormal) conds.push("c.check_status = 'normal'");
    if (kw) conds.push(`j.task_name ILIKE '%${kw}%'`);
    if (start) conds.push(`j.create_time >= '${start}'`);
    if (end) conds.push(`j.create_time <= '${end}'`);
    return `SELECT
  j.episode_id::text AS episode_id,
  'rocp-data' AS bucket,
  j.parent_key AS minio_prefix,
  COALESCE(NULLIF(j.task_name, ''), j.job_id::text, 'galbot_v22') AS task_group,
  COALESCE(
    NULLIF(concat_ws('/', NULLIF(btrim(COALESCE(j.task_name, '')), ''), NULLIF(j.job_id::text, '')), ''),
    'galbot_v22'
  ) AS parent_dir,
  COALESCE(
    NULLIF(regexp_replace(trim(both '/' from btrim(COALESCE(j.parent_key, ''))), '^.*/', ''), ''),
    j.episode_id::text
  ) AS folder_name,
  COALESCE(c.total_size, 0) AS expected_size,
  COALESCE(c.video_duration, j.content_time, 0) AS duration,
  'galbot_v22' AS dataset_type,
  j.sn_code,
  c.mcap_count,
  c.video_count,
  c.check_status,
  j.create_time
FROM public.minio_galbot_scene_task_jobs j
${f.onlyNormal ? 'JOIN' : 'LEFT JOIN'} public.minio_galbot_scene_task_jobs_check c
  ON c.episode_id = j.episode_id
WHERE ${conds.join('\n  AND ')}
ORDER BY j.create_time DESC;`;
  }

  if (f.dataset === 'kupasi_v21') {
    const conds = ['t.del_flag = 0'];
    if (f.onlyNormal) conds.push("c.check_status = 'normal'");
    if (kw) conds.push(`(t.task_name ILIKE '%${kw}%' OR t.english_task_name ILIKE '%${kw}%')`);
    if (start) conds.push(`t.create_time >= '${start}'`);
    if (end) conds.push(`t.create_time <= '${end}'`);
    return `SELECT
  t.episode_id AS episode_id,
  CASE
    WHEN rtrim(t.parent_key, '/') LIKE '%/' || t.episode_id
      THEN rtrim(t.parent_key, '/')
    ELSE rtrim(t.parent_key, '/') || '/' || t.episode_id
  END AS minio_path,
  COALESCE(NULLIF(t.task_name, ''), NULLIF(t.english_task_name, ''), 'kupasi_v21') AS task_group,
  concat_ws('/',
    COALESCE(NULLIF(t.task_name, ''), NULLIF(t.english_task_name, ''), 'kupasi_v21'),
    NULLIF(btrim(COALESCE(t.sub_scene_name, '')), '')
  ) AS parent_dir,
  t.episode_id AS folder_name,
  COALESCE(c.total_size, t.file_size, 0) AS expected_size,
  COALESCE(c.video_duration, 0) AS duration,
  'kupasi_v21' AS dataset_type,
  t.scene_name,
  t.sn_code,
  c.check_status,
  t.create_time
FROM public.minio_kupasi_scene_task t
${f.onlyNormal ? 'JOIN' : 'LEFT JOIN'} public.minio_kupasi_scene_task_check c
  ON c.episode_id = t.episode_id
WHERE ${conds.join('\n  AND ')}
ORDER BY t.create_time DESC;`;
  }

  if (f.dataset === 'scene_task') {
    const conds = ['s.del_flag = 0'];
    if (kw) conds.push(`s.task_name ILIKE '%${kw}%'`);
    if (start) conds.push(`s.create_time >= '${start}'`);
    if (end) conds.push(`s.create_time <= '${end}'`);
    return `SELECT
  s.episode_id AS episode_id,
  s.parent_key AS minio_path,
  COALESCE(NULLIF(s.task_name, ''), s.data_source, 'scene_task') AS task_group,
  concat_ws('/',
    COALESCE(NULLIF(s.task_name, ''), s.data_source, 'scene_task'),
    NULLIF(btrim(COALESCE(s.sub_scene_name, '')), '')
  ) AS parent_dir,
  s.episode_id AS folder_name,
  COALESCE(s.file_size, 0) AS expected_size,
  COALESCE(s.video_duration, 0) AS duration,
  COALESCE(s.data_source, 'scene_task') AS dataset_type,
  s.scene_name,
  s.sn_code,
  s.create_time
FROM public.minio_scene_task s
WHERE ${conds.join('\n  AND ')}
ORDER BY s.create_time DESC;`;
  }

  const conds = ['x.del_flag = 0'];
  if (kw) conds.push(`x.task_name ILIKE '%${kw}%'`);
  if (start) conds.push(`x.create_time >= '${start}'`);
  if (end) conds.push(`x.create_time <= '${end}'`);
  return `SELECT
  x.episode_id AS episode_id,
  x.parent_key AS minio_path,
  COALESCE(NULLIF(x.task_name, ''), 'xindongli') AS task_group,
  concat_ws('/',
    COALESCE(NULLIF(x.task_name, ''), 'xindongli'),
    NULLIF(btrim(COALESCE(x.sub_scene_name, '')), '')
  ) AS parent_dir,
  x.episode_id AS folder_name,
  COALESCE(x.file_size, 0) AS expected_size,
  COALESCE(x.duration, 0) AS duration,
  'xindongli' AS dataset_type,
  x.sn_code,
  x.create_time
FROM public.minio_xindongli_scene_task x
WHERE ${conds.join('\n  AND ')}
ORDER BY x.create_time DESC;`;
}

/** 页面 1：SQL 查询与模板工作台 */
export const QueryWorkbenchPage: React.FC = () => {
  const setActivePage = useAppStore((s) => s.setActivePage);

  const [templates, setTemplates] = React.useState<SqlTemplate[]>([]);
  const [selectedTplId, setSelectedTplId] = React.useState('');
  const [selectedDatasetType, setSelectedDatasetType] = React.useState('galbot_v22');
  const [tables, setTables] = React.useState<PgTableMeta[]>([]);
  const [loadingTables, setLoadingTables] = React.useState(false);

  const [mode, setMode] = React.useState<'free' | 'quick'>('free');
  const [quickFilter, setQuickFilter] = React.useState<QuickFilterState>({
    dataset: 'galbot_v22',
    taskKeyword: '',
    startDate: '',
    endDate: '',
    onlyNormal: true,
  });

  const [sqlText, setSqlText] = React.useState('');
  const [quota, setQuota] = React.useState<QuotaOptions>({
    max_total_bytes: 0,
    max_total_duration_sec: 0,
    max_row_count: 0,
    skip_empty_path: true,
  });

  const [previewing, setPreviewing] = React.useState(false);
  const [previewResult, setPreviewResult] = React.useState<SqlPreviewResult | null>(null);
  const [page, setPage] = React.useState(1);
  const [pageSize, setPageSize] = React.useState(50);

  const [saveManifestOpen, setSaveManifestOpen] = React.useState(false);
  const [committing, setCommitting] = React.useState(false);

  const [saveTplOpen, setSaveTplOpen] = React.useState(false);
  const [savingTpl, setSavingTpl] = React.useState(false);
  const [tplForm] = Form.useForm<TemplateFormValues>();
  const initializedSqlRef = React.useRef(false);

  const loadTemplates = React.useCallback(async () => {
    try {
      const list = await fetchSqlTemplates();
      setTemplates(list);
      if (list.length > 0 && !initializedSqlRef.current) {
        initializedSqlRef.current = true;
        setSelectedTplId(list[0].template_id);
        setSelectedDatasetType(list[0].dataset_type);
        setSqlText(list[0].sql_text);
      }
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载 SQL 模板失败');
    }
  }, []);

  const loadTables = React.useCallback(async (forceRefresh = false) => {
    if (!forceRefresh && cachedPgTables !== null) {
      setTables(cachedPgTables);
      return;
    }
    setLoadingTables(true);
    try {
      const list = await fetchPgTables();
      cachedPgTables = list;
      setTables(list);
    } catch {
      // PG 未配置或暂时不可达时不阻断页面展示
    } finally {
      setLoadingTables(false);
    }
  }, []);

  React.useEffect(() => {
    void loadTemplates();
    void loadTables(false);
  }, [loadTemplates, loadTables]);

  const executePreview = React.useCallback(
    async (targetSql: string, targetPage: number, targetSize: number) => {
      if (!targetSql.trim()) {
        message.warning('请输入只读 SQL 查询语句');
        return;
      }
      setPreviewing(true);
      try {
        const res = await previewSql({
          sql_text: targetSql,
          page: targetPage,
          page_size: targetSize,
          with_stats: true,
          quota,
        });
        setPreviewResult(res);
        setPage(targetPage);
        setPageSize(targetSize);
      } catch (err) {
        message.error(err instanceof Error ? err.message : '执行 SQL 预览失败');
      } finally {
        setPreviewing(false);
      }
    },
    [quota],
  );

  const handleApplyQuickFilter = (next: QuickFilterState) => {
    setQuickFilter(next);
    setSelectedDatasetType(next.dataset);
    setSqlText(buildQuickFilterSQL(next));
  };

  const handleCommitManifest = async (name: string, description: string) => {
    setCommitting(true);
    try {
      const summary = await commitManifest({
        name,
        description,
        sql_text: sqlText,
        dataset_type: selectedDatasetType,
        quota,
      });
      setSaveManifestOpen(false);
      message.success(
        `清单「${summary.name}」固化成功：${summary.total_items} 条` +
          (summary.duplicate_skipped > 0 ? `（去重跳过 ${summary.duplicate_skipped} 条）` : ''),
      );
      setActivePage('manifests');
    } catch (err) {
      message.error(err instanceof Error ? err.message : '固化清单失败');
    } finally {
      setCommitting(false);
    }
  };

  const handleSaveTemplate = async () => {
    const vals = await tplForm.validateFields();
    setSavingTpl(true);
    try {
      await saveSqlTemplate({
        template_id: '',
        name: vals.name.trim(),
        dataset_type: (vals.dataset_type ?? '').trim(),
        sql_text: sqlText,
        description: (vals.description ?? '').trim(),
      });
      setSaveTplOpen(false);
      message.success('自定义 SQL 模板已保存');
      await loadTemplates();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '保存模板失败');
    } finally {
      setSavingTpl(false);
    }
  };

  const handleDeleteTemplate = async (id: string) => {
    try {
      await deleteSqlTemplate(id);
      message.success('已删除自定义模板');
      await loadTemplates();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '删除模板失败');
    }
  };

  const defaultManifestName = `${selectedDatasetType || 'dataset'}_${new Date().toISOString().slice(0, 10)}`;

  return (
    <div style={{ display: 'flex', gap: 12, height: '100%', minHeight: 680 }}>
      <div style={{ width: 265, flexShrink: 0 }}>
        <TemplateSidebar
          templates={templates}
          selectedTemplateId={selectedTplId}
          tables={tables}
          loadingTables={loadingTables}
          onSelectTemplate={(tpl) => {
            setSelectedTplId(tpl.template_id);
            setSelectedDatasetType(tpl.dataset_type);
            setSqlText(tpl.sql_text);
            setMode('free');
          }}
          onDeleteTemplate={(id) => void handleDeleteTemplate(id)}
          onInsertToken={(token) => setSqlText((prev) => `${prev}${prev.endsWith(' ') || prev === '' ? '' : ' '}${token}`)}
          onRefreshTables={() => void loadTables(true)}
        />
      </div>

      <div style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: 12 }}>
        <Card
          size="small"
          title={
            <Space size={12}>
              <span>PG 只读查询工作台</span>
              <Segmented
                size="small"
                value={mode}
                options={[
                  { label: '自由 SQL 模式', value: 'free' },
                  { label: '快捷筛选模式', value: 'quick' },
                ]}
                onChange={(v) => {
                  const nextMode = v as 'free' | 'quick';
                  setMode(nextMode);
                  if (nextMode === 'quick') {
                    setSqlText(buildQuickFilterSQL(quickFilter));
                  }
                }}
              />
            </Space>
          }
          extra={
            <Space>
              <Button
                icon={<SnippetsOutlined />}
                onClick={() => {
                  tplForm.setFieldsValue({
                    name: '',
                    dataset_type: selectedDatasetType,
                    description: '',
                  });
                  setSaveTplOpen(true);
                }}
              >
                另存为模板
              </Button>
              <Button
                type="primary"
                icon={<PlayCircleOutlined />}
                loading={previewing}
                onClick={() => void executePreview(sqlText, 1, pageSize)}
              >
                执行预览
              </Button>
              <Button
                type="primary"
                style={{ background: '#16a34a' }}
                icon={<SaveOutlined />}
                disabled={!previewResult || !previewResult.contract_valid}
                onClick={() => setSaveManifestOpen(true)}
              >
                保存为 SQLite 清单
              </Button>
            </Space>
          }
        >
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            {mode === 'quick' ? (
              <Space wrap size={10} style={{ background: '#f0f7ff', padding: '8px 12px', borderRadius: 6 }}>
                <Select
                  size="small"
                  style={{ width: 155 }}
                  value={quickFilter.dataset}
                  options={[
                    { label: '银河2.2 (galbot_v22)', value: 'galbot_v22' },
                    { label: '银河2.1 (kupasi_v21)', value: 'kupasi_v21' },
                    { label: '综合表 (scene_task)', value: 'scene_task' },
                    { label: '新动力 (xindongli)', value: 'xindongli' },
                  ]}
                  onChange={(dataset) => handleApplyQuickFilter({ ...quickFilter, dataset })}
                />
                <Input
                  size="small"
                  style={{ width: 170 }}
                  placeholder="任务名关键字（ILIKE）"
                  value={quickFilter.taskKeyword}
                  onChange={(e) => handleApplyQuickFilter({ ...quickFilter, taskKeyword: e.target.value })}
                />
                <Input
                  size="small"
                  style={{ width: 145 }}
                  placeholder="起始日期 YYYY-MM-DD"
                  value={quickFilter.startDate}
                  onChange={(e) => handleApplyQuickFilter({ ...quickFilter, startDate: e.target.value })}
                />
                <Input
                  size="small"
                  style={{ width: 145 }}
                  placeholder="截止日期 YYYY-MM-DD"
                  value={quickFilter.endDate}
                  onChange={(e) => handleApplyQuickFilter({ ...quickFilter, endDate: e.target.value })}
                />
                {quickFilter.dataset === 'galbot_v22' || quickFilter.dataset === 'kupasi_v21' ? (
                  <Checkbox
                    checked={quickFilter.onlyNormal}
                    onChange={(e) =>
                      handleApplyQuickFilter({ ...quickFilter, onlyNormal: e.target.checked })
                    }
                  >
                    仅 normal 核查记录
                  </Checkbox>
                ) : null}
              </Space>
            ) : null}

            <React.Suspense
              fallback={
                <div
                  style={{
                    height: 210,
                    padding: 16,
                    border: '1px solid var(--border-strong)',
                    borderRadius: 6,
                  }}
                >
                  <Skeleton active paragraph={{ rows: 5 }} title={false} />
                </div>
              }
            >
              <SqlEditorPanel value={sqlText} tables={tables} onChange={setSqlText} />
            </React.Suspense>
            <QuotaFilterBar quota={quota} onChange={setQuota} />
          </div>
        </Card>

        <PreviewResultGrid
          result={previewResult}
          page={page}
          pageSize={pageSize}
          onPageChange={(nextP, nextS) => void executePreview(sqlText, nextP, nextS)}
        />
      </div>

      <SaveManifestModal
        open={saveManifestOpen}
        submitting={committing}
        defaultName={defaultManifestName}
        datasetType={selectedDatasetType}
        quota={quota}
        estimatedRows={previewResult?.estimated_total_rows ?? 0}
        estimatedBytes={previewResult?.estimated_total_bytes ?? 0}
        estimatedDuration={previewResult?.estimated_duration ?? 0}
        onCancel={() => setSaveManifestOpen(false)}
        onConfirm={(n, d) => void handleCommitManifest(n, d)}
      />

      <Modal
        title="另存为自定义 SQL 模板"
        open={saveTplOpen}
        confirmLoading={savingTpl}
        onCancel={() => setSaveTplOpen(false)}
        onOk={() => void handleSaveTemplate()}
      >
        <Form form={tplForm} layout="vertical">
          <Form.Item label="模板名称" name="name" rules={[{ required: true, message: '请输入模板名称' }]}>
            <Input placeholder="例如：银河2.2 近期正常高频任务" />
          </Form.Item>
          <Form.Item label="关联数据集类型" name="dataset_type">
            <Input placeholder="galbot_v22 / kupasi_v21 / scene_task" />
          </Form.Item>
          <Form.Item label="说明" name="description">
            <Input.TextArea rows={2} placeholder="简要说明筛选条件" />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
};
