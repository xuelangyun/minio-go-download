import React from 'react';
import { Alert, Button, Space } from 'antd';
import { ReloadOutlined, SwapOutlined } from '@ant-design/icons';
import type { ActiveRunTelemetry } from '../../types/telemetry';

/** 掉盘等待与无盘挂起全局告警条属性 */
export interface DisconnectAlertBannerProps {
  /** 当前监控的活跃批次遥测 */
  run: ActiveRunTelemetry | null;
  /** 批次未启动时的持久化状态兜底（用于展示未启动 PAUSED_WAIT_DISK 告警条） */
  fallbackStatus?: string;
  /** 批次未启动时的最近原因说明 */
  fallbackLastError?: string;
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

  return (
    <Space direction="vertical" size={8} style={{ width: '100%' }}>
      {isPausedWaitDisk ? (
        <Alert
          type={!isLive || onlineDiskCount > 0 ? 'warning' : 'error'}
          showIcon
          banner
          message={
            !isLive
              ? '批次未运行且存在待分配条目（PAUSED_WAIT_DISK）'
              : onlineDiskCount > 0
                ? '部分条目待分配（PAUSED_WAIT_DISK）：当前已选盘正在正常下载'
                : '批次已挂起（PAUSED_WAIT_DISK）：当前无可用健康或足够容量的 SSD！'
          }
          description={
            !isLive
              ? fallbackLastError ||
                '当前批次尚未启动，剩余未分配条目暂存挂起。点击右侧按钮可弹窗勾选目标盘并恢复重分配（多批次并行时不会误拉其他批次正在使用的磁盘）。'
              : '未分配条目暂存挂起，不会自动占用未选盘。点击右侧按钮可直接弹窗勾选要追加的新盘，多批次并行时不会误拉其他批次正在使用的磁盘。'
          }
          action={
            <Button
              type="primary"
              danger={isLive && onlineDiskCount === 0}
              icon={<ReloadOutlined />}
              onClick={onResumeRun}
            >
              恢复并重分配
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
