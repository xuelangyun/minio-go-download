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
  const totalBytes = live?.total_bytes ?? 0;
  const freeBytes = live?.free_bytes ?? 0;
  const reserveBytes = live?.reserve_bytes ?? 0;
  const activeFiles = live?.active_files ?? 0;
  const serialWriteActive = Boolean(live?.serial_write_active);
  const serialPendingJobs = live?.serial_pending_jobs ?? 0;
  const bufferUsedBytes = live?.buffer_used_bytes ?? 0;
  const bufferCapBytes = live?.buffer_cap_bytes ?? 0;
  const bufferPct =
    bufferCapBytes > 0 ? Math.min(100, Math.round((bufferUsedBytes / bufferCapBytes) * 100)) : 0;
  const io = live?.io;
  const remainSec = live?.reconnect_remain_sec ?? 0;
  const lastError = live?.last_error ?? '';

  const pct = assigned > 0 ? Math.min(100, Math.round((completed / assigned) * 100)) : 0;
  const spaceUsedPct =
    totalBytes > 0 ? Math.min(100, Math.round(((totalBytes - freeBytes) / totalBytes) * 100)) : 0;
  const lowFreeWarn = freeBytes > 0 && reserveBytes > 0 && freeBytes < reserveBytes * 2;
  const isRunActive = runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK';
  const progressStatus =
    state === 'OFFLINE' ? 'exception' : state === 'ONLINE' && isRunActive ? 'active' : 'normal';

  // 中文磁盘 IO 繁忙度判读
  const ioUtil = io?.supported ? io.util_pct : 0;
  const ioStatusText = !io?.supported
    ? ''
    : ioUtil >= 90
      ? '磁头满载'
      : ioUtil >= 50
        ? '正常忙碌'
        : ioUtil >= 5
          ? 'IO 充裕'
          : '空闲';
  const ioUtilColor = ioUtil >= 90 ? '#fa541c' : ioUtil >= 50 ? '#1677ff' : '#52c41a';
  const ioHighLatency = Boolean(io?.supported && io.write_await_ms >= 80);

  // 中文内存缓冲水位判读
  const bufferStatusText =
    bufferPct >= 85
      ? '盘写满载（缓冲高位，磁盘已达物理上限）'
      : bufferPct <= 20 && activeFiles > 0
        ? '上游偏慢（缓冲低位，可适当提高并发）'
        : bufferUsedBytes === 0 && activeFiles === 0
          ? '缓冲空闲'
          : '缓冲平衡（拉取与落盘匹配良好）';

  // 综合中文运行状态一句话说明
  const statusExplain = React.useMemo(() => {
    if (state === 'PAUSED') return '已手动暂停写入，待下队列保留在本地，不影响其他盘。';
    if (state === 'WAITING_RECONNECT') return '检测到磁盘异常掉线，正在等待原盘重新接入。';
    if (state === 'OFFLINE') return lastError ? `磁盘离线：${lastError}` : '磁盘已离线，未完成任务已等待切盘或重连恢复。';
    if (state === 'FULL') return '剩余空间触及安全预留水位，已停止写入以防写爆磁盘。';
    if (!isRunActive) return '批次未在运行中，当前展示最近一次持久化快照。';
    if (io?.supported && io.write_await_ms >= 100) {
      return `写延迟偏高 (${io.write_await_ms.toFixed(0)} ms)，可能存在磁头寻道竞争或叠瓦盘缓外降速。`;
    }
    if (serialWriteActive && bufferPct >= 85) {
      return '目标盘已达物理写入上限，内存缓冲高位自动反压上游，无需再加并发。';
    }
    if (serialWriteActive && bufferPct <= 20 && activeFiles > 0) {
      return '缓冲水位偏低且磁盘未吃饱，瓶颈偏上游网络/MinIO 读端，可适当提高并发。';
    }
    if (io?.supported && io.util_pct >= 90) {
      return `物理盘 ${io.device_name} IO 繁忙度 ${io.util_pct.toFixed(0)}%，正在满载顺序写入。`;
    }
    if (activeFiles > 0 || speed > 0.1) {
      return mediaType === 'HDD' ? '机械盘正在稳定顺序落盘中。' : '磁盘正在正常高速写入中。';
    }
    return '在线待命，等待任务调度或已完成本盘队列。';
  }, [state, lastError, isRunActive, io, serialWriteActive, bufferPct, activeFiles, speed, mediaType]);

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
            <Tooltip title="Linux 自动识别为机械硬盘 (HDD)，建议配合串行缓冲模式减少寻道">
              <Tag color="gold" style={{ marginInlineEnd: 0 }}>机械盘</Tag>
            </Tooltip>
          ) : mediaType === 'SSD' ? (
            <Tooltip title="Linux 自动识别为固态硬盘 (SSD)">
              <Tag color="cyan" style={{ marginInlineEnd: 0 }}>固态盘</Tag>
            </Tooltip>
          ) : null}
          {serialWriteActive ? (
            <Tooltip title="已启用大内存有界缓冲 + 单盘单协程顺序写，消灭机械盘随机寻道">
              <Tag color="purple" style={{ marginInlineEnd: 0 }}>大内存串行写</Tag>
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
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', gap: 8 }}>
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
            活跃拉取：{activeFiles} 路
            {serialWriteActive ? ` · 待落盘 ${serialPendingJobs} 块` : ''}
          </span>
        </div>

        <div
          style={{
            fontSize: 12,
            padding: '4px 8px',
            borderRadius: 4,
            background: 'var(--surface-muted)',
            color: ioHighLatency || lowFreeWarn ? '#d46b08' : 'var(--text-secondary)',
          }}
        >
          状态说明：{statusExplain}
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

        {io?.supported ? (
          <div
            style={{
              padding: '6px 8px',
              borderRadius: 6,
              border: '1px solid var(--border-subtle)',
              background: 'var(--surface-muted)',
            }}
          >
            <div
              style={{ display: 'flex', justifyContent: 'space-between', fontSize: 11, color: 'var(--text-secondary)' }}
              className="tabular-nums"
            >
              <span>
                物理盘 IO（{io.device_name}）：繁忙度 <strong>{io.util_pct.toFixed(1)}%</strong>
              </span>
              <span style={{ color: ioUtilColor, fontWeight: 600 }}>{ioStatusText}</span>
            </div>
            <Progress
              percent={Math.round(io.util_pct)}
              size="small"
              showInfo={false}
              strokeColor={ioUtilColor}
            />
            <div
              style={{
                display: 'flex',
                justifyContent: 'space-between',
                flexWrap: 'wrap',
                gap: 4,
                fontSize: 11,
                color: 'var(--text-secondary)',
                marginTop: 2,
              }}
              className="tabular-nums"
            >
              <span>
                物理写 {io.write_mbps.toFixed(1)} MB/s · 读 {io.read_mbps.toFixed(1)} MB/s
              </span>
              <span style={{ color: ioHighLatency ? '#fa541c' : undefined }}>
                写延迟 {io.write_await_ms.toFixed(1)} ms · 队列 {io.in_flight}
              </span>
            </div>
          </div>
        ) : null}

        {serialWriteActive && bufferCapBytes > 0 ? (
          <div style={{ marginTop: 2 }}>
            <div
              style={{ display: 'flex', justifyContent: 'space-between', fontSize: 11, color: 'var(--text-secondary)', gap: 6 }}
              className="tabular-nums"
            >
              <span>
                内存缓冲水位：<BytesText bytes={bufferUsedBytes} /> / <BytesText bytes={bufferCapBytes} /> ({bufferPct}%)
              </span>
              <span style={{ color: bufferPct >= 85 ? '#722ed1' : undefined }}>{bufferStatusText}</span>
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
          <div>
            <div
              style={{
                display: 'flex',
                justifyContent: 'space-between',
                fontSize: 11,
                color: lowFreeWarn ? '#fa8c16' : 'var(--text-secondary)',
              }}
              className="tabular-nums"
            >
              <span>
                空间水位：剩余 <BytesText bytes={freeBytes} />
                {totalBytes > 0 ? (
                  <>
                    {' '}
                    / 总 <BytesText bytes={totalBytes} /> ({spaceUsedPct}%)
                  </>
                ) : null}
              </span>
              <span>
                {lowFreeWarn ? '接近安全预留水位' : <>预留 <BytesText bytes={reserveBytes} /></>}
              </span>
            </div>
            {totalBytes > 0 ? (
              <Progress
                percent={spaceUsedPct}
                size="small"
                showInfo={false}
                strokeColor={lowFreeWarn || spaceUsedPct >= 92 ? '#fa8c16' : '#52c41a'}
              />
            ) : null}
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
