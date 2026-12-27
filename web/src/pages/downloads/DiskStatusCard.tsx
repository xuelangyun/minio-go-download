import React from 'react';
import { Button, Card, Progress, Space, Tag, Tooltip } from 'antd';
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
import { isTerminalRunStatus, resolveDiskBadgeDisplay } from './diskDisplayState';
import { DiskTaskGroupsCell } from './DiskTaskGroupsCell';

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
  /** 打开核对弹窗定位到该指定磁盘 */
  onVerifyDisk?: (diskUuid: string) => void;
}

/** 判断卡片标题是否需要额外展示挂载点徽章（名称已含挂载点时去重） */
function shouldShowMountBadge(label: string, mountPoint: string): boolean {
  const mp = mountPoint.trim();
  if (!mp) return false;
  return !label.includes(mp);
}

/** 细粒度订阅单盘 SSE 状态的四段式等高监控卡片（React.memo 隔离无关重渲染） */
export const DiskStatusCard: React.FC<DiskStatusCardProps> = React.memo(({
  runId,
  runStatus,
  fallbackDisk,
  onForceFailover,
  onRetryOnline,
  onPauseDisk,
  onResumeDisk,
  onRemoveDisk,
  onVerifyDisk,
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
  const isRunTerminal = isTerminalRunStatus(runStatus);
  const canRemoveFromRun =
    runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK' || runStatus === 'PAUSED';
  const isDiskDone = assigned > 0 && completed >= assigned && (!isRunActive || etaSeconds === 0);
  const showETA = isRunActive && state === 'ONLINE' && !isDiskDone && etaSeconds > 0;
  const finishClock = showETA ? formatFinishClockTime(etaSeconds) : '';
  const showMountInHeader = shouldShowMountBadge(label, mountPoint);
  const badgeInfo = resolveDiskBadgeDisplay(runStatus, state, isRunActive, fallbackDisk, lastError);

  const progressStatus = isDiskDone
    ? 'success'
    : state === 'OFFLINE' || (!isRunTerminal && badgeInfo.isInactiveAbsent)
      ? 'exception'
      : state === 'ONLINE' && isRunActive
        ? 'active'
        : 'normal';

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

  // 计算右下角状态诊断文本（固定占位，避免不同状态卡片高度跳动）
  const diagInfo = React.useMemo((): { text: string; color: string } => {
    if (isRunTerminal) {
      if (badgeInfo.isInactiveAbsent) {
        return {
          text: fallbackDisk.disk_offline_reason || '原盘已换/离线（历史）',
          color: 'var(--text-secondary)',
        };
      }
      return {
        text: fallbackDisk.disk_online ? '已归档（原盘在位）' : '已归档快照',
        color: 'var(--text-secondary)',
      };
    }
    if (!isRunActive && badgeInfo.isInactiveAbsent) {
      if (isDiskDone) {
        return { text: '已完成（原盘已离线归档）', color: '#52c41a' };
      }
      return {
        text: fallbackDisk.disk_offline_reason || '原盘离线/已换盘，请插回或移出',
        color: '#cf1322',
      };
    }
    if (state === 'PAUSED') return { text: '已暂停，队列保留', color: 'var(--text-secondary)' };
    if (state === 'WAITING_RECONNECT') return { text: '掉线等待原盘重连', color: '#d46b08' };
    if (state === 'OFFLINE') {
      if (isDiskDone) return { text: '已完成（原盘已离线归档）', color: '#52c41a' };
      return { text: lastError || '已离线，可探测或移出', color: '#cf1322' };
    }
    if (state === 'FULL') return { text: '触及预留水位已停写', color: '#d46b08' };
    if (isDiskDone) return { text: '交付就绪', color: '#52c41a' };
    if (!isRunActive) return { text: '批次未运行（待恢复）', color: 'var(--text-secondary)' };
    if (io?.supported && ioAnalysis.congested) {
      return { text: '排队拥堵，建议减并发', color: '#d46b08' };
    }
    if (io?.supported && io.write_await_ms >= (mediaType === 'SSD' ? 30 : 100)) {
      return {
        text: mediaType === 'SSD' ? '写延迟高（USB/缓外）' : '写延迟高（磁头竞争）',
        color: '#fa541c',
      };
    }
    if (lowFreeWarn) {
      return { text: `接近预留 ${formatBytes(reserveBytes)}`, color: '#d46b08' };
    }
    if (state === 'ONLINE') return { text: '写入健康', color: '#52c41a' };
    return { text: '就绪待命', color: 'var(--text-secondary)' };
  }, [
    isRunTerminal,
    badgeInfo.isInactiveAbsent,
    fallbackDisk.disk_offline_reason,
    fallbackDisk.disk_online,
    state,
    lastError,
    isRunActive,
    isDiskDone,
    io,
    ioAnalysis.congested,
    mediaType,
    lowFreeWarn,
    reserveBytes,
  ]);

  const speedSubText = React.useMemo(() => {
    if (isRunTerminal) {
      if (badgeInfo.isInactiveAbsent) return '已归档·原盘离线';
      return isDiskDone ? '已归档·已完成' : '已归档';
    }
    if (!isRunActive && badgeInfo.isInactiveAbsent) return '原盘离线/已换盘';
    if (isDiskDone) return '本盘已完成';
    if (state === 'FULL') return '已满停写';
    if (state === 'PAUSED') return '已暂停';
    if (state === 'OFFLINE') return '已离线';
    if (state === 'WAITING_RECONNECT') return '等待重连';
    if (serialWriteActive && serialPendingJobs > 0) return `活跃 ${activeFiles} 路 · 队 ${serialPendingJobs}`;
    return `活跃 ${activeFiles} 路`;
  }, [
    isRunTerminal,
    isRunActive,
    badgeInfo.isInactiveAbsent,
    isDiskDone,
    state,
    serialWriteActive,
    serialPendingJobs,
    activeFiles,
  ]);

  const footerMetaText = React.useMemo(() => {
    const parts: string[] = [];
    if (io?.device_name) parts.push(io.device_name);
    if (mountPoint) {
      parts.push(badgeInfo.isStaleMount ? `历史 ${mountPoint}` : mountPoint);
    }
    if (benchmarkSpeed > 0) parts.push(`基准 ${benchmarkSpeed.toFixed(0)} MB/s`);
    return parts.join(' · ');
  }, [io?.device_name, mountPoint, badgeInfo.isStaleMount, benchmarkSpeed]);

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
    <article className="disk-card-article" aria-label={`磁盘 ${label} 状态卡片`}>
      <Card
        size="small"
        styles={{
          header: { padding: '8px 12px', minHeight: 40 },
          body: { padding: '10px 12px' },
        }}
        title={
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0, overflow: 'hidden' }}>
            <Tooltip title={`${label}${mountPoint ? ` (${mountPoint})` : ''}`}>
              <span
                style={{
                  fontWeight: 600,
                  fontSize: 14,
                  color: 'var(--text-primary)',
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                  minWidth: 0,
                }}
              >
                {label}
              </span>
            </Tooltip>
            {mediaType === 'HDD' ? (
              <Tooltip title="机械硬盘 (HDD)">
                <Tag color="gold" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px', flexShrink: 0 }}>
                  HDD
                </Tag>
              </Tooltip>
            ) : mediaType === 'SSD' ? (
              <Tooltip title="固态硬盘 (SSD)">
                <Tag color="cyan" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px', flexShrink: 0 }}>
                  SSD
                </Tag>
              </Tooltip>
            ) : null}
            {serialWriteActive ? (
              <Tooltip title="已启用单盘大内存缓冲串行顺序写">
                <Tag color="purple" style={{ marginInlineEnd: 0, paddingInline: 4, fontSize: 11, lineHeight: '16px', flexShrink: 0 }}>
                  串行
                </Tag>
              </Tooltip>
            ) : null}
            {showMountInHeader ? (
              <Tooltip
                title={
                  badgeInfo.isStaleMount
                    ? `历史挂载点：${mountPoint}（${badgeInfo.tooltip || '原盘当前不在位'}）`
                    : `挂载点：${mountPoint}`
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
                  }}
                >
                  {badgeInfo.isStaleMount ? `历史 ${mountPoint}` : mountPoint}
                </span>
              </Tooltip>
            ) : null}
          </div>
        }
        extra={
          badgeInfo.customLabel ? (
            <Tooltip title={badgeInfo.tooltip}>
              <Tag color={badgeInfo.customColor} style={{ marginInlineEnd: 0 }}>
                {badgeInfo.customLabel}
              </Tag>
            </Tooltip>
          ) : badgeInfo.tooltip ? (
            <Tooltip title={badgeInfo.tooltip}>
              <span>
                <StatusTag status={state} />
              </span>
            </Tooltip>
          ) : (
            <StatusTag status={state} />
          )
        }
        style={{
          borderColor: isRunTerminal
            ? undefined
            : !isRunActive && badgeInfo.isInactiveAbsent
              ? '#ff4d4f'
              : state === 'WAITING_RECONNECT'
                ? '#faad14'
                : state === 'OFFLINE'
                  ? '#ff4d4f'
                  : state === 'PAUSED'
                    ? 'var(--border-strong)'
                    : isDiskDone
                      ? '#52c41a'
                      : undefined,
        }}
      >
        <div style={{ display: 'flex', flexDirection: 'column', gap: 10, flex: 1 }}>
          {/* 区域 2：核心吞吐速率与 ETA 主视觉行 */}
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', gap: 8 }}>
            <div style={{ display: 'flex', alignItems: 'baseline', gap: 8, minWidth: 0 }} className="tabular-nums">
              <span
                style={{
                  fontSize: 22,
                  fontWeight: 700,
                  lineHeight: 1.15,
                  color: state === 'ONLINE' && isRunActive && !isDiskDone ? '#1677ff' : 'var(--text-secondary)',
                }}
              >
                {speed.toFixed(1)}
                <span style={{ fontSize: 11, fontWeight: 400, marginLeft: 3 }}>MB/s</span>
              </span>
              <span
                style={{
                  fontSize: 12,
                  color: 'var(--text-secondary)',
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
              >
                {speedSubText}
              </span>
            </div>
            <div
              className="tabular-nums"
              style={{ textAlign: 'right', fontSize: 11, color: 'var(--text-secondary)', flexShrink: 0 }}
            >
              {showETA ? (
                <>
                  <div>
                    剩 <DurationText seconds={etaSeconds} />
                  </div>
                  {finishClock ? <div>约 {finishClock} 完成</div> : null}
                </>
              ) : isDiskDone ? (
                <span style={{ color: '#52c41a', fontWeight: 600 }}>100% 已完成</span>
              ) : (
                <span>ETA --</span>
              )}
            </div>
          </div>

          {/* 区域 3：满宽进度条 + 2×2 结构化硬件与缓冲指标面板 */}
          <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
            <div
              style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', fontSize: 11, gap: 6 }}
              className="tabular-nums"
            >
              <span style={{ color: 'var(--text-secondary)' }}>
                进度 <strong style={{ color: 'var(--text-primary)' }}>{completed.toLocaleString()}</strong> /{' '}
                {assigned.toLocaleString()} 条
              </span>
              <span style={{ color: 'var(--text-secondary)' }}>
                已写 <strong style={{ color: 'var(--text-primary)' }}><BytesText bytes={writtenBytes} /></strong> ({pct}%)
              </span>
            </div>
            <Progress percent={pct} showInfo={false} size="small" status={progressStatus} style={{ margin: 0 }} />
          </div>

          <div className="disk-metrics-grid tabular-nums">
            <div className="disk-metric-cell">
              <span className="disk-metric-label">可用空间</span>
              {freeBytes > 0 ? (
                <Tooltip
                  title={`剩余 ${formatBytes(freeBytes)}${totalBytes > 0 ? ` / 总计 ${formatBytes(totalBytes)} (已用 ${spaceUsedPct}%)` : ''} · 安全预留 ${formatBytes(reserveBytes)}`}
                >
                  <span
                    className="disk-metric-value"
                    style={{
                      color: lowFreeWarn || state === 'FULL' || spaceUsedPct >= 92 ? '#d46b08' : undefined,
                      cursor: 'help',
                    }}
                  >
                    <BytesText bytes={freeBytes} />
                    {totalBytes > 0 ? ` · 已用 ${spaceUsedPct}%` : ''}
                  </span>
                </Tooltip>
              ) : (
                <span className="disk-metric-value" style={{ color: 'var(--text-secondary)' }}>--</span>
              )}
            </div>

            <div className="disk-metric-cell">
              <span className="disk-metric-label">物理盘 IO</span>
              {io?.supported ? (
                <Tooltip
                  title={`设备 ${io.device_name} · 写 ${io.write_mbps.toFixed(1)} MB/s · 读 ${io.read_mbps.toFixed(1)} MB/s · 延迟 ${io.write_await_ms.toFixed(1)} ms · 队列 Q${io.in_flight} · ${ioAnalysis.tooltip}`}
                >
                  <span className="disk-metric-value" style={{ cursor: 'help' }}>
                    <strong style={{ color: ioAnalysis.color }}>
                      {io.util_pct.toFixed(0)}% {ioAnalysis.label}
                    </strong>{' '}
                    ·{' '}
                    <span style={{ color: ioHighLatency ? '#fa541c' : undefined }}>
                      {io.write_await_ms.toFixed(1)}ms
                    </span>
                  </span>
                </Tooltip>
              ) : (
                <span className="disk-metric-value" style={{ color: 'var(--text-secondary)' }}>--</span>
              )}
            </div>

            <div className="disk-metric-cell">
              <span className="disk-metric-label">{serialWriteActive ? '串行写缓冲' : 'IO 队列 / 模式'}</span>
              {serialWriteActive && bufferCapBytes > 0 ? (
                <Tooltip
                  title={`串行写缓冲：${formatBytes(bufferUsedBytes)} / ${formatBytes(bufferCapBytes)} (${bufferPct}%) · ${bufferStatus.tip}`}
                >
                  <span
                    className="disk-metric-value"
                    style={{
                      color: bufferPct >= 85 ? '#722ed1' : undefined,
                      cursor: 'help',
                    }}
                  >
                    {bufferPct}% · <BytesText bytes={bufferUsedBytes} />
                    {bufferPct >= 85 ? ` (${bufferStatus.label})` : ''}
                  </span>
                </Tooltip>
              ) : (
                <span className="disk-metric-value" style={{ color: 'var(--text-secondary)' }}>
                  {io?.supported ? `队列 Q${io.in_flight} · 直写` : '直写模式'}
                </span>
              )}
            </div>

            <div className="disk-metric-cell">
              <span className="disk-metric-label">状态诊断</span>
              <Tooltip title={diagInfo.text}>
                <span className="disk-metric-value" style={{ color: diagInfo.color, fontWeight: 500 }}>
                  {diagInfo.text}
                </span>
              </Tooltip>
            </div>
          </div>

          <DiskTaskGroupsCell mode="card" diskLabel={label} groups={fallbackDisk.task_groups} />

          {/* 区域 4：底部固定对齐操作栏 */}
          <div className="disk-card-footer">
            <div style={{ minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
              {isRunActive && state === 'WAITING_RECONNECT' ? (
                <span className="tabular-nums" style={{ fontSize: 11, color: '#d46b08', fontWeight: 600 }}>
                  {remainSec < 0 ? '无限等待重连' : `重连倒计时 ${remainSec}s`}
                </span>
              ) : (
                <Tooltip title={footerMetaText}>
                  <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
                    {footerMetaText || mountPoint}
                  </span>
                </Tooltip>
              )}
            </div>

            <Space size={4} style={{ flexShrink: 0 }}>
              {isRunActive && state === 'WAITING_RECONNECT' ? (
                <Button
                  size="small"
                  danger
                  icon={<SwapOutlined />}
                  onClick={() => onForceFailover(fallbackDisk.disk_uuid)}
                >
                  立即切盘
                </Button>
              ) : null}
              {isRunActive && state === 'OFFLINE' ? (
                <Button
                  size="small"
                  icon={<ReloadOutlined />}
                  onClick={() => onRetryOnline(fallbackDisk.disk_uuid)}
                >
                  探测上线
                </Button>
              ) : null}
              {isRunActive && state === 'ONLINE' && !isDiskDone ? (
                <Tooltip title="仅暂停此盘下载（保留队列，不影响其他盘）">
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
                <Tooltip title="恢复此盘继续下载">
                  <Button
                    size="small"
                    type="primary"
                    icon={<PlayCircleOutlined />}
                    loading={toggling}
                    onClick={() => void handleTogglePause(false)}
                  >
                    恢复
                  </Button>
                </Tooltip>
              ) : null}
              {onVerifyDisk ? (
                <Tooltip title="核对该盘实盘数据条数与大小">
                  <Button size="small" onClick={() => onVerifyDisk(fallbackDisk.disk_uuid)}>
                    核对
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
                  >
                    移出
                  </Button>
                </Tooltip>
              ) : null}
            </Space>
          </div>
        </div>
      </Card>
    </article>
  );
});
