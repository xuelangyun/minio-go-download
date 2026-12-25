import React from 'react';
import { Alert, Button, Space } from 'antd';
import { ReloadOutlined, SwapOutlined } from '@ant-design/icons';
import type { ActiveRunTelemetry } from '../../types/telemetry';
import { formatBytes } from '../../components/BytesText';

/** 掉盘等待与无盘挂起全局告警条属性 */
export interface DisconnectAlertBannerProps {
  /** 当前监控的活跃批次遥测 */
  run: ActiveRunTelemetry | null;
  /** 批次未启动时的持久化状态兜底（用于展示未启动 PAUSED_WAIT_DISK 告警条） */
  fallbackStatus?: string;
  /** 批次未启动时的最近原因说明 */
  fallbackLastError?: string;
  /** 待分配条目数（用于直观展示缺口） */
  unassignedItems?: number;
  /** 待分配预估字节数 */
  unassignedBytes?: number;
  /** 立即切盘回调 */
  onForceFailover: (diskUuid: string) => void;
  /** 换盘后恢复重分配回调 */
  onResumeRun: () => void;
}

/** 顶部全局高亮掉盘倒计时与无可用盘挂起告警条 */
export const DisconnectAlertBanner: React.FC<DisconnectAlertBannerProps> = ({
  run,
  fallbackStatus,
  fallbackLastError,
  unassignedItems = 0,
  unassignedBytes = 0,
  onForceFailover,
  onResumeRun,
}) => {
  const isLive = Boolean(run);
  const waitingDisks = (run?.disks ?? []).filter((d) => d.runtime_state === 'WAITING_RECONNECT');
  const onlineDiskCount = (run?.disks ?? []).filter((d) => d.runtime_state === 'ONLINE').length;
  const effectiveStatus = run?.status ?? fallbackStatus ?? '';
  const isPausedWaitDisk = effectiveStatus === 'PAUSED_WAIT_DISK';

  if (!isPausedWaitDisk && waitingDisks.length === 0) {
    return null;
  }

  const unassignedHint =
    unassignedItems > 0
      ? `（待分配 ${unassignedItems} 条${unassignedBytes > 0 ? `，约 ${formatBytes(unassignedBytes)}` : ''}）`
      : '';

  return (
    <Space direction="vertical" size={8} style={{ width: '100%' }}>
      {isPausedWaitDisk ? (
        <Alert
          type={!isLive || onlineDiskCount > 0 ? 'warning' : 'error'}
          showIcon
          banner
          message={
            !isLive
              ? `批次未运行且有待分配条目${unassignedHint}`
              : onlineDiskCount > 0
                ? `部分条目待分配${unassignedHint}：当前已选盘正在正常下载`
                : `批次已挂起${unassignedHint}：当前无可用健康或足够容量的磁盘`
          }
          description={
            !isLive
              ? fallbackLastError ||
                '当前批次尚未启动。点击右侧按钮可弹窗勾选目标盘并恢复运行，仅分配待分配条目，不会打乱已有盘的下载进度。'
              : '未分配条目暂存挂起，不会自动占用未选盘。点击右侧按钮可直接勾选新盘承接剩余条目，不会中断或打乱原盘正在下载的任务。'
          }
          action={
            <Button
              type="primary"
              danger={isLive && onlineDiskCount === 0}
              icon={<ReloadOutlined />}
              onClick={onResumeRun}
            >
              {isLive ? '选盘分配剩余' : '选盘并恢复运行'}
            </Button>
          }
        />
      ) : null}

      {waitingDisks.map((d) => (
        <Alert
          key={d.disk_uuid}
          type="warning"
          showIcon
          banner
          message={`SSD「${d.label}」(${d.mount_point}) 检测到掉盘或 I/O 故障，正在等待原盘重连${
            d.reconnect_remain_sec < 0 ? '（无限等待）' : `（剩余 ${d.reconnect_remain_sec} 秒）`
          }`}
          description={d.last_error || '重插原盘后将自动清理 .staging 残片并无缝续写，其他健康盘不受影响。'}
          action={
            <Button
              size="small"
              type="primary"
              icon={<SwapOutlined />}
              onClick={() => onForceFailover(d.disk_uuid)}
            >
              立即切到下一块盘
            </Button>
          }
        />
      ))}
    </Space>
  );
};
