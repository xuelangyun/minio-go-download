import React from 'react';
import { Button, Progress, Space, Table, Tag, Tooltip } from 'antd';
import {
  PauseCircleOutlined,
  PlayCircleOutlined,
  ReloadOutlined,
  SwapOutlined,
} from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { DownloadRunDisk, DownloadRunSummary } from '../../types/download';
import { BytesText, formatBytes } from '../../components/BytesText';
import { DurationText, formatFinishClockTime } from '../../components/DurationText';
import { StatusTag } from '../../components/StatusTag';
import { analyzeDiskIO } from '../../components/diskIOStatus';
import { resolveDiskBadgeDisplay } from './diskDisplayState';
import { DiskSummaryTableRows } from './DiskSummary';
import { DiskTaskGroupsCell } from './DiskTaskGroupsCell';

/** 多盘紧凑表格视图属性 */
export interface DiskStatusTableProps {
  /** 批次 ID */
  runId: string;
  /** 当前批次状态 */
  runStatus: string;
  /** 批次持久化摘要（供底部合计与总大小对账使用） */
  runSummary: DownloadRunSummary;
  /** 批次绑定磁盘快照 */
  disks: DownloadRunDisk[];
  /** 详情接口独立返回的待分配条数 */
  fallbackUnassignedItems: number;
  /** 详情接口独立返回的待分配预估字节 */
  fallbackUnassignedBytes: number;
  /** 强制切盘回调 */
  onForceFailover: (diskUuid: string) => void;
  /** 重插盘立即恢复上线回调 */
  onRetryOnline: (diskUuid: string) => void;
  /** 暂停该盘下载 */
  onPauseDisk: (diskUuid: string) => Promise<void>;
  /** 恢复该盘下载 */
  onResumeDisk: (diskUuid: string) => Promise<void>;
  /** 打开移出该盘弹窗 */
  onRemoveDisk: (diskUuid: string, diskLabel: string) => void;
  /** 打开核对弹窗定位到该指定磁盘 */
  onVerifyDisk?: (diskUuid: string) => void;
}

interface DiskCellProps {
  runId: string;
  runStatus: string;
  disk: DownloadRunDisk;
}

/** 磁盘标识列：仅订阅离散标量，正常下载中 0 重渲染 */
const DiskIdentityCell: React.FC<DiskCellProps> = React.memo(({ runId, runStatus, disk }) => {
  const key = `${runId}::${disk.disk_uuid}`;
  const isLive = useTelemetryStore(
    (s) => (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(s.diskByKey[key]),
  );
  const label = useTelemetryStore((s) => s.diskByKey[key]?.label ?? disk.label);
  const mountPoint = useTelemetryStore((s) => s.diskByKey[key]?.mount_point ?? disk.mount_point);
  const state = useTelemetryStore((s) => s.diskByKey[key]?.runtime_state ?? disk.runtime_state);
  const mediaType = useTelemetryStore((s) => s.diskByKey[key]?.media_type ?? '');
  const serialActive = useTelemetryStore((s) => Boolean(s.diskByKey[key]?.serial_write_active));
  const badgeInfo = resolveDiskBadgeDisplay(runStatus, state, isLive, disk);

  return (
    <div
      style={{
        display: 'flex',
        flexDirection: 'column',
        gap: 2,
        width: '100%',
        maxWidth: 214,
        overflow: 'hidden',
      }}
    >
      <div style={{ display: 'flex', alignItems: 'center', gap: 4, minWidth: 0, overflow: 'hidden' }}>
        <Tooltip title={`${label}${mountPoint ? ` (${badgeInfo.isStaleMount ? `历史 ${mountPoint}` : mountPoint})` : ''}`}>
          <span
            style={{
              fontWeight: 600,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              minWidth: 0,
              flex: '1 1 auto',
            }}
          >
            {label}
          </span>
        </Tooltip>
        {mediaType === 'HDD' ? (
          <Tag
            color="gold"
            style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px', flexShrink: 0 }}
          >
            HDD
          </Tag>
        ) : mediaType === 'SSD' ? (
          <Tag
            color="cyan"
            style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px', flexShrink: 0 }}
          >
            SSD
          </Tag>
        ) : null}
        {serialActive ? (
          <Tag
            color="purple"
            style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px', flexShrink: 0 }}
          >
            串行
          </Tag>
        ) : null}
      </div>
      {mountPoint ? (
        <Tooltip
          title={
            badgeInfo.isStaleMount
              ? `历史挂载点：${mountPoint}（${badgeInfo.tooltip || '原盘当前不在位'}）`
              : mountPoint
          }
        >
          <span
            style={{
              fontSize: 11,
              color: 'var(--text-secondary)',
              opacity: badgeInfo.isStaleMount ? 0.72 : 1,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              display: 'block',
            }}
          >
            {badgeInfo.isStaleMount ? `历史 ${mountPoint}` : mountPoint}
          </span>
        </Tooltip>
      ) : null}
    </div>
  );
});

/** 状态列：仅订阅状态与重连倒计时标量，正常在线时 0 重渲染 */
const DiskStateCell: React.FC<DiskCellProps> = React.memo(({ runId, runStatus, disk }) => {
  const key = `${runId}::${disk.disk_uuid}`;
  const isLive = useTelemetryStore(
    (s) => (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(s.diskByKey[key]),
  );
  const state = useTelemetryStore((s) => s.diskByKey[key]?.runtime_state ?? disk.runtime_state);
  const lastError = useTelemetryStore((s) => s.diskByKey[key]?.last_error ?? '');
  const remainSec = useTelemetryStore((s) => s.diskByKey[key]?.reconnect_remain_sec ?? 0);
  const badgeInfo = resolveDiskBadgeDisplay(runStatus, state, isLive, disk, lastError);

  return (
    <Space size={4}>
      <Tooltip title={badgeInfo.tooltip}>
        <span>
          {badgeInfo.customLabel ? (
            <Tag color={badgeInfo.customColor} style={{ marginInlineEnd: 0 }}>
              {badgeInfo.customLabel}
            </Tag>
          ) : (
            <StatusTag status={state} />
          )}
        </span>
      </Tooltip>
      {isLive && state === 'WAITING_RECONNECT' && remainSec >= 0 ? (
        <span className="tabular-nums" style={{ fontSize: 11, color: '#d46b08' }}>
          {remainSec}s
        </span>
      ) : null}
    </Space>
  );
});

/** 速率与并发路数列 */
const DiskSpeedCell: React.FC<DiskCellProps> = React.memo(({ runId, runStatus, disk }) => {
  const key = `${runId}::${disk.disk_uuid}`;
  const live = useTelemetryStore((s) => s.diskByKey[key]);
  const speed = live?.speed_mbps ?? 0;
  const activeFiles = live?.active_files ?? 0;
  const state = live?.runtime_state ?? disk.runtime_state;
  const isLive = (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(live);

  return (
    <span className="tabular-nums" style={{ whiteSpace: 'nowrap' }}>
      <strong style={{ color: !isLive || state === 'PAUSED' ? 'var(--text-secondary)' : '#1677ff' }}>
        {speed.toFixed(1)}
      </strong>{' '}
      <span style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
        MB/s · {activeFiles}路
      </span>
    </span>
  );
});

/** 下载进度与已写字节列 */
const DiskProgressCell: React.FC<DiskCellProps> = React.memo(({ runId, runStatus, disk }) => {
  const key = `${runId}::${disk.disk_uuid}`;
  const live = useTelemetryStore((s) => s.diskByKey[key]);
  const state = live?.runtime_state ?? disk.runtime_state;
  const assigned = live?.assigned_items ?? disk.assigned_items;
  const completed = live?.completed_items ?? disk.completed_items;
  const written = live?.written_bytes ?? disk.written_bytes;
  const pct = assigned > 0 ? Math.min(100, Math.round((completed / assigned) * 100)) : 0;
  const isLive = (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(live);
  const isDone = assigned > 0 && completed >= assigned && (!isLive || (live?.eta_seconds ?? -1) === 0);
  const status = isDone
    ? 'success'
    : state === 'OFFLINE'
      ? 'exception'
      : state === 'ONLINE' && isLive
        ? 'active'
        : 'normal';

  return (
    <div className="tabular-nums">
      <Progress percent={pct} size="small" status={status} style={{ marginBottom: 0 }} />
      <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
        {completed}/{assigned} 条 · <BytesText bytes={written} />
      </div>
    </div>
  );
});

/** 预计剩余时间列 */
const DiskEtaCell: React.FC<DiskCellProps> = React.memo(({ runId, runStatus, disk }) => {
  const key = `${runId}::${disk.disk_uuid}`;
  const live = useTelemetryStore((s) => s.diskByKey[key]);
  const state = live?.runtime_state ?? disk.runtime_state;
  const assigned = live?.assigned_items ?? disk.assigned_items;
  const completed = live?.completed_items ?? disk.completed_items;
  const eta = live?.eta_seconds ?? -1;
  const isLive = (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(live);
  const isDone = assigned > 0 && completed >= assigned && (!isLive || eta === 0);

  if (isDone) {
    return <span style={{ color: '#52c41a', fontSize: 12, fontWeight: 500 }}>已完成</span>;
  }
  if (isLive && state === 'ONLINE' && eta > 0) {
    const clock = formatFinishClockTime(eta);
    return (
      <span className="tabular-nums" style={{ fontSize: 12 }}>
        <DurationText seconds={eta} />
        {clock ? (
          <span style={{ fontSize: 11, color: 'var(--text-secondary)', marginLeft: 4 }}>({clock})</span>
        ) : null}
      </span>
    );
  }
  return <span style={{ color: 'var(--text-secondary)', fontSize: 12 }}>--</span>;
});

/** 物理 IO 与缓冲水位列 */
const DiskIoCell: React.FC<{ runId: string; disk: DownloadRunDisk }> = React.memo(({ runId, disk }) => {
  const key = `${runId}::${disk.disk_uuid}`;
  const live = useTelemetryStore((s) => s.diskByKey[key]);
  const io = live?.io;
  const mediaType = live?.media_type ?? '';
  const bench = live?.benchmark_speed_mbps ?? 0;
  const serialActive = Boolean(live?.serial_write_active);
  const bufUsed = live?.buffer_used_bytes ?? 0;
  const bufCap = live?.buffer_cap_bytes ?? 0;
  const bufPct = bufCap > 0 ? Math.min(100, Math.round((bufUsed / bufCap) * 100)) : 0;

  if (!io?.supported && !(serialActive && bufCap > 0)) {
    return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>;
  }
  const ioAnalysis = analyzeDiskIO(io, mediaType, bench);
  return (
    <Space size={6} className="tabular-nums" style={{ fontSize: 11 }}>
      {io?.supported ? (
        <Tooltip
          title={`设备 ${io.device_name} · 写 ${io.write_mbps.toFixed(1)} · 读 ${io.read_mbps.toFixed(1)} MB/s · 延迟 ${io.write_await_ms.toFixed(1)} ms · Q${io.in_flight} · ${ioAnalysis.tooltip}`}
        >
          <span style={{ cursor: 'help' }}>
            <strong style={{ color: ioAnalysis.color }}>{io.util_pct.toFixed(0)}%</strong>{' '}
            <span style={{ color: ioAnalysis.highLatency ? '#fa541c' : 'var(--text-secondary)' }}>
              {io.write_await_ms.toFixed(1)}ms
            </span>
          </span>
        </Tooltip>
      ) : null}
      {serialActive && bufCap > 0 ? (
        <Tooltip title={`缓冲 ${formatBytes(bufUsed)} / ${formatBytes(bufCap)}`}>
          <span style={{ color: bufPct >= 85 ? '#722ed1' : 'var(--text-secondary)', cursor: 'help' }}>
            缓{bufPct}%
          </span>
        </Tooltip>
      ) : null}
    </Space>
  );
});

/** 空间水位列 */
const DiskSpaceCell: React.FC<{ runId: string; disk: DownloadRunDisk }> = React.memo(({ runId, disk }) => {
  const key = `${runId}::${disk.disk_uuid}`;
  const free = useTelemetryStore((s) => s.diskByKey[key]?.free_bytes ?? 0);
  const total = useTelemetryStore((s) => s.diskByKey[key]?.total_bytes ?? 0);
  const reserve = useTelemetryStore((s) => s.diskByKey[key]?.reserve_bytes ?? 0);

  if (free <= 0) {
    return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>;
  }
  const usedPct = total > 0 ? Math.min(100, Math.round(((total - free) / total) * 100)) : 0;
  const lowWarn = reserve > 0 && free < reserve * 2;
  return (
    <Tooltip
      title={`剩余 ${formatBytes(free)}${total > 0 ? ` / 总计 ${formatBytes(total)}` : ''} · 预留 ${formatBytes(reserve)}`}
    >
      <span
        className="tabular-nums"
        style={{ fontSize: 12, color: lowWarn || usedPct >= 92 ? '#d46b08' : undefined, cursor: 'help' }}
      >
        剩 <BytesText bytes={free} />
        {total > 0 ? (
          <span style={{ fontSize: 11, color: 'var(--text-secondary)', marginLeft: 3 }}>({usedPct}%)</span>
        ) : null}
      </span>
    </Tooltip>
  );
});

interface DiskActionsCellProps {
  runId: string;
  runStatus: string;
  canRemoveFromRun: boolean;
  disk: DownloadRunDisk;
  onForceFailover: (diskUuid: string) => void;
  onRetryOnline: (diskUuid: string) => void;
  onPauseDisk: (diskUuid: string) => Promise<void>;
  onResumeDisk: (diskUuid: string) => Promise<void>;
  onRemoveDisk: (diskUuid: string, diskLabel: string) => void;
  onVerifyDisk?: (diskUuid: string) => void;
}

/** 操作列：仅订阅离散控制状态标量，独立管理单盘 loading，避免触发整表或 columns 重建 */
const DiskActionsCell: React.FC<DiskActionsCellProps> = React.memo(({
  runId,
  runStatus,
  canRemoveFromRun,
  disk,
  onForceFailover,
  onRetryOnline,
  onPauseDisk,
  onResumeDisk,
  onRemoveDisk,
  onVerifyDisk,
}) => {
  const [busy, setBusy] = React.useState(false);
  const key = `${runId}::${disk.disk_uuid}`;
  const isLive = useTelemetryStore(
    (s) => (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(s.diskByKey[key]),
  );
  const label = useTelemetryStore((s) => s.diskByKey[key]?.label ?? disk.label);
  const state = useTelemetryStore((s) => s.diskByKey[key]?.runtime_state ?? disk.runtime_state);
  const isDone = useTelemetryStore((s) => {
    const live = s.diskByKey[key];
    const assigned = live?.assigned_items ?? disk.assigned_items;
    const completed = live?.completed_items ?? disk.completed_items;
    const liveActive = (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(live);
    return assigned > 0 && completed >= assigned && (!liveActive || (live?.eta_seconds ?? -1) === 0);
  });

  const handleToggle = async (pause: boolean) => {
    setBusy(true);
    try {
      if (pause) {
        await onPauseDisk(disk.disk_uuid);
      } else {
        await onResumeDisk(disk.disk_uuid);
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <Space size={4}>
      {isLive && state === 'ONLINE' && !isDone ? (
        <Button
          size="small"
          icon={<PauseCircleOutlined />}
          loading={busy}
          onClick={() => void handleToggle(true)}
        >
          暂停
        </Button>
      ) : null}
      {isLive && state === 'PAUSED' ? (
        <Button
          size="small"
          type="primary"
          icon={<PlayCircleOutlined />}
          loading={busy}
          onClick={() => void handleToggle(false)}
        >
          恢复
        </Button>
      ) : null}
      {isLive && state === 'WAITING_RECONNECT' ? (
        <Button
          size="small"
          danger
          icon={<SwapOutlined />}
          onClick={() => onForceFailover(disk.disk_uuid)}
        >
          切盘
        </Button>
      ) : null}
      {isLive && state === 'OFFLINE' ? (
        <Button
          size="small"
          icon={<ReloadOutlined />}
          onClick={() => onRetryOnline(disk.disk_uuid)}
        >
          探测
        </Button>
      ) : null}
      {onVerifyDisk ? (
        <Button size="small" onClick={() => onVerifyDisk(disk.disk_uuid)}>
          核对
        </Button>
      ) : null}
      {canRemoveFromRun ? (
        <Button
          size="small"
          danger
          icon={<SwapOutlined />}
          onClick={() => onRemoveDisk(disk.disk_uuid, label)}
        >
          移出
        </Button>
      ) : null}
    </Space>
  );
});

/** 多盘紧凑表格监控视图（固定 columns + 单元格细粒度订阅，500ms 遥测期间 Table 本体 0 重渲染） */
export const DiskStatusTable: React.FC<DiskStatusTableProps> = React.memo(({
  runId,
  runStatus,
  runSummary,
  disks,
  fallbackUnassignedItems,
  fallbackUnassignedBytes,
  onForceFailover,
  onRetryOnline,
  onPauseDisk,
  onResumeDisk,
  onRemoveDisk,
  onVerifyDisk,
}) => {
  const canRemoveFromRun =
    runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK' || runStatus === 'PAUSED';

  const columns = React.useMemo<ColumnsType<DownloadRunDisk>>(
    () => [
      {
        title: '磁盘 / 挂载点',
        key: 'disk',
        width: 230,
        render: (_, rd) => <DiskIdentityCell runId={runId} runStatus={runStatus} disk={rd} />,
      },
      {
        title: '状态',
        key: 'state',
        width: 142,
        render: (_, rd) => <DiskStateCell runId={runId} runStatus={runStatus} disk={rd} />,
      },
      {
        title: '速率 / 并发',
        key: 'speed',
        width: 135,
        render: (_, rd) => <DiskSpeedCell runId={runId} runStatus={runStatus} disk={rd} />,
      },
      {
        title: '下载进度 / 已写',
        key: 'progress',
        width: 230,
        render: (_, rd) => <DiskProgressCell runId={runId} runStatus={runStatus} disk={rd} />,
      },
      {
        title: '预计剩余',
        key: 'eta',
        width: 125,
        render: (_, rd) => <DiskEtaCell runId={runId} runStatus={runStatus} disk={rd} />,
      },
      {
        title: '物理 IO / 缓冲',
        key: 'io',
        width: 185,
        render: (_, rd) => <DiskIoCell runId={runId} disk={rd} />,
      },
      {
        title: '空间水位',
        key: 'space',
        width: 130,
        render: (_, rd) => <DiskSpaceCell runId={runId} disk={rd} />,
      },
      {
        title: '包含任务',
        key: 'task_groups',
        width: 196,
        render: (_, rd) => (
          <DiskTaskGroupsCell mode="table" diskLabel={rd.label} groups={rd.task_groups} />
        ),
      },
      {
        title: '操作',
        key: 'actions',
        width: 175,
        fixed: 'right',
        render: (_, rd) => (
          <DiskActionsCell
            runId={runId}
            runStatus={runStatus}
            canRemoveFromRun={canRemoveFromRun}
            disk={rd}
            onForceFailover={onForceFailover}
            onRetryOnline={onRetryOnline}
            onPauseDisk={onPauseDisk}
            onResumeDisk={onResumeDisk}
            onRemoveDisk={onRemoveDisk}
            onVerifyDisk={onVerifyDisk}
          />
        ),
      },
    ],
    [
      runId,
      runStatus,
      canRemoveFromRun,
      onForceFailover,
      onRetryOnline,
      onPauseDisk,
      onResumeDisk,
      onRemoveDisk,
      onVerifyDisk,
    ],
  );

  const renderSummary = React.useCallback(
    () => (
      <Table.Summary>
        <DiskSummaryTableRows
          runId={runId}
          runStatus={runStatus}
          runSummary={runSummary}
          disks={disks}
          fallbackUnassignedItems={fallbackUnassignedItems}
          fallbackUnassignedBytes={fallbackUnassignedBytes}
        />
      </Table.Summary>
    ),
    [runId, runStatus, runSummary, disks, fallbackUnassignedItems, fallbackUnassignedBytes],
  );

  return (
    <Table
      size="small"
      rowKey="disk_uuid"
      columns={columns}
      dataSource={disks}
      pagination={false}
      scroll={{ x: 1556 }}
      summary={disks.length > 0 ? renderSummary : undefined}
    />
  );
});
