import React from 'react';
import {
  Alert,
  Button,
  Card,
  Col,
  Empty,
  Popconfirm,
  Progress,
  Row,
  Select,
  Space,
  Statistic,
  Table,
  Tag,
  Tooltip,
  message,
} from 'antd';
import {
  ExperimentOutlined,
  FileExcelOutlined,
  PauseCircleOutlined,
  PlayCircleOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  StopOutlined,
  SwapOutlined,
} from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { fetchDisks } from '../../api/diskApi';
import {
  downloadRunExcelReport,
  fetchDownloadRunDetail,
  fetchDownloadRuns,
} from '../../api/downloadApi';
import {
  cancelConsolidationJob,
  fetchCurrentConsolidationJob,
  pauseConsolidationJob,
  planConsolidation,
  resumeConsolidationJob,
  startConsolidationJob,
} from '../../api/consolidateApi';
import { useAppStore } from '../../stores/appStore';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type {
  ConsolidateDiskPlanSummary,
  ConsolidateGroupPlan,
  ConsolidatePlanPreview,
  ConsolidationDiskTelemetry,
  ConsolidationGroupProgress,
  ConsolidationJobTelemetry,
} from '../../types/consolidate';
import type { RegisteredDiskView } from '../../types/disk';
import type { DownloadRunDetail, DownloadRunSummary } from '../../types/download';
import { BytesText, formatBytes } from '../../components/BytesText';
import { DurationText } from '../../components/DurationText';
import { StatusTag, getStatusLabel } from '../../components/StatusTag';
import { VerifyRunModal } from '../downloads/VerifyRunModal';

const ROLE_META: Readonly<Record<string, { label: string; color: string }>> = {
  IDLE: { label: '空闲待命', color: 'default' },
  READING: { label: '读入内存', color: 'processing' },
  WRITING: { label: '顺序落盘', color: 'purple' },
};

const GROUP_STATE_META: Readonly<Record<string, { label: string; color: string }>> = {
  PENDING: { label: '排队中', color: 'default' },
  RUNNING: { label: '搬移中', color: 'processing' },
  DONE: { label: '已完成', color: 'success' },
  SKIPPED: { label: '已跳过', color: 'warning' },
};

/** 独立功能页：已完成盘任务跨盘聚拢归类（内存缓冲流水线 + 单条原子提交 + 可视化路径/进度 + 可暂停/取消） */
export const ConsolidatePage: React.FC = () => {
  const consolidateRunId = useAppStore((s) => s.consolidateRunId);
  const setConsolidateRunId = useAppStore((s) => s.setConsolidateRunId);
  const liveJob = useTelemetryStore((s) => s.activeConsolidation);

  const [runs, setRuns] = React.useState<DownloadRunSummary[]>([]);
  const [detail, setDetail] = React.useState<DownloadRunDetail | null>(null);
  const [allDisks, setAllDisks] = React.useState<RegisteredDiskView[]>([]);
  const [extraDiskUuids, setExtraDiskUuids] = React.useState<string[]>([]);
  const [parallelPairs, setParallelPairs] = React.useState<number>(1);
  const [planning, setPlanning] = React.useState(false);
  const [starting, setStarting] = React.useState(false);
  const [controlling, setControlling] = React.useState(false);
  const [exporting, setExporting] = React.useState(false);
  const [preview, setPreview] = React.useState<ConsolidatePlanPreview | null>(null);
  const [selectedGroups, setSelectedGroups] = React.useState<string[]>([]);
  const [fallbackJob, setFallbackJob] = React.useState<ConsolidationJobTelemetry | null>(null);
  const [verifyOpen, setVerifyOpen] = React.useState(false);

  const activeJob = liveJob ?? fallbackJob;
  const isJobLocked = activeJob?.status === 'RUNNING' || activeJob?.status === 'PAUSED';

  const loadBaseData = React.useCallback(async () => {
    try {
      const [runsRes, disksRes, jobRes] = await Promise.all([
        fetchDownloadRuns(1, 50, { hideCancelled: true }),
        fetchDisks(),
        fetchCurrentConsolidationJob(),
      ]);
      setRuns(runsRes.items);
      setAllDisks(disksRes);
      setFallbackJob(jobRes);
      if (!consolidateRunId) {
        const preferred =
          jobRes?.run_id ||
          runsRes.items.find((r) => r.status === 'COMPLETED' || r.status === 'PARTIAL_FAILED' || r.status === 'PAUSED')?.run_id ||
          runsRes.items[0]?.run_id ||
          '';
        if (preferred) {
          setConsolidateRunId(preferred);
        }
      }
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载归类页面基础数据失败');
    }
  }, [consolidateRunId, setConsolidateRunId]);

  React.useEffect(() => {
    void loadBaseData();
  }, [loadBaseData]);

  const loadDetail = React.useCallback(async () => {
    if (!consolidateRunId) {
      setDetail(null);
      return;
    }
    try {
      const d = await fetchDownloadRunDetail(consolidateRunId);
      setDetail(d);
    } catch {
      // 忽略瞬时错误
    }
  }, [consolidateRunId]);

  React.useEffect(() => {
    setPreview(null);
    setSelectedGroups([]);
    setExtraDiskUuids([]);
    void loadDetail();
  }, [consolidateRunId, loadDetail]);

  const boundSet = React.useMemo(
    () => new Set((detail?.disks ?? []).map((d) => d.disk_uuid)),
    [detail],
  );

  const extraDiskOptions = React.useMemo(
    () =>
      allDisks
        .filter((d) => d.online && d.enabled && !boundSet.has(d.disk_uuid))
        .map((d) => ({
          label: `${d.label} (${d.mount_point}) · 可用 ${formatBytes(d.usable_bytes)}`,
          value: d.disk_uuid,
        })),
    [allDisks, boundSet],
  );

  const handlePlan = async () => {
    if (!consolidateRunId) {
      message.warning('请先选择目标下载批次');
      return;
    }
    setPlanning(true);
    try {
      const res = await planConsolidation({
        run_id: consolidateRunId,
        extra_disk_uuids: extraDiskUuids,
        parallel_pairs: parallelPairs,
      });
      setPreview(res);
      setSelectedGroups(res.groups.map((g) => g.task_group));
      if (res.groups.length === 0) {
        message.success('当前所有在线盘任务已达最优同盘聚拢状态，无需移动');
      } else {
        message.success(`已生成归类计划：优先处理小任务，共 ${res.groups.length} 个任务组待归拢`);
      }
    } catch (err) {
      message.error(err instanceof Error ? err.message : '生成归类计划失败');
    } finally {
      setPlanning(false);
    }
  };

  const handleStart = async () => {
    if (!preview) return;
    if (selectedGroups.length === 0) {
      message.warning('请至少勾选一个待归类任务组');
      return;
    }
    setStarting(true);
    try {
      const job = await startConsolidationJob({
        run_id: preview.run_id,
        extra_disk_uuids: extraDiskUuids,
        selected_groups: selectedGroups,
        parallel_pairs: parallelPairs,
      });
      setFallbackJob(job);
      message.success('已启动内存缓冲跨盘归类作业');
    } catch (err) {
      message.error(err instanceof Error ? err.message : '启动归类失败');
    } finally {
      setStarting(false);
    }
  };

  const handleJobAction = async (action: 'pause' | 'resume' | 'cancel') => {
    if (!activeJob) return;
    setControlling(true);
    try {
      if (action === 'pause') {
        await pauseConsolidationJob(activeJob.job_id);
        message.info('已暂停归类作业（已成功移动项保留不动，随盘清单已同步）');
      } else if (action === 'resume') {
        await resumeConsolidationJob(activeJob.job_id);
        message.success('已继续执行剩余归类计划');
      } else {
        await cancelConsolidationJob(activeJob.job_id);
        message.warning('已取消归类作业（已成功移动项完整保留在目标盘，无数据丢失或重复）');
        setPreview(null);
        await loadDetail();
      }
    } catch (err) {
      message.error(err instanceof Error ? err.message : '操作归类作业失败');
    } finally {
      setControlling(false);
    }
  };

  const handleExportExcel = async () => {
    const targetRunId = activeJob?.run_id || consolidateRunId;
    if (!targetRunId) return;
    setExporting(true);
    try {
      const filename = await downloadRunExcelReport(targetRunId, detail?.run.run_name);
      message.success(`已导出报表：${filename}`);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '导出 Excel 失败');
    } finally {
      setExporting(false);
    }
  };

  // 计算勾选任务组的汇总条数与大小
  const selectedStats = React.useMemo(() => {
    if (!preview) return { items: 0, bytes: 0 };
    const set = new Set(selectedGroups);
    let items = 0;
    let bytes = 0;
    for (const g of preview.groups) {
      if (set.has(g.task_group)) {
        items += g.move_items;
        bytes += g.move_bytes;
      }
    }
    return { items, bytes };
  }, [preview, selectedGroups]);

  const diskPlanColumns: ColumnsType<ConsolidateDiskPlanSummary> = [
    {
      title: '磁盘名称',
      key: 'label',
      width: 210,
      render: (_, d) => (
        <Space size={4}>
          <strong>{d.label}</strong>
          {d.is_extra_disk ? <Tag color="cyan" style={{ marginInlineEnd: 0 }}>新加</Tag> : null}
          {d.media_type === 'HDD' ? <Tag color="gold" style={{ marginInlineEnd: 0 }}>HDD</Tag> : null}
        </Space>
      ),
    },
    { title: '挂载点', dataIndex: 'mount_point', key: 'mount_point', width: 130, ellipsis: true },
    {
      title: '当前可用（扣预留）',
      dataIndex: 'usable_bytes',
      key: 'usable_bytes',
      width: 145,
      render: (v: number) => <span className="tabular-nums"><BytesText bytes={v} /></span>,
    },
    {
      title: '计划移入',
      key: 'in',
      width: 145,
      render: (_, d) =>
        d.move_in_items > 0 ? (
          <span className="tabular-nums" style={{ color: '#722ed1' }}>
            +{d.move_in_items} 条 (<BytesText bytes={d.move_in_bytes} />)
          </span>
        ) : '-',
    },
    {
      title: '计划移出',
      key: 'out',
      width: 145,
      render: (_, d) =>
        d.move_out_items > 0 ? (
          <span className="tabular-nums" style={{ color: '#1677ff' }}>
            -{d.move_out_items} 条 (<BytesText bytes={d.move_out_bytes} />)
          </span>
        ) : '-',
    },
    {
      title: '预计完成后剩余',
      dataIndex: 'projected_free',
      key: 'projected_free',
      width: 130,
      render: (v: number) => <span className="tabular-nums"><BytesText bytes={v} /></span>,
    },
    {
      title: '任务组变化',
      key: 'groups',
      width: 110,
      render: (_, d) => (
        <span className="tabular-nums">
          {d.groups_before} → <strong>{d.groups_after}</strong>
        </span>
      ),
    },
  ];

  const groupPlanColumns: ColumnsType<ConsolidateGroupPlan> = [
    { title: '执行序', key: 'idx', width: 64, render: (_, __, i) => <span className="tabular-nums">{i + 1}</span> },
    { title: '任务名称', dataIndex: 'task_group', key: 'task_group', width: 220, ellipsis: true },
    {
      title: '需搬移条数',
      dataIndex: 'move_items',
      key: 'move_items',
      width: 100,
      render: (v: number) => <span className="tabular-nums">{v.toLocaleString()}</span>,
    },
    {
      title: '需搬移大小',
      dataIndex: 'move_bytes',
      key: 'move_bytes',
      width: 115,
      render: (v: number) => <strong className="tabular-nums"><BytesText bytes={v} /></strong>,
    },
    {
      title: '聚拢目标盘',
      dataIndex: 'target_label',
      key: 'target_label',
      width: 165,
      ellipsis: true,
    },
    {
      title: '效果',
      key: 'merged',
      width: 115,
      render: (_, g) =>
        g.fully_merged ? (
          <Tag color="success" style={{ marginInlineEnd: 0 }}>100% 同盘</Tag>
        ) : (
          <Tag color="warning" style={{ marginInlineEnd: 0 }}>尽力聚拢</Tag>
        ),
    },
    {
      title: '移出源盘碎片明细',
      key: 'sources',
      render: (_, g) => (
        <Space size={4} wrap>
          {g.sources.map((s) => (
            <Tag key={s.src_disk_uuid} style={{ marginInlineEnd: 0 }} className="tabular-nums">
              {s.src_disk_label}: {s.item_count}条 (<BytesText bytes={s.total_bytes} />)
            </Tag>
          ))}
        </Space>
      ),
    },
  ];

  const groupProgressColumns: ColumnsType<ConsolidationGroupProgress> = [
    { title: '任务名称', dataIndex: 'task_group', key: 'task_group', width: 220, ellipsis: true },
    { title: '目标盘', dataIndex: 'target_label', key: 'target_label', width: 160, ellipsis: true },
    {
      title: '状态',
      dataIndex: 'state',
      key: 'state',
      width: 90,
      render: (st: string) => {
        const meta = GROUP_STATE_META[st] ?? { label: st, color: 'default' };
        return <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>{meta.label}</Tag>;
      },
    },
    {
      title: '进度',
      key: 'progress',
      width: 240,
      render: (_, g) => {
        const pct = g.total_items > 0 ? Math.min(100, Math.round((g.done_items / g.total_items) * 100)) : 0;
        return (
          <div className="tabular-nums">
            <Progress percent={pct} size="small" status={g.state === 'DONE' ? 'success' : g.state === 'RUNNING' ? 'active' : 'normal'} style={{ marginBottom: 0 }} />
            <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              {g.done_items} / {g.total_items} 条 · <BytesText bytes={g.done_bytes} /> / <BytesText bytes={g.total_bytes} />
            </div>
          </div>
        );
      },
    },
  ];

  const jobPct =
    activeJob && activeJob.total_bytes > 0
      ? Math.min(100, Math.round((activeJob.done_bytes / activeJob.total_bytes) * 100))
      : 0;

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12, width: '100%', minWidth: 0 }}>
      <Card
        size="small"
        title={
          <Space size={8} wrap>
            <SwapOutlined />
            <span>已完成盘任务跨盘聚拢归类</span>
            {detail?.run.status ? <StatusTag status={detail.run.status} /> : null}
          </Space>
        }
        extra={
          <Space wrap>
            <Button
              icon={<SafetyCertificateOutlined />}
              disabled={!consolidateRunId}
              onClick={() => setVerifyOpen(true)}
            >
              核对本批次数据
            </Button>
            <Button
              icon={<FileExcelOutlined />}
              loading={exporting}
              disabled={!consolidateRunId}
              onClick={() => void handleExportExcel()}
            >
              导出最新 Excel
            </Button>
            <Button icon={<ReloadOutlined />} onClick={() => void loadBaseData()}>
              刷新
            </Button>
          </Space>
        }
      >
        <Space direction="vertical" size={10} style={{ width: '100%' }}>
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: 12, alignItems: 'center' }}>
            <Space>
              <span>目标批次：</span>
              <Select
                style={{ width: 320 }}
                placeholder="请选择已暂停或已完成的下载批次"
                value={consolidateRunId || undefined}
                disabled={isJobLocked}
                options={runs.map((r) => ({
                  label: `${r.run_name}（${getStatusLabel(r.status)}）`,
                  value: r.run_id,
                }))}
                onChange={(id) => setConsolidateRunId(id)}
              />
            </Space>
            <Space>
              <span>额外承接空盘：</span>
              <Select
                mode="multiple"
                allowClear
                style={{ minWidth: 260, maxWidth: 420 }}
                placeholder="可选：接入空闲新盘承接归类"
                value={extraDiskUuids}
                disabled={isJobLocked}
                options={extraDiskOptions}
                onChange={(vals) => {
                  setExtraDiskUuids(vals);
                  setPreview(null);
                }}
              />
            </Space>
            <Space>
              <span>并发盘对：</span>
              <Select
                style={{ width: 140 }}
                value={parallelPairs}
                disabled={isJobLocked}
                options={[
                  { label: '1 对（稳妥）', value: 1 },
                  { label: '2 对（4盘+）', value: 2 },
                ]}
                onChange={(v) => setParallelPairs(v)}
              />
            </Space>
            <Button
              type="primary"
              icon={<ExperimentOutlined />}
              loading={planning}
              disabled={!consolidateRunId || isJobLocked}
              onClick={() => void handlePlan()}
            >
              生成移动计划
            </Button>
          </div>
          <Alert
            type="info"
            showIcon
            message="安全机制：源盘顺序大块读入内存缓冲 -> 目标盘写同分区暂存并 Fsync -> 原子重命名上架 -> SQLite 审计提交 -> 串行删源。单盘同一时刻仅执行一个读或写流，暂停或取消绝不丢数据、不产生重复。"
          />
        </Space>
      </Card>

      {activeJob ? (
        <Card
          size="small"
          title={
            <Space size={8} wrap>
              <span>归类执行监控：{activeJob.run_name}</span>
              <StatusTag status={activeJob.status} />
              <span style={{ fontSize: 12, fontWeight: 400, color: 'var(--text-secondary)' }}>
                {activeJob.current_step}
              </span>
            </Space>
          }
          extra={
            <Space wrap>
              {activeJob.status === 'RUNNING' ? (
                <Button
                  icon={<PauseCircleOutlined />}
                  loading={controlling}
                  onClick={() => void handleJobAction('pause')}
                >
                  暂停归类
                </Button>
              ) : null}
              {activeJob.status === 'PAUSED' ? (
                <Button
                  type="primary"
                  icon={<PlayCircleOutlined />}
                  loading={controlling}
                  onClick={() => void handleJobAction('resume')}
                >
                  继续执行
                </Button>
              ) : null}
              {activeJob.status === 'RUNNING' || activeJob.status === 'PAUSED' ? (
                <Popconfirm
                  title="确认取消当前归类作业？"
                  description="已完成移动的数据完整保留在目标盘，未完成项保留在源盘，不会丢失或重复。"
                  okText="确认取消"
                  cancelText="继续执行"
                  okButtonProps={{ danger: true }}
                  onConfirm={() => void handleJobAction('cancel')}
                >
                  <Button danger icon={<StopOutlined />} loading={controlling}>
                    取消归类
                  </Button>
                </Popconfirm>
              ) : null}
            </Space>
          }
        >
          <Space direction="vertical" size={12} style={{ width: '100%' }}>
            <Row gutter={[16, 12]}>
              <Col xs={12} md={6}>
                <Statistic
                  title="实时吞吐速率"
                  value={activeJob.speed_mbps.toFixed(1)}
                  suffix="MB/s"
                  valueStyle={{ color: '#1677ff', fontVariantNumeric: 'tabular-nums' }}
                />
              </Col>
              <Col xs={12} md={6}>
                <Statistic
                  title="已移动 / 总条数"
                  value={`${activeJob.done_items} / ${activeJob.total_items}`}
                  suffix={<span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>({activeJob.done_groups}/{activeJob.total_groups} 组)</span>}
                  valueStyle={{ fontVariantNumeric: 'tabular-nums' }}
                />
              </Col>
              <Col xs={12} md={6}>
                <Statistic
                  title="已移动 / 总大小"
                  formatter={() => (
                    <span className="tabular-nums">
                      <BytesText bytes={activeJob.done_bytes} /> / <BytesText bytes={activeJob.total_bytes} />
                    </span>
                  )}
                />
              </Col>
              <Col xs={12} md={6}>
                <Statistic
                  title="内存缓冲 / ETA"
                  formatter={() => (
                    <span className="tabular-nums" style={{ fontSize: 18 }}>
                      <BytesText bytes={activeJob.mem_used_bytes} /> / <DurationText seconds={activeJob.eta_seconds} />
                    </span>
                  )}
                />
              </Col>
            </Row>

            <Progress
              percent={jobPct}
              status={
                activeJob.status === 'COMPLETED'
                  ? 'success'
                  : activeJob.status === 'FAILED'
                    ? 'exception'
                    : activeJob.status === 'RUNNING'
                      ? 'active'
                      : 'normal'
              }
            />

            <div className="disk-card-grid">
              {activeJob.disks.map((d: ConsolidationDiskTelemetry) => {
                const roleMeta = ROLE_META[d.role] ?? { label: d.role, color: 'default' };
                const borderCol =
                  d.role === 'READING' ? '#1677ff' : d.role === 'WRITING' ? '#722ed1' : undefined;
                return (
                  <article key={d.disk_uuid} className="disk-card-article" aria-label={`归类磁盘 ${d.label}`}>
                    <Card
                      size="small"
                      style={{ borderColor: borderCol }}
                      title={
                        <Space size={6}>
                          <strong>{d.label}</strong>
                          {d.media_type ? <Tag style={{ marginInlineEnd: 0 }}>{d.media_type}</Tag> : null}
                        </Space>
                      }
                      extra={<Tag color={roleMeta.color} style={{ marginInlineEnd: 0 }}>{roleMeta.label}</Tag>}
                    >
                      <div style={{ display: 'flex', flexDirection: 'column', gap: 6, fontSize: 12 }}>
                        <div className="tabular-nums" style={{ display: 'flex', justifyContent: 'space-between' }}>
                          <span style={{ color: 'var(--text-secondary)' }}>当前速率</span>
                          <strong>{d.speed_mbps.toFixed(1)} MB/s</strong>
                        </div>
                        <div className="tabular-nums" style={{ display: 'flex', justifyContent: 'space-between' }}>
                          <span style={{ color: 'var(--text-secondary)' }}>已移入 / 移出</span>
                          <span>
                            入 {d.moved_in_items} (<BytesText bytes={d.moved_in_bytes} />) · 出 {d.moved_out_items} (<BytesText bytes={d.moved_out_bytes} />)
                          </span>
                        </div>
                        <div className="tabular-nums" style={{ display: 'flex', justifyContent: 'space-between' }}>
                          <span style={{ color: 'var(--text-secondary)' }}>实时剩余空间</span>
                          <span><BytesText bytes={d.free_bytes} /></span>
                        </div>
                        {d.current_full_path ? (
                          <Tooltip title={d.current_full_path}>
                            <div
                              style={{
                                padding: '5px 8px',
                                borderRadius: 4,
                                background: 'var(--surface-muted)',
                                fontSize: 11,
                                overflow: 'hidden',
                                textOverflow: 'ellipsis',
                                whiteSpace: 'nowrap',
                              }}
                            >
                              <div><strong>{d.current_task}</strong>{d.peer_disk_label ? ` (${d.role === 'READING' ? '→' : '←'} ${d.peer_disk_label})` : ''}</div>
                              <div style={{ color: 'var(--text-secondary)', overflow: 'hidden', textOverflow: 'ellipsis' }}>
                                {d.current_full_path}
                              </div>
                            </div>
                          </Tooltip>
                        ) : (
                          <div style={{ fontSize: 11, color: 'var(--text-secondary)', padding: '5px 8px' }}>
                            当前无活跃读写路径
                          </div>
                        )}
                      </div>
                    </Card>
                  </article>
                );
              })}
            </div>

            <Table
              size="small"
              rowKey="task_group"
              columns={groupProgressColumns}
              dataSource={activeJob.groups}
              pagination={{ pageSize: 8, size: 'small' }}
              scroll={{ x: 760 }}
            />
          </Space>
        </Card>
      ) : null}

      {preview && !isJobLocked ? (
        <Card
          size="small"
          title={
            <Space size={8} wrap>
              <span>归类移动计划预览（优先处理数据量少的任务）</span>
              <Tag color="blue" className="tabular-nums">
                整组同盘率 {(preview.single_disk_rate_before * 100).toFixed(1)}% → {(preview.single_disk_rate_after * 100).toFixed(1)}%
              </Tag>
              <Tag className="tabular-nums">
                缓冲预算 <BytesText bytes={preview.mem_budget_bytes} />
              </Tag>
            </Space>
          }
          extra={
            <Button
              type="primary"
              icon={<PlayCircleOutlined />}
              loading={starting}
              disabled={selectedGroups.length === 0}
              onClick={() => void handleStart()}
            >
              确认并高效执行（已选 {selectedGroups.length} 组 / {selectedStats.items} 条 / {formatBytes(selectedStats.bytes)}）
            </Button>
          }
        >
          {preview.groups.length === 0 ? (
            <Empty description="当前在线盘任务均已聚拢到最佳单盘，无需跨盘移动" />
          ) : (
            <Space direction="vertical" size={12} style={{ width: '100%' }}>
              {preview.offline_skipped_disks && preview.offline_skipped_disks.length > 0 ? (
                <Alert
                  type="warning"
                  showIcon
                  message={`已自动跳过离线磁盘：${preview.offline_skipped_disks.join('、')}（其上数据保持原位不动）`}
                />
              ) : null}
              <Table
                size="small"
                rowKey="disk_uuid"
                columns={diskPlanColumns}
                dataSource={preview.disks}
                pagination={false}
                scroll={{ x: 960 }}
              />
              <Table
                size="small"
                rowKey="task_group"
                columns={groupPlanColumns}
                dataSource={preview.groups}
                pagination={{ pageSize: 12, size: 'small' }}
                scroll={{ x: 980 }}
                rowSelection={{
                  selectedRowKeys: selectedGroups,
                  onChange: (keys) => setSelectedGroups(keys.map(String)),
                }}
              />
            </Space>
          )}
        </Card>
      ) : null}

      <VerifyRunModal
        open={verifyOpen}
        runId={consolidateRunId}
        runName={detail?.run.run_name || consolidateRunId}
        disks={detail?.disks ?? []}
        onClose={() => setVerifyOpen(false)}
      />
    </div>
  );
};
