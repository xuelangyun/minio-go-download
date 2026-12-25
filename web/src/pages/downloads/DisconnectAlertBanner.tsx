import React from 'react';
import { Alert, Button, Space } from 'antd';
import { ReloadOutlined, SwapOutlined } from '@ant-design/icons';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { DownloadRunDetail } from '../../types/download';
import { formatBytes } from '../../components/BytesText';

/** 掉盘等待与无盘挂起全局告警条属性 */
export interface DisconnectAlertBannerProps {
  /** 当前监控的批次 ID */
  runId: string;
  /** 批次未启动时的持久化详情兜底（用于展示未启动 PAUSED_WAIT_DISK 告警条） */
  fallbackDetail: DownloadRunDetail | null;
  /** 立即切盘回调 */
  onForceFailover: (diskUuid: string) => void;
  /** 换盘后恢复重分配回调 */
  onResumeRun: () => void;
}

/** 真正需要展示告警时才挂载，避免正常下载期间每 500ms 触发重渲染 */
const DisconnectAlertBannerBody: React.FC<DisconnectAlertBannerProps> = React.memo(({
  runId,
  fallbackDetail,
  onForceFailover,
  onResumeRun,
}) => {
  const run = useTelemetryStore((s) => (runId ? s.runById[runId] ?? null : null));
  const isLive = Boolean(run);
  const waitingDisks = (run?.disks ?? []).filter((d) => d.runtime_state === 'WAITING_RECONNECT');
  const onlineDiskCount = (run?.disks ?? []).filter((d) => d.runtime_state === 'ONLINE').length;
  const effectiveStatus = run?.status ?? fallbackDetail?.run.status ?? '';
  const isPausedWaitDisk = effectiveStatus === 'PAUSED_WAIT_DISK';

  if (!isPausedWaitDisk && waitingDisks.length === 0) {
    return null;
  }

  const diskList = run?.disks ?? fallbackDetail?.disks ?? [];
  const totalItems = run?.total_items ?? fallbackDetail?.run.total_items ?? 0;
  const expectedBytes = run?.expected_bytes ?? fallbackDetail?.run.expected_bytes ?? 0;
  const assignedItemsSum = diskList.reduce((acc, d) => acc + (d.assigned_items ?? 0), 0);
  const assignedBytesSum = diskList.reduce((acc, d) => acc + (d.assigned_bytes ?? 0), 0);
  const unassignedItems =
    run && typeof run.unassigned_items === 'number'
      ? Math.max(0, run.unassigned_items)
      : Math.max(0, totalItems - assignedItemsSum);
  const unassignedBytes = Math.max(0, expectedBytes - assignedBytesSum);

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
              ? fallbackDetail?.run.last_error ||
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
});

/** 顶部全局高亮掉盘倒计时与无可用盘挂起告警条（外层仅订阅布尔门控，正常下载零重渲染） */
export const DisconnectAlertBanner: React.FC<DisconnectAlertBannerProps> = React.memo((props) => {
  const { runId, fallbackDetail } = props;
  const hasLiveAlert = useTelemetryStore((s) => {
    const r = runId ? s.runById[runId] : undefined;
    if (!r) return false;
    if (r.status === 'PAUSED_WAIT_DISK') return true;
    return (r.disks ?? []).some((d) => d.runtime_state === 'WAITING_RECONNECT');
  });
  const hasFallbackAlert = fallbackDetail?.run.status === 'PAUSED_WAIT_DISK';

  if (!hasLiveAlert && !hasFallbackAlert) {
    return null;
  }

  return <DisconnectAlertBannerBody {...props} />;
});
