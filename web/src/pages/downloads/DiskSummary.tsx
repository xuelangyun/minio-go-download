import React from 'react';
import { Progress, Space, Table, Tag, Tooltip } from 'antd';
import { CheckCircleOutlined, ExclamationCircleOutlined } from '@ant-design/icons';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { DownloadRunDisk, DownloadRunSummary } from '../../types/download';
import type { ActiveRunTelemetry, DiskTelemetry } from '../../types/telemetry';
import { BytesText, formatBytes } from '../../components/BytesText';
import { DurationText, formatFinishClockTime } from '../../components/DurationText';

/** 单组磁盘聚合指标（用于「已完结盘 / 正在下载盘 / 全批合计」统计） */
export interface DiskSummaryBucket {
  /** 磁盘数量 */
  diskCount: number;
  /** 合计分配条数 */
  assignedItems: number;
  /** 合计已完成条数（含空跳过，与单盘统计口径一致） */
  completedItems: number;
  /** 完成百分比（0~100） */
  pct: number;
  /** 合计分配预估字节 */
  assignedBytes: number;
  /** 合计已写字节 */
  writtenBytes: number;
  /** 合计瞬时速率（MB/s） */
  speedMBps: number;
  /** 合计活跃文件流数 */
  activeFiles: number;
  /** 组内最大预计剩余秒数（-1 表示未知） */
  maxEtaSeconds: number;
  /** 有物理 IO 数据的盘数 */
  ioDiskCount: number;
  /** 合计物理写速率（MB/s） */
  ioWriteMBps: number;
  /** 有实时空间水位的盘数（按挂载点去重防重复累加） */
  spaceDiskCount: number;
  /** 合计剩余空间字节 */
  freeBytes: number;
  /** 合计总容量字节 */
  totalBytes: number;
  /** 合计安全预留字节 */
  reserveBytes: number;
  /** 合计空间已用百分比（0~100） */
  spaceUsedPct: number;
  /** 是否存在任意低空间预警盘 */
  hasLowSpaceWarn: boolean;
  /** 组内单盘超出真实可用空间的超配字节总计 */
  oversubscribedBytes: number;
}

/** 批次总大小与条数独立对账结果（检查是否存在重复计算或漏算） */
export interface RunSizeReconciliation {
  /** 是否全部恒等式一致 */
  ok: boolean;
  /** 条数核对：各盘已分配 + 待分配 === 批次总条数 */
  itemsDiff: number;
  /** 预估总大小核对：各盘分配预估 + 待分配预估 === 批次预估总大小 */
  expectedBytesDiff: number;
  /** 已写字节核对：各盘已写之和 === 批次总已写 */
  writtenBytesDiff: number;
  /** 已完成条数核对：各盘完成之和 === 批次已完成 + 空跳过 */
  completedItemsDiff: number;
  /** 悬停明细文本 */
  tooltipLines: string[];
}

export interface DiskMonitorSummary {
  /** 全部绑定盘（含已完成 / 满盘 / 暂停 / 离线历史盘） */
  all: DiskSummaryBucket;
  /** 已完结/历史盘（已完成、满盘、离线保留或已暂停且非当前写入中） */
  settled: DiskSummaryBucket;
  /** 正在执行中的活跃在线盘（ONLINE 且仍有未完成任务） */
  executing: DiskSummaryBucket;
  /** 已完成盘数量 */
  doneCount: number;
  /** 批次级汇总口径（全批已落盘、待分配与总预估） */
  runTotalItems: number;
  runCompletedItems: number;
  runSkippedEmptyItems: number;
  runFailedItems: number;
  runExpectedBytes: number;
  runDownloadedBytes: number;
  unassignedItems: number;
  unassignedBytes: number;
  /** 自动对账结果 */
  reconcile: RunSizeReconciliation;
}

function createEmptyBucket(): DiskSummaryBucket {
  return {
    diskCount: 0,
    assignedItems: 0,
    completedItems: 0,
    pct: 0,
    assignedBytes: 0,
    writtenBytes: 0,
    speedMBps: 0,
    activeFiles: 0,
    maxEtaSeconds: -1,
    ioDiskCount: 0,
    ioWriteMBps: 0,
    spaceDiskCount: 0,
    freeBytes: 0,
    totalBytes: 0,
    reserveBytes: 0,
    spaceUsedPct: 0,
    hasLowSpaceWarn: false,
    oversubscribedBytes: 0,
  };
}

function normalizeMountKey(mp: string, fallbackUuid: string): string {
  const cleaned = mp.trim().replace(/[\\/]+$/, '').toLowerCase();
  return cleaned || `uuid::${fallbackUuid}`;
}

function finalizeBucket(b: DiskSummaryBucket): DiskSummaryBucket {
  b.pct = b.assignedItems > 0 ? Math.min(100, Math.round((b.completedItems / b.assignedItems) * 100)) : 0;
  b.spaceUsedPct =
    b.totalBytes > 0 ? Math.min(100, Math.round(((b.totalBytes - b.freeBytes) / b.totalBytes) * 100)) : 0;
  return b;
}

/** 汇总当前批次「已经下载 / 正在下载 / 待分配 / 全批合计」并执行 4 项独立对账校验 */
export function computeDiskMonitorSummary(
  runStatus: string,
  runSummary: DownloadRunSummary,
  disks: DownloadRunDisk[],
  fallbackUnassignedItems: number,
  fallbackUnassignedBytes: number,
  liveRun: ActiveRunTelemetry | null,
): DiskMonitorSummary {
  const liveDisks = liveRun?.disks ?? [];
  const liveByUuid: Record<string, DiskTelemetry> = {};
  for (const d of liveDisks) {
    liveByUuid[d.disk_uuid] = d;
  }

  // 合并 detail.disks 与 liveDisks（防止热加盘瞬间 detail 尚未刷回时漏算新盘导致误报偏差）
  const mergedDisks: DownloadRunDisk[] = [...disks];
  const existingUuids = new Set(disks.map((d) => d.disk_uuid));
  for (const ld of liveDisks) {
    if (!existingUuids.has(ld.disk_uuid)) {
      mergedDisks.push({
        id: 0,
        run_id: runSummary.run_id,
        disk_uuid: ld.disk_uuid,
        label: ld.label,
        mount_point: ld.mount_point,
        data_root: '',
        priority_order: mergedDisks.length,
        runtime_state: ld.runtime_state,
        assigned_items: ld.assigned_items ?? 0,
        completed_items: ld.completed_items ?? 0,
        assigned_bytes: ld.assigned_bytes ?? 0,
        written_bytes: ld.written_bytes ?? 0,
      });
    }
  }

  const all = createEmptyBucket();
  const settled = createEmptyBucket();
  const executing = createEmptyBucket();
  const seenAllMounts = new Set<string>();
  const seenSettledMounts = new Set<string>();
  const seenExecMounts = new Set<string>();
  let doneCount = 0;

  const isRunStatusActive = runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK';

  const accumulate = (
    bucket: DiskSummaryBucket,
    seenMounts: Set<string>,
    disk: DownloadRunDisk,
    live: DiskTelemetry | undefined,
    isLive: boolean,
  ) => {
    const assigned = live?.assigned_items ?? disk.assigned_items;
    const completed = live?.completed_items ?? disk.completed_items;
    const assignedBytes = live?.assigned_bytes ?? disk.assigned_bytes;
    const writtenBytes = live?.written_bytes ?? disk.written_bytes;
    const speed = isLive ? (live?.speed_mbps ?? 0) : 0;
    const activeFiles = isLive ? (live?.active_files ?? 0) : 0;
    const eta = isLive ? (live?.eta_seconds ?? -1) : -1;

    bucket.diskCount += 1;
    bucket.assignedItems += assigned;
    bucket.completedItems += completed;
    bucket.assignedBytes += assignedBytes;
    bucket.writtenBytes += writtenBytes;
    bucket.speedMBps += speed;
    bucket.activeFiles += activeFiles;
    if (eta > bucket.maxEtaSeconds) {
      bucket.maxEtaSeconds = eta;
    }

    if (isLive && live?.io?.supported) {
      bucket.ioDiskCount += 1;
      bucket.ioWriteMBps += live.io.write_mbps;
    }

    const free = live?.free_bytes ?? 0;
    const total = live?.total_bytes ?? 0;
    const reserve = live?.reserve_bytes ?? 0;
    if (free > 0) {
      if (isLive && live?.runtime_state === 'ONLINE') {
        const remNeed = Math.max(0, assignedBytes - writtenBytes);
        const usable = Math.max(0, free - reserve);
        if (remNeed > usable + 1024 * 1024 * 1024) {
          bucket.oversubscribedBytes += remNeed - usable;
        }
      }
      const mountKey = normalizeMountKey(live?.mount_point ?? disk.mount_point, disk.disk_uuid);
      if (!seenMounts.has(mountKey)) {
        seenMounts.add(mountKey);
        bucket.spaceDiskCount += 1;
        bucket.freeBytes += free;
        bucket.totalBytes += total;
        bucket.reserveBytes += reserve;
        if (reserve > 0 && free < reserve * 2) {
          bucket.hasLowSpaceWarn = true;
        }
      }
    }
  };

  for (const rd of mergedDisks) {
    const live = liveByUuid[rd.disk_uuid];
    const isLive = isRunStatusActive && Boolean(live);
    const state = live?.runtime_state ?? rd.runtime_state;
    const assigned = live?.assigned_items ?? rd.assigned_items;
    const completed = live?.completed_items ?? rd.completed_items;
    const activeFiles = isLive ? (live?.active_files ?? 0) : 0;
    const eta = isLive ? (live?.eta_seconds ?? -1) : -1;
    const isDone = assigned > 0 && completed >= assigned && (!isLive || eta === 0);

    if (isDone) {
      doneCount += 1;
    }

    accumulate(all, seenAllMounts, rd, live, isLive);

    const isExecuting =
      isLive &&
      state === 'ONLINE' &&
      !isDone &&
      (assigned > completed || activeFiles > 0 || eta > 0);
    if (isExecuting) {
      accumulate(executing, seenExecMounts, rd, live, isLive);
    } else {
      accumulate(settled, seenSettledMounts, rd, live, isLive);
    }
  }

  finalizeBucket(all);
  finalizeBucket(settled);
  finalizeBucket(executing);

  const runTotalItems = liveRun?.total_items ?? runSummary.total_items ?? 0;
  const runCompletedItems = liveRun?.completed_items ?? runSummary.completed_items ?? 0;
  const runSkippedEmptyItems = liveRun?.skipped_empty_items ?? runSummary.skipped_empty_items ?? 0;
  const runFailedItems = liveRun?.failed_items ?? runSummary.failed_items ?? 0;
  const runExpectedBytes = liveRun?.expected_bytes ?? runSummary.expected_bytes ?? 0;
  const runDownloadedBytes = liveRun?.downloaded_bytes ?? runSummary.downloaded_bytes ?? 0;

  const unassignedItems =
    liveRun && typeof liveRun.unassigned_items === 'number'
      ? Math.max(0, liveRun.unassigned_items)
      : Math.max(0, fallbackUnassignedItems);
  const unassignedBytes =
    liveRun && typeof liveRun.unassigned_bytes === 'number'
      ? Math.max(0, liveRun.unassigned_bytes)
      : Math.max(0, fallbackUnassignedBytes);

  // 独立对账 4 项恒等式（不靠 total - assigned 倒减掩盖误差）
  const itemsDiff = all.assignedItems + unassignedItems - runTotalItems;
  const expectedBytesDiff = all.assignedBytes + unassignedBytes - runExpectedBytes;
  const writtenBytesDiff = all.writtenBytes - runDownloadedBytes;
  const completedItemsDiff = all.completedItems - (runCompletedItems + runSkippedEmptyItems);
  const ok =
    itemsDiff === 0 &&
    expectedBytesDiff === 0 &&
    writtenBytesDiff === 0 &&
    completedItemsDiff === 0;

  const fmtSigned = (n: number, unit: string) => (n === 0 ? '一致' : `偏差 ${n > 0 ? '+' : ''}${n}${unit}`);
  const fmtSignedBytes = (n: number) =>
    n === 0 ? '一致' : `偏差 ${n > 0 ? '+' : '-'}${formatBytes(Math.abs(n))}`;

  const tooltipLines = [
    `1. 条数对账：各盘已分配 ${all.assignedItems.toLocaleString()} + 待分配 ${unassignedItems.toLocaleString()} = ${(all.assignedItems + unassignedItems).toLocaleString()} / 批次总计 ${runTotalItems.toLocaleString()}（${fmtSigned(itemsDiff, '条')}）`,
    `2. 预估大小对账：各盘分配预估 ${formatBytes(all.assignedBytes)} + 待分配 ${formatBytes(unassignedBytes)} = ${formatBytes(all.assignedBytes + unassignedBytes)} / 批次预估 ${formatBytes(runExpectedBytes)}（${fmtSignedBytes(expectedBytesDiff)}）`,
    `3. 已写字节对账：各盘已写之和 ${formatBytes(all.writtenBytes)} / 批次总已写 ${formatBytes(runDownloadedBytes)}（${fmtSignedBytes(writtenBytesDiff)}）`,
    `4. 已完成对账：各盘完成之和 ${all.completedItems.toLocaleString()} / 批次完成 ${runCompletedItems.toLocaleString()} + 空跳过 ${runSkippedEmptyItems.toLocaleString()}（${fmtSigned(completedItemsDiff, '条')}）`,
    '说明：实际已写字节与清单预估大小如有轻微差异，属于 MinIO 真实对象体积与 PG 预估字段的正常差异，非重复计算。',
  ];

  return {
    all,
    settled,
    executing,
    doneCount,
    runTotalItems,
    runCompletedItems,
    runSkippedEmptyItems,
    runFailedItems,
    runExpectedBytes,
    runDownloadedBytes,
    unassignedItems,
    unassignedBytes,
    reconcile: {
      ok,
      itemsDiff,
      expectedBytesDiff,
      writtenBytesDiff,
      completedItemsDiff,
      tooltipLines,
    },
  };
}

function buildSpaceTooltip(label: string, b: DiskSummaryBucket): string {
  const scopeText =
    b.spaceDiskCount < b.diskCount
      ? `已统计 ${b.spaceDiskCount}/${b.diskCount} 块在线盘空间（按挂载点去重）`
      : `共 ${b.spaceDiskCount} 块盘（按挂载点去重）`;
  const totalPart = b.totalBytes > 0 ? ` / 合计总计 ${formatBytes(b.totalBytes)} (已用 ${b.spaceUsedPct}%)` : '';
  return `${label}（${scopeText}）：合计剩余 ${formatBytes(b.freeBytes)}${totalPart} · 合计预留 ${formatBytes(b.reserveBytes)}`;
}

const ReconcileBadge: React.FC<{ reconcile: RunSizeReconciliation }> = ({ reconcile }) => (
  <Tooltip
    styles={{ root: { maxWidth: 520 } }}
    title={
      <div style={{ display: 'flex', flexDirection: 'column', gap: 4, fontSize: 12 }}>
        {reconcile.tooltipLines.map((line, i) => (
          <div key={i}>{line}</div>
        ))}
      </div>
    }
  >
    {reconcile.ok ? (
      <Tag color="success" icon={<CheckCircleOutlined />} style={{ marginInlineEnd: 0, cursor: 'help' }}>
        总大小核对一致
      </Tag>
    ) : (
      <Tag color="error" icon={<ExclamationCircleOutlined />} style={{ marginInlineEnd: 0, cursor: 'help' }}>
        总大小核对有偏差
      </Tag>
    )}
  </Tooltip>
);

export interface DiskSummaryProps {
  /** 批次 ID */
  runId: string;
  /** 批次状态 */
  runStatus: string;
  /** 批次持久化摘要（非活跃态及对账基准） */
  runSummary: DownloadRunSummary;
  /** 批次绑定磁盘快照 */
  disks: DownloadRunDisk[];
  /** 详情接口独立返回的待分配条数 */
  fallbackUnassignedItems: number;
  /** 详情接口独立返回的待分配预估字节 */
  fallbackUnassignedBytes: number;
}

/** 卡片视图顶部三行紧凑合计与对账条（独立订阅 500ms SSE，零穿透 DownloadsPage 顶层重渲染） */
export const DiskSummaryBar: React.FC<DiskSummaryProps> = React.memo(({
  runId,
  runStatus,
  runSummary,
  disks,
  fallbackUnassignedItems,
  fallbackUnassignedBytes,
}) => {
  const liveRun = useTelemetryStore((s) => (runId ? s.runById[runId] ?? null : null));
  const summary = React.useMemo(
    () =>
      computeDiskMonitorSummary(
        runStatus,
        runSummary,
        disks,
        fallbackUnassignedItems,
        fallbackUnassignedBytes,
        liveRun,
      ),
    [runStatus, runSummary, disks, fallbackUnassignedItems, fallbackUnassignedBytes, liveRun],
  );

  if (disks.length === 0 && summary.unassignedItems === 0) {
    return null;
  }

  const { all, settled, executing, reconcile } = summary;

  const renderSpaceValue = (title: string, b: DiskSummaryBucket) => {
    if (b.spaceDiskCount === 0) {
      return <span style={{ color: 'var(--text-secondary)' }}>--</span>;
    }
    return (
      <Tooltip title={buildSpaceTooltip(title, b)}>
        <span
          style={{
            cursor: 'help',
            color: b.hasLowSpaceWarn || b.spaceUsedPct >= 92 ? '#d46b08' : 'var(--text-primary)',
          }}
        >
          剩 <strong><BytesText bytes={b.freeBytes} /></strong>
          {b.totalBytes > 0 ? (
            <span style={{ color: 'var(--text-secondary)' }}> ({b.spaceUsedPct}%)</span>
          ) : null}
        </span>
      </Tooltip>
    );
  };

  const execFinishClock = executing.maxEtaSeconds > 0 ? formatFinishClockTime(executing.maxEtaSeconds) : '';
  const totalDoneCombined = summary.runCompletedItems + summary.runSkippedEmptyItems;
  const totalPct =
    summary.runTotalItems > 0 ? Math.min(100, Math.round((totalDoneCombined / summary.runTotalItems) * 100)) : 0;
  const allDone = summary.runTotalItems > 0 && totalDoneCombined >= summary.runTotalItems;

  return (
    <section className="disk-summary-panel tabular-nums" aria-label="目标磁盘监控合计与总大小对账">
      <div className="disk-summary-header">
        <div className="disk-summary-header-left">
          <span className="disk-summary-title">批次汇总与总大小核对</span>
          {summary.unassignedItems > 0 ? (
            <Tag color="orange" style={{ marginInlineEnd: 0 }}>
              待分配 {summary.unassignedItems.toLocaleString()} 条 · <BytesText bytes={summary.unassignedBytes} />
            </Tag>
          ) : null}
          {executing.oversubscribedBytes > 0 ? (
            <Tooltip title="部分在跑盘的待下预估体积超出其当前物理剩余空间（已扣预留），可点顶部「加盘 / 整理超配」无损修剪并分配给新盘">
              <Tag color="warning" style={{ marginInlineEnd: 0, cursor: 'help' }}>
                单盘超配约 <BytesText bytes={executing.oversubscribedBytes} />
              </Tag>
            </Tooltip>
          ) : null}
          {summary.runFailedItems > 0 ? (
            <Tag color="error" style={{ marginInlineEnd: 0 }}>
              失败 {summary.runFailedItems.toLocaleString()} 条
            </Tag>
          ) : null}
        </div>
        <ReconcileBadge reconcile={reconcile} />
      </div>

      <div className="disk-summary-grid">
        {/* 列 1：已完结盘（已下完/满盘/离线保留，与「正在下载」互斥相加等于全批） */}
        <div className="disk-summary-card">
          <div className="disk-summary-card-head">
            <Tag color="success" style={{ marginInlineEnd: 0 }}>已完结盘</Tag>
            <span className="disk-summary-count">{settled.diskCount} 块</span>
          </div>
          <div className="disk-summary-kv">
            <span className="disk-summary-kv-label">完成条数</span>
            <span className="disk-summary-kv-value">
              {settled.diskCount > 0 ? (
                <>
                  <strong>{settled.completedItems.toLocaleString()}</strong> / {settled.assignedItems.toLocaleString()} 条
                  <span style={{ color: '#52c41a', marginLeft: 4 }}>({settled.pct}%)</span>
                </>
              ) : (
                <span style={{ color: 'var(--text-secondary)' }}>暂无已完结盘</span>
              )}
            </span>
          </div>
          <div className="disk-summary-kv">
            <span className="disk-summary-kv-label">已写 / 分配</span>
            <span className="disk-summary-kv-value">
              {settled.diskCount > 0 ? (
                <>
                  <strong><BytesText bytes={settled.writtenBytes} /></strong>
                  <span style={{ color: 'var(--text-secondary)' }}> / <BytesText bytes={settled.assignedBytes} /></span>
                </>
              ) : (
                <span style={{ color: 'var(--text-secondary)' }}>--</span>
              )}
            </span>
          </div>
          <Progress
            percent={settled.diskCount > 0 ? settled.pct : 0}
            size="small"
            showInfo={false}
            strokeColor="#52c41a"
            style={{ margin: 0 }}
          />
          <div className="disk-summary-card-foot">
            <span className="disk-summary-foot-ellipsis">
              {settled.spaceDiskCount > 0 ? (
                <>在线空间 {renderSpaceValue('已完结盘在线空间合计', settled)}</>
              ) : settled.diskCount > 0 ? (
                '已离线 / 归档保留'
              ) : (
                '全部任务均在执行盘'
              )}
            </span>
            <span className="disk-summary-foot-right">
              {settled.diskCount > 0 ? `已完成 ${summary.doneCount} 块` : '--'}
            </span>
          </div>
        </div>

        {/* 列 2：正在下载（当前活跃写入中的盘） */}
        <div className="disk-summary-card">
          <div className="disk-summary-card-head">
            <Tag color={executing.diskCount > 0 ? 'processing' : 'default'} style={{ marginInlineEnd: 0 }}>
              正在下载
            </Tag>
            <span className="disk-summary-count">
              {executing.diskCount} 块
              {executing.diskCount > 0 ? (
                <strong style={{ color: '#1677ff', marginLeft: 6 }}>
                  {executing.speedMBps.toFixed(1)} MB/s
                </strong>
              ) : null}
            </span>
          </div>
          <div className="disk-summary-kv">
            <span className="disk-summary-kv-label">在跑进度</span>
            <span className="disk-summary-kv-value">
              {executing.diskCount > 0 ? (
                <>
                  <strong>{executing.completedItems.toLocaleString()}</strong> / {executing.assignedItems.toLocaleString()} 条
                  <span style={{ color: '#1677ff', marginLeft: 4 }}>({executing.pct}%)</span>
                </>
              ) : (
                <span style={{ color: 'var(--text-secondary)' }}>当前无执行中盘</span>
              )}
            </span>
          </div>
          <div className="disk-summary-kv">
            <span className="disk-summary-kv-label">已写 / 分配</span>
            <span className="disk-summary-kv-value">
              {executing.diskCount > 0 ? (
                <>
                  <strong><BytesText bytes={executing.writtenBytes} /></strong>
                  <span style={{ color: 'var(--text-secondary)' }}> / <BytesText bytes={executing.assignedBytes} /></span>
                </>
              ) : (
                <span style={{ color: 'var(--text-secondary)' }}>--</span>
              )}
            </span>
          </div>
          <Progress
            percent={executing.diskCount > 0 ? executing.pct : 0}
            size="small"
            showInfo={false}
            status={executing.diskCount > 0 ? 'active' : 'normal'}
            style={{ margin: 0 }}
          />
          <div className="disk-summary-card-foot">
            <span className="disk-summary-foot-ellipsis">
              剩余空间 {renderSpaceValue('正在下载盘空间合计', executing)}
            </span>
            <span className="disk-summary-foot-right">
              {executing.maxEtaSeconds > 0 ? (
                <>
                  剩 <DurationText seconds={executing.maxEtaSeconds} />
                  {execFinishClock ? ` (${execFinishClock})` : ''}
                </>
              ) : (
                'ETA --'
              )}
            </span>
          </div>
        </div>

        {/* 列 3：全批合计（已完结盘 + 正在下载盘 + 待分配 = 批次总计） */}
        <div className="disk-summary-card">
          <div className="disk-summary-card-head">
            <Tag style={{ marginInlineEnd: 0 }}>全批合计</Tag>
            <span className="disk-summary-count">共 {all.diskCount} 块</span>
          </div>
          <div className="disk-summary-kv">
            <span className="disk-summary-kv-label">总进度</span>
            <span className="disk-summary-kv-value">
              <strong>{totalDoneCombined.toLocaleString()}</strong> / {summary.runTotalItems.toLocaleString()} 条
              <span style={{ color: 'var(--text-secondary)', marginLeft: 4 }}>({totalPct}%)</span>
            </span>
          </div>
          <div className="disk-summary-kv">
            <span className="disk-summary-kv-label">已写 / 总预估</span>
            <Tooltip
              title={`已写 ${formatBytes(all.writtenBytes)} / 批次总预估 ${formatBytes(summary.runExpectedBytes)}（已分配 ${formatBytes(all.assignedBytes)}${summary.unassignedBytes > 0 ? ` + 待分配 ${formatBytes(summary.unassignedBytes)}` : ''}）`}
            >
              <span className="disk-summary-kv-value" style={{ cursor: 'help' }}>
                <strong><BytesText bytes={all.writtenBytes} /></strong>
                <span style={{ color: 'var(--text-secondary)' }}> / <BytesText bytes={summary.runExpectedBytes} /></span>
              </span>
            </Tooltip>
          </div>
          <Progress
            percent={totalPct}
            size="small"
            showInfo={false}
            status={executing.diskCount > 0 && !allDone ? 'active' : 'normal'}
            style={{ margin: 0 }}
          />
          <div className="disk-summary-card-foot">
            <span className="disk-summary-foot-ellipsis">
              在线剩余 {renderSpaceValue('全部在线盘空间合计', all)}
            </span>
            <span
              className="disk-summary-foot-right"
              style={{ color: summary.unassignedItems > 0 ? '#d46b08' : undefined }}
            >
              {summary.unassignedItems > 0 ? (
                <>待分配 {summary.unassignedItems.toLocaleString()} 条</>
              ) : summary.runSkippedEmptyItems > 0 ? (
                <>含空跳过 {summary.runSkippedEmptyItems.toLocaleString()}</>
              ) : (
                '全部分配'
              )}
            </span>
          </div>
        </div>
      </div>
    </section>
  );
});

/** 表格视图底部固定合计行（放入 <Table.Summary fixed>，仅重渲染 tfoot 不触发整表 diff） */
export const DiskSummaryTableRows: React.FC<DiskSummaryProps> = React.memo(({
  runId,
  runStatus,
  runSummary,
  disks,
  fallbackUnassignedItems,
  fallbackUnassignedBytes,
}) => {
  const liveRun = useTelemetryStore((s) => (runId ? s.runById[runId] ?? null : null));
  const summary = React.useMemo(
    () =>
      computeDiskMonitorSummary(
        runStatus,
        runSummary,
        disks,
        fallbackUnassignedItems,
        fallbackUnassignedBytes,
        liveRun,
      ),
    [runStatus, runSummary, disks, fallbackUnassignedItems, fallbackUnassignedBytes, liveRun],
  );

  if (disks.length === 0 && summary.unassignedItems === 0) {
    return null;
  }

  const { all, settled, executing, doneCount, reconcile } = summary;
  const totalUniqueTaskGroups = React.useMemo(() => {
    const s = new Set<string>();
    for (const d of disks) {
      for (const g of d.task_groups ?? []) {
        if (g.task_group) s.add(g.task_group);
      }
    }
    return s.size;
  }, [disks]);

  const renderSpaceCell = (title: string, b: DiskSummaryBucket) => {
    if (b.spaceDiskCount === 0) {
      return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>;
    }
    return (
      <Tooltip title={buildSpaceTooltip(title, b)}>
        <span
          className="tabular-nums"
          style={{
            fontSize: 12,
            fontWeight: 600,
            color: b.hasLowSpaceWarn || b.spaceUsedPct >= 92 ? '#d46b08' : undefined,
            cursor: 'help',
          }}
        >
          剩 <BytesText bytes={b.freeBytes} />
          {b.totalBytes > 0 ? (
            <span style={{ fontSize: 11, fontWeight: 400, color: 'var(--text-secondary)', marginLeft: 3 }}>
              ({b.spaceUsedPct}%)
            </span>
          ) : null}
        </span>
      </Tooltip>
    );
  };

  const renderEtaCell = (b: DiskSummaryBucket, isExecRow: boolean) => {
    if (b.diskCount === 0) {
      return <span style={{ color: 'var(--text-secondary)', fontSize: 12 }}>--</span>;
    }
    if (b.maxEtaSeconds > 0) {
      const clock = formatFinishClockTime(b.maxEtaSeconds);
      return (
        <span className="tabular-nums" style={{ fontSize: 12 }}>
          <DurationText seconds={b.maxEtaSeconds} />
          {clock ? (
            <span style={{ fontSize: 11, color: 'var(--text-secondary)', marginLeft: 4 }}>({clock})</span>
          ) : null}
        </span>
      );
    }
    if (!isExecRow && b.assignedItems > 0 && b.completedItems >= b.assignedItems) {
      return <span style={{ color: '#52c41a', fontSize: 12, fontWeight: 500 }}>已完成</span>;
    }
    return <span style={{ color: 'var(--text-secondary)', fontSize: 12 }}>--</span>;
  };

  const totalDoneCombined = summary.runCompletedItems + summary.runSkippedEmptyItems;
  const totalPct =
    summary.runTotalItems > 0 ? Math.min(100, Math.round((totalDoneCombined / summary.runTotalItems) * 100)) : 0;
  const allDone = summary.runTotalItems > 0 && totalDoneCombined >= summary.runTotalItems;

  return (
    <>
      {settled.diskCount > 0 ? (
        <Table.Summary.Row className="disk-table-summary-row">
          <Table.Summary.Cell index={0}>
            <Space size={6} wrap={false}>
              <strong>已完结盘</strong>
              <Tag color="success" style={{ marginInlineEnd: 0 }}>{settled.diskCount} 块</Tag>
            </Space>
          </Table.Summary.Cell>
          <Table.Summary.Cell index={1}>
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              已完成 {doneCount} 块
            </span>
          </Table.Summary.Cell>
          <Table.Summary.Cell index={2}>
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>0.0 MB/s</span>
          </Table.Summary.Cell>
          <Table.Summary.Cell index={3}>
            <Tooltip
              title={`已完结/历史盘：${settled.completedItems.toLocaleString()}/${settled.assignedItems.toLocaleString()} 条，已写 ${formatBytes(settled.writtenBytes)} / 分配预估 ${formatBytes(settled.assignedBytes)}`}
            >
              <div className="tabular-nums" style={{ cursor: 'help' }}>
                <Progress percent={settled.pct} size="small" status="normal" style={{ marginBottom: 0 }} />
                <div style={{ fontSize: 11, color: 'var(--text-secondary)', whiteSpace: 'nowrap' }}>
                  <strong>{settled.completedItems}</strong>/{settled.assignedItems} 条 · 已写{' '}
                  <strong><BytesText bytes={settled.writtenBytes} /></strong> / 分配 <BytesText bytes={settled.assignedBytes} />
                </div>
              </div>
            </Tooltip>
          </Table.Summary.Cell>
          <Table.Summary.Cell index={4}>{renderEtaCell(settled, false)}</Table.Summary.Cell>
          <Table.Summary.Cell index={5}>
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          </Table.Summary.Cell>
          <Table.Summary.Cell index={6}>{renderSpaceCell('已完结盘在线空间合计', settled)}</Table.Summary.Cell>
          <Table.Summary.Cell index={7}>
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          </Table.Summary.Cell>
          <Table.Summary.Cell index={8} />
        </Table.Summary.Row>
      ) : null}

      <Table.Summary.Row className="disk-table-summary-row disk-table-summary-row-active">
        <Table.Summary.Cell index={0}>
          <Space size={6} wrap={false}>
            <strong>正在下载</strong>
            <Tag color={executing.diskCount > 0 ? 'processing' : 'default'} style={{ marginInlineEnd: 0 }}>
              {executing.diskCount} 块
            </Tag>
          </Space>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={1}>
          {executing.oversubscribedBytes > 0 ? (
            <Tooltip title="部分在跑盘的待下预估超出其物理剩余空间，可点顶部「加盘 / 整理超配」整理">
              <Tag color="warning" style={{ marginInlineEnd: 0, cursor: 'help' }}>
                超配约 <BytesText bytes={executing.oversubscribedBytes} />
              </Tag>
            </Tooltip>
          ) : (
            <span style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              {executing.diskCount > 0 ? '活跃写入' : '无执行中盘'}
            </span>
          )}
        </Table.Summary.Cell>
        <Table.Summary.Cell index={2}>
          {executing.diskCount > 0 ? (
            <span className="tabular-nums" style={{ whiteSpace: 'nowrap' }}>
              <strong style={{ color: '#1677ff' }}>{executing.speedMBps.toFixed(1)}</strong>{' '}
              <span style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
                MB/s · {executing.activeFiles}路
              </span>
            </span>
          ) : (
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          )}
        </Table.Summary.Cell>
        <Table.Summary.Cell index={3}>
          {executing.diskCount > 0 ? (
            <Tooltip
              title={`正在下载盘：${executing.completedItems.toLocaleString()}/${executing.assignedItems.toLocaleString()} 条，已写 ${formatBytes(executing.writtenBytes)} / 分配预估 ${formatBytes(executing.assignedBytes)}`}
            >
              <div className="tabular-nums" style={{ cursor: 'help' }}>
                <Progress percent={executing.pct} size="small" status="active" style={{ marginBottom: 0 }} />
                <div style={{ fontSize: 11, color: 'var(--text-secondary)', whiteSpace: 'nowrap' }}>
                  <strong>{executing.completedItems}</strong>/{executing.assignedItems} 条 · 已写{' '}
                  <strong><BytesText bytes={executing.writtenBytes} /></strong> / 分配 <BytesText bytes={executing.assignedBytes} />
                </div>
              </div>
            </Tooltip>
          ) : (
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          )}
        </Table.Summary.Cell>
        <Table.Summary.Cell index={4}>{renderEtaCell(executing, true)}</Table.Summary.Cell>
        <Table.Summary.Cell index={5}>
          {executing.ioDiskCount > 0 ? (
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              写 <strong>{executing.ioWriteMBps.toFixed(1)}</strong> MB/s
            </span>
          ) : (
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          )}
        </Table.Summary.Cell>
        <Table.Summary.Cell index={6}>{renderSpaceCell('正在下载盘空间合计', executing)}</Table.Summary.Cell>
        <Table.Summary.Cell index={7}>
          <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={8} />
      </Table.Summary.Row>

      <Table.Summary.Row className="disk-table-summary-row disk-table-summary-row-active">
        <Table.Summary.Cell index={0}>
          <Space size={6} wrap={false}>
            <strong>全批合计</strong>
            <Tag style={{ marginInlineEnd: 0 }}>共 {all.diskCount} 块</Tag>
          </Space>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={1}>
          <span
            className="tabular-nums"
            style={{
              fontSize: 11,
              color: summary.unassignedItems > 0 ? '#d46b08' : 'var(--text-secondary)',
            }}
          >
            {summary.unassignedItems > 0
              ? `待分配 ${summary.unassignedItems} 条`
              : `执行 ${executing.diskCount} · 完成 ${doneCount}`}
          </span>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={2}>
          <span className="tabular-nums" style={{ whiteSpace: 'nowrap' }}>
            <strong style={{ color: all.speedMBps > 0.05 ? '#1677ff' : 'var(--text-secondary)' }}>
              {all.speedMBps.toFixed(1)}
            </strong>{' '}
            <span style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              MB/s · {all.activeFiles}路
            </span>
          </span>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={3}>
          <Tooltip
            title={`全批已落盘 ${totalDoneCombined.toLocaleString()}/${summary.runTotalItems.toLocaleString()} 条，全部已写 ${formatBytes(all.writtenBytes)} / 清单预估总大小 ${formatBytes(summary.runExpectedBytes)}${summary.unassignedItems > 0 ? `（含待分配 ${summary.unassignedItems.toLocaleString()} 条 / ${formatBytes(summary.unassignedBytes)}）` : ''}`}
          >
            <div className="tabular-nums" style={{ cursor: 'help' }}>
              <Progress
                percent={totalPct}
                size="small"
                status={executing.diskCount > 0 && !allDone ? 'active' : 'normal'}
                style={{ marginBottom: 0 }}
              />
              <div style={{ fontSize: 11, color: 'var(--text-secondary)', whiteSpace: 'nowrap' }}>
                <strong>{totalDoneCombined}</strong>/{summary.runTotalItems} 条 · 已写{' '}
                <strong><BytesText bytes={all.writtenBytes} /></strong> / 预估{' '}
                <strong><BytesText bytes={summary.runExpectedBytes} /></strong>
              </div>
            </div>
          </Tooltip>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={4}>{renderEtaCell(all, false)}</Table.Summary.Cell>
        <Table.Summary.Cell index={5}>
          {all.ioDiskCount > 0 ? (
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              写 <strong>{all.ioWriteMBps.toFixed(1)}</strong> MB/s
            </span>
          ) : (
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          )}
        </Table.Summary.Cell>
        <Table.Summary.Cell index={6}>{renderSpaceCell('全部在线盘空间合计', all)}</Table.Summary.Cell>
        <Table.Summary.Cell index={7}>
          <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
            {totalUniqueTaskGroups > 0 ? `共 ${totalUniqueTaskGroups} 组` : '--'}
          </span>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={8}>
          <ReconcileBadge reconcile={reconcile} />
        </Table.Summary.Cell>
      </Table.Summary.Row>
    </>
  );
});
