import React from 'react';
import { Button, Card, Progress, Space, Tag, Typography } from 'antd';
import { ReloadOutlined, SwapOutlined } from '@ant-design/icons';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { DownloadRunDisk } from '../../types/download';
import { BytesText } from '../../components/BytesText';
import { StatusTag } from '../../components/StatusTag';

/** 单盘状态卡片属性 */
export interface DiskStatusCardProps {
  /** 批次 ID */
  runId: string;
  /** 静态持久化快照（实时遥测未到达时回退展示） */
  fallbackDisk: DownloadRunDisk;
  /** 强制切盘回调 */
  onForceFailover: (diskUuid: string) => void;
  /** 重插盘立即恢复上线回调 */
  onRetryOnline: (diskUuid: string) => void;
}

/** 细粒度订阅单盘 SSE 状态的独立监控卡片，避免 500ms 帧引发整页重渲染 */
export const DiskStatusCard: React.FC<DiskStatusCardProps> = ({
  runId,
  fallbackDisk,
  onForceFailover,
  onRetryOnline,
}) => {
  const key = `${runId}::${fallbackDisk.disk_uuid}`;
  const live = useTelemetryStore((s) => s.diskByKey[key]);

  const label = live?.label ?? fallbackDisk.label;
  const mountPoint = live?.mount_point ?? fallbackDisk.mount_point;
  const state = live?.runtime_state ?? fallbackDisk.runtime_state;
  const speed = live?.speed_mbps ?? 0;
  const assigned = live?.assigned_items ?? fallbackDisk.assigned_items;
  const completed = live?.completed_items ?? fallbackDisk.completed_items;
  const writtenBytes = live?.written_bytes ?? fallbackDisk.written_bytes;
  const freeBytes = live?.free_bytes ?? 0;
  const reserveBytes = live?.reserve_bytes ?? 0;
  const activeFiles = live?.active_files ?? 0;
  const remainSec = live?.reconnect_remain_sec ?? 0;
  const lastError = live?.last_error ?? '';

  const pct = assigned > 0 ? Math.min(100, Math.round((completed / assigned) * 100)) : 0;
  const lowFreeWarn = freeBytes > 0 && reserveBytes > 0 && freeBytes < reserveBytes * 2;

  return (
    <Card
      size="small"
      title={
        <Space size={6}>
          <span>{label}</span>
          <Tag>{mountPoint}</Tag>
        </Space>
      }
      extra={<StatusTag status={state} />}
      style={{
        borderColor:
          state === 'WAITING_RECONNECT'
            ? '#faad14'
            : state === 'OFFLINE'
              ? '#ff4d4f'
              : undefined,
      }}
    >
      <Space direction="vertical" size={6} style={{ width: '100%' }}>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline' }}>
          <span className="tabular-nums" style={{ fontSize: 22, fontWeight: 700, color: '#1677ff' }}>
            {speed.toFixed(1)} <span style={{ fontSize: 12, fontWeight: 400 }}>MB/s</span>
          </span>
          <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--text-secondary)' }}>
            并发流：{activeFiles} 路
          </span>
        </div>

        <Progress percent={pct} size="small" status={state === 'OFFLINE' ? 'exception' : 'active'} />

        <div style={{ display: 'flex', justifyContent: 'space-between', fontSize: 12 }} className="tabular-nums">
          <span>
            进度：{completed} / {assigned} 条
          </span>
          <span>
            已写：<BytesText bytes={writtenBytes} />
          </span>
        </div>

        {freeBytes > 0 ? (
          <div style={{ fontSize: 12, color: lowFreeWarn ? '#fa8c16' : 'var(--text-secondary)' }} className="tabular-nums">
            实时剩余：<BytesText bytes={freeBytes} />（安全预留 <BytesText bytes={reserveBytes} />）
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
