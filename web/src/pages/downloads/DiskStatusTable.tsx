import React from 'react';
import { Button, Progress, Space, Table, Tag, Tooltip, Typography } from 'antd';
import {
  PauseCircleOutlined,
  PlayCircleOutlined,
  ReloadOutlined,
  SwapOutlined,
} from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { DownloadRunDisk } from '../../types/download';
import type { DiskTelemetry } from '../../types/telemetry';
import { BytesText, formatBytes } from '../../components/BytesText';
import { DurationText, formatFinishClockTime } from '../../components/DurationText';
import { StatusTag } from '../../components/StatusTag';
import { analyzeDiskIO } from '../../components/diskIOStatus';

/** 多盘紧凑表格视图属性 */
export interface DiskStatusTableProps {
  /** 批次 ID */
  runId: string;
  /** 当前批次状态 */
  runStatus: string;
  /** 批次绑定磁盘快照 */
  disks: DownloadRunDisk[];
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
}

const EMPTY_LIVE_DISKS: DiskTelemetry[] = [];

/** 多盘紧凑表格监控视图（每盘一行横向对比速率/进度/IO/延迟/空间/ETA，隔离 500ms SSE 渲染） */
export const DiskStatusTable: React.FC<DiskStatusTableProps> = React.memo(({
  runId,
  runStatus,
  disks,
  onForceFailover,
  onRetryOnline,
  onPauseDisk,
  onResumeDisk,
  onRemoveDisk,
}) => {
  const [togglingUuid, setTogglingUuid] = React.useState('');
  const liveDisks = useTelemetryStore((s) => s.runById[runId]?.disks ?? EMPTY_LIVE_DISKS);

  const liveByUuid = React.useMemo(() => {
    const m: Record<string, DiskTelemetry> = {};
    for (const d of liveDisks) {
      m[d.disk_uuid] = d;
    }
    return m;
  }, [liveDisks]);

  const canRemoveFromRun =
    runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK' || runStatus === 'PAUSED';

  const handleToggle = async (uuid: string, pause: boolean) => {
    setTogglingUuid(uuid);
    try {
      if (pause) {
        await onPauseDisk(uuid);
      } else {
        await onResumeDisk(uuid);
      }
    } finally {
      setTogglingUuid('');
    }
  };

  const columns: ColumnsType<DownloadRunDisk> = [
    {
      title: '磁盘 / 挂载点',
      key: 'disk',
      width: 220,
      render: (_, rd) => {
        const live = liveByUuid[rd.disk_uuid];
        const label = live?.label ?? rd.label;
        const mountPoint = live?.mount_point ?? rd.mount_point;
        const mediaType = live?.media_type ?? '';
        const serialActive = Boolean(live?.serial_write_active);
        return (
          <Space size={4} wrap={false} style={{ maxWidth: 210 }}>
            <Tooltip title={`${label} (${mountPoint})`}>
              <strong style={{ whiteSpace: 'nowrap' }}>{label}</strong>
            </Tooltip>
            {mediaType === 'HDD' ? (
              <Tag color="gold" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px' }}>
                HDD
              </Tag>
            ) : mediaType === 'SSD' ? (
              <Tag color="cyan" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px' }}>
                SSD
              </Tag>
            ) : null}
            {serialActive ? (
              <Tag color="purple" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px' }}>
                串行
              </Tag>
            ) : null}
            <Typography.Text type="secondary" ellipsis style={{ fontSize: 11, maxWidth: 96 }} title={mountPoint}>
              {mountPoint}
            </Typography.Text>
          </Space>
        );
      },
    },
    {
      title: '状态',
      key: 'state',
      width: 110,
      render: (_, rd) => {
        const live = liveByUuid[rd.disk_uuid];
        const state = live?.runtime_state ?? rd.runtime_state;
        const lastError = live?.last_error ?? '';
        const remainSec = live?.reconnect_remain_sec ?? 0;
        return (
          <Space size={4}>
            <Tooltip title={lastError || undefined}>
              <span>
                <StatusTag status={state} />
              </span>
            </Tooltip>
            {state === 'WAITING_RECONNECT' && remainSec >= 0 ? (
              <span className="tabular-nums" style={{ fontSize: 11, color: '#d46b08' }}>
                {remainSec}s
              </span>
            ) : null}
          </Space>
        );
      },
    },
    {
      title: '速率 / 并发',
      key: 'speed',
      width: 135,
      render: (_, rd) => {
        const live = liveByUuid[rd.disk_uuid];
        const speed = live?.speed_mbps ?? 0;
        const activeFiles = live?.active_files ?? 0;
        const state = live?.runtime_state ?? rd.runtime_state;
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
      },
    },
    {
      title: '下载进度 / 已写',
      key: 'progress',
      width: 230,
      render: (_, rd) => {
        const live = liveByUuid[rd.disk_uuid];
        const state = live?.runtime_state ?? rd.runtime_state;
        const assigned = live?.assigned_items ?? rd.assigned_items;
        const completed = live?.completed_items ?? rd.completed_items;
        const written = live?.written_bytes ?? rd.written_bytes;
        const pct = assigned > 0 ? Math.min(100, Math.round((completed / assigned) * 100)) : 0;
        const isLive = (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(live);
        const isDone = assigned > 0 && completed >= assigned && (!isLive || (live?.eta_seconds ?? -1) === 0);
        const status =
          state === 'OFFLINE' ? 'exception' : state === 'ONLINE' && isLive && !isDone ? 'active' : 'normal';
        return (
          <div className="tabular-nums">
            <Progress percent={pct} size="small" status={status} style={{ marginBottom: 0 }} />
            <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              {completed}/{assigned} 条 · <BytesText bytes={written} />
            </div>
          </div>
        );
      },
    },
    {
      title: '预计剩余',
      key: 'eta',
      width: 125,
      render: (_, rd) => {
        const live = liveByUuid[rd.disk_uuid];
        const state = live?.runtime_state ?? rd.runtime_state;
        const assigned = live?.assigned_items ?? rd.assigned_items;
        const completed = live?.completed_items ?? rd.completed_items;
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
      },
    },
    {
      title: '物理 IO / 缓冲',
      key: 'io',
      width: 185,
      render: (_, rd) => {
        const live = liveByUuid[rd.disk_uuid];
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
      },
    },
    {
      title: '空间水位',
      key: 'space',
      width: 130,
      render: (_, rd) => {
        const live = liveByUuid[rd.disk_uuid];
        const free = live?.free_bytes ?? 0;
        const total = live?.total_bytes ?? 0;
        const reserve = live?.reserve_bytes ?? 0;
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
      },
    },
    {
      title: '操作',
      key: 'actions',
      width: 175,
      fixed: 'right',
      render: (_, rd) => {
        const live = liveByUuid[rd.disk_uuid];
        const label = live?.label ?? rd.label;
        const state = live?.runtime_state ?? rd.runtime_state;
        const assigned = live?.assigned_items ?? rd.assigned_items;
        const completed = live?.completed_items ?? rd.completed_items;
        const isLive = (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(live);
        const isDone = assigned > 0 && completed >= assigned && (!isLive || (live?.eta_seconds ?? -1) === 0);
        const busy = togglingUuid === rd.disk_uuid;
        return (
          <Space size={4}>
            {isLive && state === 'ONLINE' && !isDone ? (
              <Button
                size="small"
                icon={<PauseCircleOutlined />}
                loading={busy}
                onClick={() => void handleToggle(rd.disk_uuid, true)}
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
                onClick={() => void handleToggle(rd.disk_uuid, false)}
              >
                恢复
              </Button>
            ) : null}
            {isLive && state === 'WAITING_RECONNECT' ? (
              <Button
                size="small"
                danger
                icon={<SwapOutlined />}
                onClick={() => onForceFailover(rd.disk_uuid)}
              >
                切盘
              </Button>
            ) : null}
            {isLive && state === 'OFFLINE' ? (
              <Button
                size="small"
                icon={<ReloadOutlined />}
                onClick={() => onRetryOnline(rd.disk_uuid)}
              >
                探测
              </Button>
            ) : null}
            {canRemoveFromRun ? (
              <Button
                size="small"
                danger
                icon={<SwapOutlined />}
                onClick={() => onRemoveDisk(rd.disk_uuid, label)}
              >
                移出
              </Button>
            ) : null}
          </Space>
        );
      },
    },
  ];

  return (
    <Table
      size="small"
      rowKey="disk_uuid"
      columns={columns}
      dataSource={disks}
      pagination={false}
      scroll={{ x: 1180 }}
    />
  );
});
