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
import { DurationText, formatFinishClockTime } from '../../components/DurationText';
import { StatusTag } from '../../components/StatusTag';
import { analyzeDiskIO } from '../../components/diskIOStatus';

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
  /** 打开移出该盘并改派确认弹窗（支持可选删除本批次已完成数据） */
  onRemoveDisk: (diskUuid: string, diskLabel: string) => void;
}

/** 细粒度订阅单盘 SSE 状态的独立监控卡片，React.memo 隔离无关重渲染 */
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
  const showETA = isRunActive && state === 'ONLINE' && etaSeconds > 0;
  const finishClock = showETA ? formatFinishClockTime(etaSeconds) : '';
  const progressStatus =
    state === 'OFFLINE' ? 'exception' : state === 'ONLINE' && isRunActive ? 'active' : 'normal';

  // 中文磁盘 IO 繁忙度判读（区分「排队/链路拥堵」、SSD「持续写入」与真实「满载」）
  const ioAnalysis = analyzeDiskIO(io, mediaType, benchmarkSpeed);
  const ioStatusText = ioAnalysis.label;
  const ioUtilColor = ioAnalysis.color;
  const ioHighLatency = ioAnalysis.highLatency;

  // 中文内存缓冲水位判读（简短标签 + 悬停说明）
  const bufferStatus =
    bufferPct >= 85
      ? ioAnalysis.congested
        ? { label: '链路反压', tip: '缓冲高位，受硬盘盒/总线排队限制导致反压' }
        : { label: '盘写满载', tip: '缓冲高位，磁盘已达物理上限，无需再加并发' }
      : bufferPct <= 20 && activeFiles > 0
        ? { label: '上游偏慢', tip: '缓冲低位，可适当提高并发拉取喂饱磁盘' }
        : bufferUsedBytes === 0 && activeFiles === 0
          ? { label: '空闲', tip: '当前无缓冲占用' }
          : { label: '平衡', tip: '上游拉取与磁盘落盘匹配良好' };

  // 简短一行中文运行状态说明（不重复下方已展示的指标数字）
  const statusExplain = React.useMemo(() => {
    if (state === 'PAUSED') return '已手动暂停，待下队列保留（不影响其他盘）';
    if (state === 'WAITING_RECONNECT') return '磁盘掉线，等待原盘重新接入';
    if (state === 'OFFLINE') return lastError ? `已离线：${lastError}` : '磁盘已离线，可探测恢复或切盘';
    if (state === 'FULL') return '触及安全预留水位，已停写保护';
    if (!isRunActive) return '批次未运行，展示持久化快照';
    if (io?.supported && ioAnalysis.congested) {
      return '疑似硬盘盒/单线排队拥堵（非单盘写满），建议减并发或分线';
    }
    if (io?.supported && io.write_await_ms >= (mediaType === 'SSD' ? 30 : 100)) {
      return mediaType === 'SSD'
        ? '写延迟偏高，可能已写穿 SLC 缓存进入缓外降速，或受 USB 链路限制'
        : '写延迟偏高，可能存在磁头寻道竞争或叠瓦盘缓外降速';
    }
    if (serialWriteActive && bufferPct >= 85) {
      return '磁盘已达物理上限，缓冲高位反压上游，无需再加并发';
    }
    if (serialWriteActive && bufferPct <= 20 && activeFiles > 0) {
      return '缓冲低位、瓶颈偏上游读端，可适当提高并发';
    }
    if (io?.supported && ioAnalysis.saturated) {
      return mediaType === 'SSD' ? 'SSD 正在高吞吐满载写入' : '正在高吞吐满载顺序写入';
    }
    if (io?.supported && mediaType === 'SSD' && io.util_pct >= 90) {
      return 'SSD 持续写入中（写延迟低，盘端仍有余量）';
    }
    if (activeFiles > 0 || speed > 0.1) {
      return mediaType === 'HDD' ? '机械盘稳定顺序落盘中' : '磁盘高速写入中';
    }
    return '在线待命';
  }, [state, lastError, isRunActive, io, ioAnalysis.congested, ioAnalysis.saturated, serialWriteActive, bufferPct, activeFiles, speed, mediaType]);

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
              <Tag color="purple" style={{ marginInlineEnd: 0 }}>串行写</Tag>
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
          {canRemoveFromRun ? (
            <Tooltip title="无需暂停整批：将该盘移出当前批次并改派其未完成项（弹窗内可核对并选择是否同时删除本批次已完成数据）">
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
            padding: '3px 8px',
            borderRadius: 4,
            background: 'var(--surface-muted)',
            color: ioHighLatency || lowFreeWarn ? '#d46b08' : 'var(--text-secondary)',
          }}
        >
          {statusExplain}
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

        <div
          style={{ display: 'flex', justifyContent: 'space-between', fontSize: 12, color: 'var(--text-secondary)' }}
          className="tabular-nums"
        >
          {isDiskDone ? (
            <span style={{ color: '#52c41a', fontWeight: 500 }}>本盘已完成</span>
          ) : (
            <>
              <span>预计剩余：{showETA ? <DurationText seconds={etaSeconds} /> : '--'}</span>
              <span>预计完成：{finishClock || '--'}</span>
            </>
          )}
        </div>

        {io?.supported ? (
          <div
            style={{
              padding: '5px 8px',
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
                物理 IO（{io.device_name}）：<strong>{io.util_pct.toFixed(1)}%</strong>
              </span>
              <Tooltip title={ioAnalysis.tooltip}>
                <span style={{ color: ioUtilColor, fontWeight: 600, cursor: 'help' }}>{ioStatusText}</span>
              </Tooltip>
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
                写 {io.write_mbps.toFixed(1)} · 读 {io.read_mbps.toFixed(1)} MB/s
              </span>
              <span style={{ color: ioHighLatency ? '#fa541c' : undefined }}>
                延迟 {io.write_await_ms.toFixed(1)} ms · 队列 {io.in_flight}
              </span>
            </div>
          </div>
        ) : null}

        {serialWriteActive && bufferCapBytes > 0 ? (
          <div>
            <div
              style={{ display: 'flex', justifyContent: 'space-between', fontSize: 11, color: 'var(--text-secondary)', gap: 6 }}
              className="tabular-nums"
            >
              <span>
                缓冲水位：<BytesText bytes={bufferUsedBytes} /> / <BytesText bytes={bufferCapBytes} /> ({bufferPct}%)
              </span>
              <Tooltip title={bufferStatus.tip}>
                <span style={{ color: bufferPct >= 85 ? '#722ed1' : undefined, cursor: 'help' }}>
                  {bufferStatus.label}
                </span>
              </Tooltip>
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
                空间水位：剩 <BytesText bytes={freeBytes} />
                {totalBytes > 0 ? (
                  <>
                    {' '}
                    / <BytesText bytes={totalBytes} /> ({spaceUsedPct}%)
                  </>
                ) : null}
              </span>
              <span>
                {lowFreeWarn ? '接近预留水位' : <>预留 <BytesText bytes={reserveBytes} /></>}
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

        {isRunActive && state === 'WAITING_RECONNECT' ? (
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
            {isRunActive ? (
              <Button
                size="small"
                icon={<ReloadOutlined />}
                onClick={() => onRetryOnline(fallbackDisk.disk_uuid)}
              >
                探测恢复上线
              </Button>
            ) : null}
          </div>
        ) : null}
      </Space>
    </Card>
  );
});
