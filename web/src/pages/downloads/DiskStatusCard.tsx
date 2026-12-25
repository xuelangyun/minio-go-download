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
import { BytesText, formatBytes } from '../../components/BytesText';
import { DurationText, formatFinishClockTime } from '../../components/DurationText';
import { StatusTag } from '../../components/StatusTag';
import { analyzeDiskIO } from '../../components/diskIOStatus';

/** 单盘状态卡片属性 */
export interface DiskStatusCardProps {
  /** 批次 ID */
  runId: string;
  /** 当前批次状态（仅 RUNNING / PAUSED_WAIT_DISK 且有实时遥测时允许单盘暂停或恢复） */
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
  /** 打开移出该盘并改派确认弹窗（支持可选删除本批次已完成数据） */
  onRemoveDisk: (diskUuid: string, diskLabel: string) => void;
}

/** 细粒度订阅单盘 SSE 状态的紧凑监控卡片（React.memo 隔离无关重渲染，适配大屏 4 列单排展示） */
export const DiskStatusCard: React.FC<DiskStatusCardProps> = React.memo(({
  runId,
  runStatus,
  fallbackDisk,
  onForceFailover,
  onRetryOnline,
  onPauseDisk,
  onResumeDisk,
  onRemoveDisk,
}) => {
  const [toggling, setToggling] = React.useState(false);
  const key = `${runId}::${fallbackDisk.disk_uuid}`;
  const live = useTelemetryStore((s) => s.diskByKey[key]);

  const label = live?.label ?? fallbackDisk.label;
  const mountPoint = live?.mount_point ?? fallbackDisk.mount_point;
  const mediaType = live?.media_type ?? '';
  const benchmarkSpeed = live?.benchmark_speed_mbps ?? 0;
  const state = live?.runtime_state ?? fallbackDisk.runtime_state;
  const speed = live?.speed_mbps ?? 0;
  const assigned = live?.assigned_items ?? fallbackDisk.assigned_items;
  const completed = live?.completed_items ?? fallbackDisk.completed_items;
  const writtenBytes = live?.written_bytes ?? fallbackDisk.written_bytes;
  const etaSeconds = live?.eta_seconds ?? -1;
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

  // 仅当批次状态为活跃且后端 SSE 已上报该盘实时遥测（确认在 activeRuns 运行中）时，才启用单盘运行态操作按钮
  const isRunActive = (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(live);
  const canRemoveFromRun =
    runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK' || runStatus === 'PAUSED';
  const isDiskDone = assigned > 0 && completed >= assigned && (!isRunActive || etaSeconds === 0);
  const isInactiveHistoryOnly =
    state === 'OFFLINE' && assigned > 0 && completed >= assigned && activeFiles === 0;
  const isCompactFinished = (isDiskDone || isInactiveHistoryOnly) && state !== 'WAITING_RECONNECT';

  const showETA = isRunActive && state === 'ONLINE' && etaSeconds > 0;
  const finishClock = showETA ? formatFinishClockTime(etaSeconds) : '';
  const progressStatus =
    state === 'OFFLINE' ? 'exception' : state === 'ONLINE' && isRunActive && !isDiskDone ? 'active' : 'normal';

  const ioAnalysis = analyzeDiskIO(io, mediaType, benchmarkSpeed);
  const ioHighLatency = ioAnalysis.highLatency;

  const bufferStatus =
    bufferPct >= 85
      ? ioAnalysis.congested
        ? { label: '反压', tip: '缓冲高位，受硬盘盒/总线排队限制导致反压' }
        : { label: '满载', tip: '缓冲高位，磁盘已达物理上限，无需再加并发' }
      : bufferPct <= 20 && activeFiles > 0
        ? { label: '偏低', tip: '缓冲低位，瓶颈偏上游读端，可适当提高并发' }
        : { label: '平衡', tip: '上游拉取与磁盘落盘匹配良好' };

  // 仅在异常、暂停、掉盘、满盘、拥堵、高延迟、低空间或批次未运行时显示状态提示条，正常写入不占行
  const abnormalAlert = React.useMemo((): { text: string; warn: boolean } | null => {
    if (state === 'PAUSED') return { text: '已暂停此盘，待下队列保留', warn: false };
    if (state === 'WAITING_RECONNECT') return { text: '磁盘掉线，等待原盘重连', warn: true };
    if (state === 'OFFLINE') return { text: lastError || '磁盘已离线，可探测恢复或移出', warn: true };
    if (state === 'FULL') return { text: '触及预留水位，已停写保护', warn: true };
    if (!isRunActive && !isDiskDone) return { text: '批次未运行（持久化快照）', warn: false };
    if (io?.supported && ioAnalysis.congested) {
      return { text: '硬盘盒/总线排队拥堵，建议减并发或分线', warn: true };
    }
    if (io?.supported && io.write_await_ms >= (mediaType === 'SSD' ? 30 : 100)) {
      return {
        text: mediaType === 'SSD' ? '写延迟偏高（可能进入缓外或受 USB 限速）' : '写延迟偏高（可能磁头竞争或缓外降速）',
        warn: true,
      };
    }
    if (lowFreeWarn) {
      return { text: `剩余空间接近预留水位（预留 ${formatBytes(reserveBytes)}）`, warn: true };
    }
    return null;
  }, [state, lastError, isRunActive, isDiskDone, io, ioAnalysis.congested, mediaType, lowFreeWarn, reserveBytes]);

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
      styles={{
        header: { padding: '6px 10px', minHeight: 36 },
        body: { padding: '8px 10px' },
      }}
      title={
        <div style={{ display: 'flex', alignItems: 'center', gap: 5, minWidth: 0, overflow: 'hidden' }}>
          <Tooltip title={`${label} (${mountPoint})`}>
            <span
              style={{
                fontWeight: 600,
                fontSize: 13,
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {label}
            </span>
          </Tooltip>
          {mediaType === 'HDD' ? (
            <Tooltip title="机械硬盘 (HDD)">
              <Tag color="gold" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px' }}>
                HDD
              </Tag>
            </Tooltip>
          ) : mediaType === 'SSD' ? (
            <Tooltip title="固态硬盘 (SSD)">
              <Tag color="cyan" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px' }}>
                SSD
              </Tag>
            </Tooltip>
          ) : null}
          {serialWriteActive ? (
            <Tooltip title="已启用单盘大内存缓冲串行顺序写">
              <Tag color="purple" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px' }}>
                串行
              </Tag>
            </Tooltip>
          ) : null}
          <Tooltip title={`挂载点：${mountPoint}`}>
            <span
              style={{
                fontSize: 11,
                color: 'var(--text-secondary)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {mountPoint}
            </span>
          </Tooltip>
        </div>
      }
      extra={
        <Space size={4}>
          <StatusTag status={state} />
          {isRunActive && state === 'ONLINE' && !isDiskDone ? (
            <Tooltip title="仅暂停此盘下载（保留队列，不影响其他盘）">
              <Button
                size="small"
                icon={<PauseCircleOutlined />}
                loading={toggling}
                onClick={() => void handleTogglePause(true)}
                style={{ paddingInline: 6 }}
              >
                暂停
              </Button>
            </Tooltip>
          ) : null}
          {isRunActive && state === 'PAUSED' ? (
            <Tooltip title="恢复此盘继续下载">
              <Button
                size="small"
                type="primary"
                icon={<PlayCircleOutlined />}
                loading={toggling}
                onClick={() => void handleTogglePause(false)}
                style={{ paddingInline: 6 }}
              >
                恢复
              </Button>
            </Tooltip>
          ) : null}
          {canRemoveFromRun ? (
            <Tooltip title="移出此盘并改派未完成项（弹窗内可选是否删除已完成数据）">
              <Button
                size="small"
                danger
                icon={<SwapOutlined />}
                onClick={() => onRemoveDisk(fallbackDisk.disk_uuid, label)}
                style={{ paddingInline: 6 }}
              >
                移出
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
                : isDiskDone
                  ? '#b7eb8f'
                  : undefined,
      }}
    >
      {isCompactFinished ? (
        <Space direction="vertical" size={4} style={{ width: '100%' }}>
          <Progress percent={pct} size="small" status={progressStatus} style={{ marginBottom: 0 }} />
          <div
            style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', fontSize: 12 }}
            className="tabular-nums"
          >
            <span>
              {completed} / {assigned} 条 · <BytesText bytes={writtenBytes} />
            </span>
            {state === 'OFFLINE' ? (
              <Space size={6}>
                <Typography.Text type="danger" style={{ fontSize: 11 }}>
                  已离线保留历史
                </Typography.Text>
                {isRunActive ? (
                  <Button
                    size="small"
                    type="link"
                    style={{ padding: 0, height: 'auto', fontSize: 11 }}
                    icon={<ReloadOutlined />}
                    onClick={() => onRetryOnline(fallbackDisk.disk_uuid)}
                  >
                    探测
                  </Button>
                ) : null}
              </Space>
            ) : (
              <span style={{ color: '#52c41a', fontWeight: 500 }}>本盘已完成</span>
            )}
          </div>
        </Space>
      ) : (
        <Space direction="vertical" size={5} style={{ width: '100%' }}>
          {/* 第 1 行：瞬时速率 + 活跃路数 | 预计剩余与完成时刻 */}
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', gap: 6 }}>
            <div style={{ display: 'flex', alignItems: 'baseline', gap: 6 }} className="tabular-nums">
              <span
                style={{
                  fontSize: 18,
                  fontWeight: 700,
                  lineHeight: 1.2,
                  color: state === 'PAUSED' || !isRunActive ? 'var(--text-secondary)' : '#1677ff',
                }}
              >
                {speed.toFixed(1)}
                <span style={{ fontSize: 11, fontWeight: 400, marginLeft: 2 }}>MB/s</span>
              </span>
              <span style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
                {activeFiles}路
                {serialWriteActive && serialPendingJobs > 0 ? ` · 队${serialPendingJobs}` : ''}
              </span>
            </div>
            <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              {showETA ? (
                <>
                  剩 <DurationText seconds={etaSeconds} />
                  {finishClock ? ` (${finishClock})` : ''}
                </>
              ) : (
                'ETA --'
              )}
            </span>
          </div>

          {/* 第 2 行：唯一主进度条 */}
          <Progress percent={pct} size="small" status={progressStatus} style={{ marginBottom: 0 }} />

          {/* 第 3 行：条数 / 已写 | 剩余空间水位 */}
          <div
            style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 6, fontSize: 11 }}
            className="tabular-nums"
          >
            <span>
              {completed}/{assigned} 条 · <BytesText bytes={writtenBytes} />
            </span>
            {freeBytes > 0 ? (
              <Tooltip
                title={`剩余 ${formatBytes(freeBytes)}${totalBytes > 0 ? ` / 总计 ${formatBytes(totalBytes)} (已用 ${spaceUsedPct}%)` : ''} · 安全预留 ${formatBytes(reserveBytes)}`}
              >
                <span
                  style={{
                    color: lowFreeWarn || spaceUsedPct >= 92 ? '#d46b08' : 'var(--text-secondary)',
                    cursor: 'help',
                  }}
                >
                  剩 <BytesText bytes={freeBytes} />
                  {totalBytes > 0 ? ` (${spaceUsedPct}%)` : ''}
                </span>
              </Tooltip>
            ) : null}
          </div>

          {/* 第 4 行：IO 与串行缓冲单行合并指标条（悬停看详细读写与延迟诊断） */}
          {io?.supported || (serialWriteActive && bufferCapBytes > 0) ? (
            <div
              style={{
                display: 'flex',
                justifyContent: 'space-between',
                alignItems: 'center',
                gap: 6,
                padding: '2px 6px',
                borderRadius: 4,
                background: 'var(--surface-muted)',
                fontSize: 11,
                color: 'var(--text-secondary)',
              }}
              className="tabular-nums"
            >
              {io?.supported ? (
                <Tooltip
                  title={`设备 ${io.device_name} · 写 ${io.write_mbps.toFixed(1)} MB/s · 读 ${io.read_mbps.toFixed(1)} MB/s · 延迟 ${io.write_await_ms.toFixed(1)} ms · 队列 ${io.in_flight} · ${ioAnalysis.tooltip}`}
                >
                  <span style={{ cursor: 'help', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                    IO{' '}
                    <strong style={{ color: ioAnalysis.color }}>
                      {io.util_pct.toFixed(0)}% {ioAnalysis.label}
                    </strong>{' '}
                    ·{' '}
                    <span style={{ color: ioHighLatency ? '#fa541c' : undefined }}>
                      {io.write_await_ms.toFixed(1)}ms
                    </span>{' '}
                    · Q{io.in_flight}
                  </span>
                </Tooltip>
              ) : (
                <span />
              )}
              {serialWriteActive && bufferCapBytes > 0 ? (
                <Tooltip
                  title={`串行写缓冲：${formatBytes(bufferUsedBytes)} / ${formatBytes(bufferCapBytes)} (${bufferPct}%) · ${bufferStatus.tip}`}
                >
                  <span
                    style={{
                      color: bufferPct >= 85 ? '#722ed1' : undefined,
                      cursor: 'help',
                      flexShrink: 0,
                    }}
                  >
                    缓冲 {bufferPct}%{bufferPct >= 85 ? `(${bufferStatus.label})` : ''}
                  </span>
                </Tooltip>
              ) : null}
            </div>
          ) : null}

          {/* 异常/非正常态提示条（正常健康写入时不渲染） */}
          {abnormalAlert ? (
            <div
              style={{
                fontSize: 11,
                padding: '2px 6px',
                borderRadius: 4,
                background: abnormalAlert.warn ? 'rgba(250, 173, 20, 0.12)' : 'var(--surface-muted)',
                color: abnormalAlert.warn ? '#d46b08' : 'var(--text-secondary)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
              title={abnormalAlert.text}
            >
              {abnormalAlert.text}
            </div>
          ) : null}

          {isRunActive && state === 'WAITING_RECONNECT' ? (
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <Typography.Text type="warning" style={{ fontSize: 11 }}>
                {remainSec < 0 ? '无限等待重连' : `重连倒计时 ${remainSec}s`}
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

          {isRunActive && state === 'OFFLINE' ? (
            <div style={{ display: 'flex', justifyContent: 'flex-end' }}>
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
      )}
    </Card>
  );
});
