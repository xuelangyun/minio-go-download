import React from 'react';
import { Progress, Space, Table, Tag, Tooltip } from 'antd';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { DownloadRunDisk } from '../../types/download';
import type { DiskTelemetry } from '../../types/telemetry';
import { BytesText, formatBytes } from '../../components/BytesText';
import { DurationText, formatFinishClockTime } from '../../components/DurationText';

const EMPTY_LIVE_DISKS: DiskTelemetry[] = [];

/** 单组磁盘聚合指标（用于「含已完成」与「正在执行」两行合计） */
export interface DiskSummaryBucket {
  /** 磁盘数量 */
  diskCount: number;
  /** 合计分配条数 */
  assignedItems: number;
  /** 合计已完成条数 */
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
}

export interface DiskMonitorSummary {
  /** 全部绑定盘（含已完成 / 已满 / 暂停 / 离线历史盘） */
  all: DiskSummaryBucket;
  /** 正在执行中的活跃在线盘（ONLINE 且仍有未完成任务） */
  executing: DiskSummaryBucket;
  /** 已完成盘数量 */
  doneCount: number;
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

/** 汇总当前批次全部绑定盘（含已完成）与正在执行盘的下载进度、已写字节与空间水位 */
export function computeDiskMonitorSummary(
  runStatus: string,
  disks: DownloadRunDisk[],
  liveDisks: DiskTelemetry[],
): DiskMonitorSummary {
  const liveByUuid: Record<string, DiskTelemetry> = {};
  for (const d of liveDisks) {
    liveByUuid[d.disk_uuid] = d;
  }

  const all = createEmptyBucket();
  const executing = createEmptyBucket();
  const seenAllMounts = new Set<string>();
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

  for (const rd of disks) {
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
    }
  }

  return {
    all: finalizeBucket(all),
    executing: finalizeBucket(executing),
    doneCount,
  };
}

function buildSpaceTooltip(label: string, b: DiskSummaryBucket): string {
  const scopeText =
    b.spaceDiskCount < b.diskCount
      ? `已统计 ${b.spaceDiskCount}/${b.diskCount} 块在线盘空间`
      : `共 ${b.spaceDiskCount} 块盘`;
  const totalPart = b.totalBytes > 0 ? ` / 合计总计 ${formatBytes(b.totalBytes)} (已用 ${b.spaceUsedPct}%)` : '';
  return `${label}（${scopeText}）：合计剩余 ${formatBytes(b.freeBytes)}${totalPart} · 合计预留 ${formatBytes(b.reserveBytes)}`;
}

export interface DiskSummaryProps {
  /** 批次 ID */
  runId: string;
  /** 批次状态 */
  runStatus: string;
  /** 批次绑定磁盘快照 */
  disks: DownloadRunDisk[];
}

/** 卡片视图顶部双行紧凑合计条（独立订阅 500ms SSE，零穿透 DownloadsPage 顶层重渲染） */
export const DiskSummaryBar: React.FC<DiskSummaryProps> = React.memo(({ runId, runStatus, disks }) => {
  const liveDisks = useTelemetryStore((s) => (runId ? s.runById[runId]?.disks ?? EMPTY_LIVE_DISKS : EMPTY_LIVE_DISKS));
  const { all, executing } = React.useMemo(
    () => computeDiskMonitorSummary(runStatus, disks, liveDisks),
    [runStatus, disks, liveDisks],
  );

  if (disks.length === 0) {
    return null;
  }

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
            <span style={{ color: 'var(--text-secondary)' }}>
              {' '}/ <BytesText bytes={b.totalBytes} /> ({b.spaceUsedPct}%)
            </span>
          ) : null}
        </span>
      </Tooltip>
    );
  };

  const execFinishClock = executing.maxEtaSeconds > 0 ? formatFinishClockTime(executing.maxEtaSeconds) : '';

  return (
    <div className="disk-summary-bar tabular-nums" aria-label="目标磁盘监控合计">
      <div className="disk-summary-row">
        <div className="disk-summary-label">
          <Tag style={{ marginInlineEnd: 0 }}>合计 · 含已完成</Tag>
          <span className="disk-summary-count">{all.diskCount} 块</span>
        </div>
        <div className="disk-summary-item">
          <span className="disk-summary-key">下载进度 / 已写</span>
          <span>
            <strong>{all.completedItems.toLocaleString()}</strong> / {all.assignedItems.toLocaleString()} 条 ({all.pct}%) ·
            已写 <strong><BytesText bytes={all.writtenBytes} /></strong>
          </span>
        </div>
        <div className="disk-summary-item">
          <span className="disk-summary-key">空间水位</span>
          {renderSpaceValue('含已完成盘空间合计', all)}
        </div>
        <div className="disk-summary-item">
          <span className="disk-summary-key">总速率</span>
          <span>
            <strong style={{ color: all.speedMBps > 0.05 ? '#1677ff' : 'var(--text-secondary)' }}>
              {all.speedMBps.toFixed(1)} MB/s
            </strong>
            <span style={{ color: 'var(--text-secondary)' }}> · {all.activeFiles}路</span>
          </span>
        </div>
      </div>

      <div className="disk-summary-row disk-summary-row-active">
        <div className="disk-summary-label">
          <Tag color={executing.diskCount > 0 ? 'processing' : 'default'} style={{ marginInlineEnd: 0 }}>
            合计 · 正在执行
          </Tag>
          <span className="disk-summary-count">{executing.diskCount} 块</span>
        </div>
        <div className="disk-summary-item">
          <span className="disk-summary-key">下载进度 / 已写</span>
          {executing.diskCount > 0 ? (
            <span>
              <strong>{executing.completedItems.toLocaleString()}</strong> /{' '}
              {executing.assignedItems.toLocaleString()} 条 ({executing.pct}%) · 已写{' '}
              <strong><BytesText bytes={executing.writtenBytes} /></strong>
            </span>
          ) : (
            <span style={{ color: 'var(--text-secondary)' }}>当前无执行中磁盘</span>
          )}
        </div>
        <div className="disk-summary-item">
          <span className="disk-summary-key">空间水位</span>
          {renderSpaceValue('正在执行盘空间合计', executing)}
        </div>
        <div className="disk-summary-item">
          <span className="disk-summary-key">执行速率 / ETA</span>
          {executing.diskCount > 0 ? (
            <span>
              <strong style={{ color: '#1677ff' }}>{executing.speedMBps.toFixed(1)} MB/s</strong>
              <span style={{ color: 'var(--text-secondary)' }}>
                {' '}· {executing.activeFiles}路
                {executing.maxEtaSeconds > 0 ? (
                  <>
                    {' '}· 剩 <DurationText seconds={executing.maxEtaSeconds} />
                    {execFinishClock ? ` (${execFinishClock})` : ''}
                  </>
                ) : null}
              </span>
            </span>
          ) : (
            <span style={{ color: 'var(--text-secondary)' }}>--</span>
          )}
        </div>
      </div>
    </div>
  );
});

/** 表格视图底部双行固定合计（放入 <Table.Summary fixed>，仅重渲染 tfoot 不触发整表 diff） */
export const DiskSummaryTableRows: React.FC<DiskSummaryProps> = React.memo(({ runId, runStatus, disks }) => {
  const liveDisks = useTelemetryStore((s) => (runId ? s.runById[runId]?.disks ?? EMPTY_LIVE_DISKS : EMPTY_LIVE_DISKS));
  const { all, executing, doneCount } = React.useMemo(
    () => computeDiskMonitorSummary(runStatus, disks, liveDisks),
    [runStatus, disks, liveDisks],
  );

  if (disks.length === 0) {
    return null;
  }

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

  const allDone = all.assignedItems > 0 && all.completedItems >= all.assignedItems;

  return (
    <>
      <Table.Summary.Row className="disk-table-summary-row">
        <Table.Summary.Cell index={0}>
          <Space size={6}>
            <strong>合计（含已完成）</strong>
            <Tag style={{ marginInlineEnd: 0 }}>{all.diskCount} 块</Tag>
          </Space>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={1}>
          <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
            执行 {executing.diskCount} · 完成 {doneCount}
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
          <div className="tabular-nums">
            <Progress
              percent={all.pct}
              size="small"
              status={executing.diskCount > 0 && !allDone ? 'active' : 'normal'}
              style={{ marginBottom: 0 }}
            />
            <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              <strong>{all.completedItems}</strong>/{all.assignedItems} 条 ·{' '}
              <strong><BytesText bytes={all.writtenBytes} /></strong>
            </div>
          </div>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={4}>{renderEtaCell(all, false)}</Table.Summary.Cell>
        <Table.Summary.Cell index={5}>
          {all.ioDiskCount > 0 ? (
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              物理写 <strong>{all.ioWriteMBps.toFixed(1)}</strong> MB/s
            </span>
          ) : (
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          )}
        </Table.Summary.Cell>
        <Table.Summary.Cell index={6}>{renderSpaceCell('含已完成盘空间合计', all)}</Table.Summary.Cell>
        <Table.Summary.Cell index={7} />
      </Table.Summary.Row>

      <Table.Summary.Row className="disk-table-summary-row disk-table-summary-row-active">
        <Table.Summary.Cell index={0}>
          <Space size={6}>
            <strong>合计（正在执行）</strong>
            <Tag color={executing.diskCount > 0 ? 'processing' : 'default'} style={{ marginInlineEnd: 0 }}>
              {executing.diskCount} 块
            </Tag>
          </Space>
        </Table.Summary.Cell>
        <Table.Summary.Cell index={1}>
          <span style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
            {executing.diskCount > 0 ? '仅活跃写入盘' : '无执行中磁盘'}
          </span>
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
            <div className="tabular-nums">
              <Progress percent={executing.pct} size="small" status="active" style={{ marginBottom: 0 }} />
              <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
                <strong>{executing.completedItems}</strong>/{executing.assignedItems} 条 ·{' '}
                <strong><BytesText bytes={executing.writtenBytes} /></strong>
              </div>
            </div>
          ) : (
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          )}
        </Table.Summary.Cell>
        <Table.Summary.Cell index={4}>{renderEtaCell(executing, true)}</Table.Summary.Cell>
        <Table.Summary.Cell index={5}>
          {executing.ioDiskCount > 0 ? (
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              物理写 <strong>{executing.ioWriteMBps.toFixed(1)}</strong> MB/s
            </span>
          ) : (
            <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
          )}
        </Table.Summary.Cell>
        <Table.Summary.Cell index={6}>{renderSpaceCell('正在执行盘空间合计', executing)}</Table.Summary.Cell>
        <Table.Summary.Cell index={7} />
      </Table.Summary.Row>
    </>
  );
});
