import React from 'react';
import {
  Alert,
  Button,
  Card,
  Empty,
  Select,
  Space,
  Table,
  Tag,
  message,
} from 'antd';
import {
  ExperimentOutlined,
  FileExcelOutlined,
  PlayCircleOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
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
  ConsolidationJobTelemetry,
} from '../../types/consolidate';
import type { RegisteredDiskView } from '../../types/disk';
import type { DownloadRunDetail, DownloadRunSummary } from '../../types/download';
import { BytesText, formatBytes } from '../../components/BytesText';
import { StatusTag, getStatusLabel } from '../../components/StatusTag';
import { VerifyRunModal } from '../downloads/VerifyRunModal';
import { ConsolidationLiveMonitor } from './ConsolidationLiveMonitor';

/** 归类计划单盘空间前后对比表格列（模块级常量避免无意义重建） */
const DISK_PLAN_COLUMNS: ColumnsType<ConsolidateDiskPlanSummary> = [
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
    title: '可用预算（扣预留与待下）',
    key: 'usable_bytes',
    width: 170,
    render: (_, d) => (
      <div className="tabular-nums">
        <BytesText bytes={d.usable_bytes} />
        {d.pending_bytes && d.pending_bytes > 0 ? (
          <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
            含待下预留 <BytesText bytes={d.pending_bytes} />
          </div>
        ) : null}
      </div>
    ),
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
    width: 160,
    render: (_, d) =>
      d.move_out_items > 0 ? (
        <div className="tabular-nums" style={{ color: '#1677ff' }}>
          <div>-{d.move_out_items} 条 (<BytesText bytes={d.move_out_bytes} />)</div>
          {d.shared_out_bytes && d.shared_out_bytes > 0 ? (
            <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              共享保留 <BytesText bytes={d.shared_out_bytes} />
            </div>
          ) : null}
        </div>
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

/** 归类计划任务组表格列（模块级常量避免无意义重建） */
const GROUP_PLAN_COLUMNS: ColumnsType<ConsolidateGroupPlan> = [
  { title: '执行序', key: 'idx', width: 64, render: (_, __, i) => <span className="tabular-nums">{i + 1}</span> },
  { title: '任务名称', dataIndex: 'task_group', key: 'task_group', width: 220, ellipsis: true },
  {
    title: '需搬移条数',
    dataIndex: 'move_items',
    key: 'move_items',
    width: 115,
    render: (_, g) => (
      <div className="tabular-nums">
        <div>{g.move_items.toLocaleString()}</div>
        {g.reassign_pending_items && g.reassign_pending_items > 0 ? (
          <div style={{ fontSize: 11, color: '#1677ff' }}>
            +{g.reassign_pending_items} 待下改派
          </div>
        ) : null}
      </div>
    ),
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

/** 判断取消勾选部分任务组后，已勾选任务对任一目标盘的累计移入量是否超出该盘初始可用预算 */
function detectSubsetSpaceDependency(preview: ConsolidatePlanPreview, selectedGroups: string[]): string[] {
  const selectedSet = new Set(selectedGroups);
  if (selectedSet.size === preview.groups.length) {
    return [];
  }
  const usableByDisk = new Map<string, number>();
  const labelByDisk = new Map<string, string>();
  for (const d of preview.disks) {
    usableByDisk.set(d.disk_uuid, d.usable_bytes);
    labelByDisk.set(d.disk_uuid, d.label);
  }
  const needByDisk = new Map<string, number>();
  for (const g of preview.groups) {
    if (!selectedSet.has(g.task_group)) continue;
    needByDisk.set(g.target_disk_uuid, (needByDisk.get(g.target_disk_uuid) ?? 0) + g.move_bytes);
  }
  const depLabels: string[] = [];
  needByDisk.forEach((need, diskUuid) => {
    const usable = usableByDisk.get(diskUuid) ?? 0;
    if (need > usable) {
      depLabels.push(labelByDisk.get(diskUuid) || diskUuid);
    }
  });
  return depLabels;
}

/** 独立功能页：已完成盘任务跨盘聚拢归类（内存缓冲流水线 + 单条原子提交 + 可视化路径/进度 + 可暂停/取消） */
export const ConsolidatePage: React.FC = () => {
  const consolidateRunId = useAppStore((s) => s.consolidateRunId);
  const setConsolidateRunId = useAppStore((s) => s.setConsolidateRunId);
  // 仅订阅轻量级基础字符串与布尔状态，防止 500ms SSE 触发整页重渲染
  const liveStatusKey = useTelemetryStore((s) =>
    s.activeConsolidation
      ? `${s.activeConsolidation.job_id}:${s.activeConsolidation.status}:${s.activeConsolidation.run_id}`
      : '',
  );
  const isLiveLocked = useTelemetryStore(
    (s) =>
      s.activeConsolidation?.status === 'RUNNING' ||
      s.activeConsolidation?.status === 'PAUSED',
  );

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

  const prevLiveStatusRef = React.useRef('');
  const isFallbackLocked =
    !liveStatusKey && (fallbackJob?.status === 'RUNNING' || fallbackJob?.status === 'PAUSED');
  const isJobLocked = isLiveLocked || isFallbackLocked;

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

  // 归类作业状态切换为终态或暂停时自动刷新批次详情与磁盘列表，确保新加盘同步到核对弹窗
  React.useEffect(() => {
    const prev = prevLiveStatusRef.current;
    prevLiveStatusRef.current = liveStatusKey;
    if (!liveStatusKey || liveStatusKey === prev) return;
    const parts = liveStatusKey.split(':');
    const st = parts[1];
    if (st === 'COMPLETED' || st === 'FAILED' || st === 'CANCELLED' || st === 'PAUSED') {
      void Promise.all([
        loadDetail(),
        fetchDisks().then((res) => setAllDisks(res)).catch(() => undefined),
        fetchDownloadRuns(1, 50, { hideCancelled: true }).then((res) => setRuns(res.items)).catch(() => undefined),
      ]);
    }
  }, [liveStatusKey, loadDetail]);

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

  const handlePlan = React.useCallback(async (onlySelected?: string[]) => {
    if (!consolidateRunId) {
      message.warning('请先选择目标下载批次');
      return;
    }
    setPlanning(true);
    try {
      const res = await planConsolidation({
        run_id: consolidateRunId,
        extra_disk_uuids: extraDiskUuids,
        selected_groups: onlySelected && onlySelected.length > 0 ? onlySelected : undefined,
        parallel_pairs: parallelPairs,
      });
      setPreview(res);
      setSelectedGroups(res.groups.map((g) => g.task_group));
      if (res.groups.length === 0) {
        message.success('当前所选范围已达最优同盘聚拢状态，无需移动');
      } else {
        message.success(`已生成归类计划：优先处理小任务，共 ${res.groups.length} 个任务组待归拢`);
      }
    } catch (err) {
      message.error(err instanceof Error ? err.message : '生成归类计划失败');
    } finally {
      setPlanning(false);
    }
  }, [consolidateRunId, extraDiskUuids, parallelPairs]);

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

  const handleJobAction = React.useCallback(async (action: 'pause' | 'resume' | 'cancel', jobId: string) => {
    if (!jobId) return;
    setControlling(true);
    try {
      if (action === 'pause') {
        await pauseConsolidationJob(jobId);
        message.info('已暂停归类作业（已成功移动项保留不动，随盘清单已同步）');
      } else if (action === 'resume') {
        await resumeConsolidationJob(jobId);
        message.success('已继续执行剩余归类计划');
      } else {
        await cancelConsolidationJob(jobId);
        message.warning('已取消归类作业（已成功移动项完整保留在目标盘，无数据丢失或重复）');
        setPreview(null);
        await loadDetail();
      }
      const latest = await fetchCurrentConsolidationJob().catch(() => null);
      if (latest) {
        setFallbackJob(latest);
      }
    } catch (err) {
      message.error(err instanceof Error ? err.message : '操作归类作业失败');
    } finally {
      setControlling(false);
    }
  }, [loadDetail]);

  const handleExportExcel = async () => {
    const targetRunId = consolidateRunId;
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

  // 计算勾选任务组的汇总条数、大小及是否依赖未勾选组先腾出空间
  const selectedStats = React.useMemo(() => {
    if (!preview) {
      return { items: 0, bytes: 0, isSubset: false, depDisks: [] as string[] };
    }
    const set = new Set(selectedGroups);
    let items = 0;
    let bytes = 0;
    for (const g of preview.groups) {
      if (set.has(g.task_group)) {
        items += g.move_items;
        bytes += g.move_bytes;
      }
    }
    const isSubset = selectedGroups.length > 0 && selectedGroups.length < preview.groups.length;
    const depDisks = isSubset ? detectSubsetSpaceDependency(preview, selectedGroups) : [];
    return { items, bytes, isSubset, depDisks };
  }, [preview, selectedGroups]);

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

      <ConsolidationLiveMonitor
        fallbackJob={fallbackJob}
        controlling={controlling}
        onJobAction={handleJobAction}
      />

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
            <Space wrap>
              {selectedStats.isSubset ? (
                <Button
                  size="small"
                  loading={planning}
                  onClick={() => void handlePlan(selectedGroups)}
                >
                  按已勾选任务重算计划
                </Button>
              ) : null}
              <Button
                type="primary"
                icon={<PlayCircleOutlined />}
                loading={starting}
                disabled={selectedGroups.length === 0 || selectedStats.depDisks.length > 0}
                onClick={() => void handleStart()}
              >
                确认并高效执行（已选 {selectedGroups.length} 组 / {selectedStats.items} 条 / {formatBytes(selectedStats.bytes)}）
              </Button>
            </Space>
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
              {selectedStats.depDisks.length > 0 ? (
                <Alert
                  type="warning"
                  showIcon
                  message={`所选子集对磁盘「${selectedStats.depDisks.join('、')}」存在腾空空间依赖：其计划移入量依赖未勾选任务组先行移出腾空，请先点击「按已勾选任务重算计划」后再启动。`}
                />
              ) : selectedStats.isSubset ? (
                <Alert
                  type="info"
                  showIcon
                  message="你已修改勾选范围，建议点击「按已勾选任务重算计划」核实最终目标盘与预计剩余空间。"
                />
              ) : null}
              <Table
                size="small"
                rowKey="disk_uuid"
                columns={DISK_PLAN_COLUMNS}
                dataSource={preview.disks}
                pagination={false}
                scroll={{ x: 1020 }}
              />
              <Table
                size="small"
                rowKey="task_group"
                columns={GROUP_PLAN_COLUMNS}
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
        runStatus={detail?.run.status}
        disks={detail?.disks ?? []}
        onRunMutated={() => void loadDetail()}
        onClose={() => setVerifyOpen(false)}
      />
    </div>
  );
};
