import React from 'react';
import { Button, Card, Progress, Space, Tag, Tooltip, Typography } from 'antd';
import {
  PauseCircleOutlined,
  PlayCircleOutlined,
  ReloadOutlined,
  SwapOutlined,
} from '@ant-design/icons';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { DownloadRunDisk } from '../../types/download';
import { BytesText } from '../../components/BytesText';
import { StatusTag } from '../../components/StatusTag';

/** 单盘状态卡片属性 */
export interface DiskStatusCardProps {
  /** 批次 ID */
  runId: string;
  /** 当前批次状态（仅 RUNNING / PAUSED_WAIT_DISK 时允许单盘暂停或恢复） */
  runStatus: string;
  /** 静态持久化快照（实时遥测未到达时回退展示） */
  fallbackDisk: DownloadRunDisk;
  /** 强制切盘回调 */
  onForceFailover: (diskUuid: string) => void;
  /** 重插盘立即恢复上线回调 */
  onRetryOnline: (diskUuid: string) => void;
  /** 暂停该盘下载（保留队列，不影响其他盘） */
  onPauseDisk: (diskUuid: string) => Promise<void>;
  /** 恢复该盘继续下载 */
  onResumeDisk: (diskUuid: string) => Promise<void>;
}

/** 细粒度订阅单盘 SSE 状态的独立监控卡片，避免 500ms 帧引发整页重渲染 */
export const DiskStatusCard: React.FC<DiskStatusCardProps> = ({
  runId,
  runStatus,
  fallbackDisk,
  onForceFailover,
  onRetryOnline,
  onPauseDisk,
  onResumeDisk,
}) => {
  const [toggling, setToggling] = React.useState(false);
  const key = `${runId}::${fallbackDisk.disk_uuid}`;
  const live = useTelemetryStore((s) => s.diskByKey[key]);

  const label = live?.label ?? fallbackDisk.label;
  const mountPoint = live?.mount_point ?? fallbackDisk.mount_point;
  const mediaType = live?.media_type ?? '';
  const state = live?.runtime_state ?? fallbackDisk.runtime_state;
  const speed = live?.speed_mbps ?? 0;
  const assigned = live?.assigned_items ?? fallbackDisk.assigned_items;
  const completed = live?.completed_items ?? fallbackDisk.completed_items;
  const writtenBytes = live?.written_bytes ?? fallbackDisk.written_bytes;
  const freeBytes = live?.free_bytes ?? 0;
  const reserveBytes = live?.reserve_bytes ?? 0;
  const activeFiles = live?.active_files ?? 0;
  const serialWriteActive = Boolean(live?.serial_write_active);
  const bufferUsedBytes = live?.buffer_used_bytes ?? 0;
  const bufferCapBytes = live?.buffer_cap_bytes ?? 0;
  const bufferPct =
    bufferCapBytes > 0 ? Math.min(100, Math.round((bufferUsedBytes / bufferCapBytes) * 100)) : 0;
  const remainSec = live?.reconnect_remain_sec ?? 0;
  const lastError = live?.last_error ?? '';

  const pct = assigned > 0 ? Math.min(100, Math.round((completed / assigned) * 100)) : 0;
  const lowFreeWarn = freeBytes > 0 && reserveBytes > 0 && freeBytes < reserveBytes * 2;
  const isRunActive = runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK';
  const progressStatus =
    state === 'OFFLINE' ? 'exception' : state === 'ONLINE' && isRunActive ? 'active' : 'normal';

  const handleTogglePause = async (pause: boolean) => {
    setToggling(true);
    try {
      if (pause) {
        await onPauseDisk(fallbackDisk.disk_uuid);
      } else {
        await onResumeDisk(fallbackDisk.disk_uuid);
      }
    } finally {
      setToggling(false);
    }
  };

  return (
    <Card
      size="small"
      title={
        <Space size={6} wrap>
          <span>{label}</span>
          {mediaType === 'HDD' ? (
            <Tag color="gold" style={{ marginInlineEnd: 0 }}>HDD</Tag>
          ) : mediaType === 'SSD' ? (
            <Tag color="cyan" style={{ marginInlineEnd: 0 }}>SSD</Tag>
          ) : null}
          {serialWriteActive ? (
            <Tooltip title="已启用大内存有界缓冲 + 单盘串行顺序写，减少机械盘随机寻道">
              <Tag color="purple" style={{ marginInlineEnd: 0 }}>串行缓冲</Tag>
            </Tooltip>
          ) : null}
          <Tag style={{ marginInlineEnd: 0 }}>{mountPoint}</Tag>
        </Space>
      }
      extra={
        <Space size={6}>
          <StatusTag status={state} />
          {isRunActive && state === 'ONLINE' ? (
            <Tooltip title="仅暂停此盘下载（中止在途 .staging 并保留队列，不影响其他盘继续工作）">
              <Button
                size="small"
                icon={<PauseCircleOutlined />}
                loading={toggling}
                onClick={() => void handleTogglePause(true)}
              >
                暂停
              </Button>
            </Tooltip>
          ) : null}
          {isRunActive && state === 'PAUSED' ? (
            <Tooltip title="立即恢复此盘继续下载队列">
              <Button
                size="small"
                type="primary"
                icon={<PlayCircleOutlined />}
                loading={toggling}
                onClick={() => void handleTogglePause(false)}
              >
                恢复工作
              </Button>
            </Tooltip>
          ) : null}
        </Space>
      }
      style={{
        borderColor:
          state === 'WAITING_RECONNECT'
            ? '#faad14'
            : state === 'OFFLINE'
              ? '#ff4d4f'
              : state === 'PAUSED'
                ? 'var(--border-strong)'
                : undefined,
      }}
    >
      <Space direction="vertical" size={6} style={{ width: '100%' }}>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline' }}>
          <span
            className="tabular-nums"
            style={{
              fontSize: 22,
              fontWeight: 700,
              color: state === 'PAUSED' ? 'var(--text-secondary)' : '#1677ff',
            }}
          >
            {speed.toFixed(1)} <span style={{ fontSize: 12, fontWeight: 400 }}>MB/s</span>
          </span>
          <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--text-secondary)' }}>
            活跃流：{activeFiles} 路
          </span>
        </div>

        <Progress percent={pct} size="small" status={progressStatus} />

        <div style={{ display: 'flex', justifyContent: 'space-between', fontSize: 12 }} className="tabular-nums">
          <span>
            进度：{completed} / {assigned} 条
          </span>
          <span>
            已写：<BytesText bytes={writtenBytes} />
          </span>
        </div>

        {serialWriteActive && bufferCapBytes > 0 ? (
          <div style={{ marginTop: 2 }}>
            <div
              style={{ display: 'flex', justifyContent: 'space-between', fontSize: 11, color: 'var(--text-secondary)' }}
              className="tabular-nums"
            >
              <span>
                内存缓冲水位：<BytesText bytes={bufferUsedBytes} /> / <BytesText bytes={bufferCapBytes} /> ({bufferPct}%)
              </span>
              <span>
                {bufferPct >= 85 ? '盘写满载' : bufferPct <= 20 && activeFiles > 0 ? '上游拉取偏慢' : '缓冲平衡'}
              </span>
            </div>
            <Progress
              percent={bufferPct}
              size="small"
              showInfo={false}
              strokeColor={bufferPct >= 85 ? '#722ed1' : '#1677ff'}
            />
          </div>
        ) : null}

        {freeBytes > 0 ? (
          <div style={{ fontSize: 12, color: lowFreeWarn ? '#fa8c16' : 'var(--text-secondary)' }} className="tabular-nums">
            实时剩余：<BytesText bytes={freeBytes} />（安全预留 <BytesText bytes={reserveBytes} />）
          </div>
        ) : null}

        {state === 'PAUSED' ? (
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginTop: 4 }}>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              已手动暂停，待下队列已保留（其他盘不受影响）
            </Typography.Text>
          </div>
        ) : null}

        {state === 'WAITING_RECONNECT' ? (
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginTop: 4 }}>
            <Typography.Text type="warning" style={{ fontSize: 12 }}>
              {remainSec < 0 ? '无限等待原盘重连' : `重连倒计时：${remainSec}s`}
            </Typography.Text>
            <Button
              size="small"
              danger
              icon={<SwapOutlined />}
              onClick={() => onForceFailover(fallbackDisk.disk_uuid)}
            >
              立即切盘
            </Button>
          </div>
        ) : null}

        {state === 'OFFLINE' ? (
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginTop: 4 }}>
            <Typography.Text type="danger" ellipsis style={{ fontSize: 12, maxWidth: 160 }} title={lastError}>
              {lastError || '磁盘已离线'}
            </Typography.Text>
            <Button
              size="small"
              icon={<ReloadOutlined />}
              onClick={() => onRetryOnline(fallbackDisk.disk_uuid)}
            >
              探测恢复上线
            </Button>
          </div>
        ) : null}
      </Space>
    </Card>
  );
};
