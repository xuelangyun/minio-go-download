import React from 'react';
import { Tag } from 'antd';

/** 状态徽章组件属性 */
export interface StatusTagProps {
  /** 后端状态枚举值 */
  status: string;
}

interface StatusStyle {
  color: string;
  label: string;
}

const STATUS_MAP: Record<string, StatusStyle> = {
  // 下载批次状态
  PLANNING: { color: 'blue', label: '规划中' },
  RUNNING: { color: 'processing', label: '运行中' },
  PAUSED: { color: 'default', label: '已暂停' },
  PAUSED_WAIT_DISK: { color: 'warning', label: '待分配/等盘' },
  COMPLETED: { color: 'success', label: '已完成' },
  PARTIAL_FAILED: { color: 'warning', label: '部分失败' },
  CANCELLED: { color: 'default', label: '已取消' },
  // 单条 episode 状态
  PENDING: { color: 'default', label: '排队中' },
  DOWNLOADING: { color: 'processing', label: '下载中' },
  SKIPPED_EMPTY: { color: 'gold', label: '空目录跳过' },
  FAILED: { color: 'error', label: '失败' },
  // 磁盘状态
  ONLINE: { color: 'success', label: '在线' },
  WAITING_RECONNECT: { color: 'warning', label: '掉盘等待重连' },
  OFFLINE: { color: 'error', label: '已离线' },
  FULL: { color: 'orange', label: '空间已满' },
  // 核查状态
  STOPPED: { color: 'default', label: '已停止' },
  normal: { color: 'success', label: '正常' },
  missing_mcap: { color: 'warning', label: '缺 MCAP' },
  missing_video: { color: 'orange', label: '缺视频' },
  partial_other: { color: 'purple', label: '仅其他文件' },
  empty: { color: 'default', label: '空目录' },
  error: { color: 'error', label: '异常' },
};

/** 获取状态枚举对应的中文名称 */
export function getStatusLabel(status: string): string {
  return STATUS_MAP[status]?.label ?? (status || '未知');
}

/** 统一状态枚举着色标签 */
export const StatusTag: React.FC<StatusTagProps> = ({ status }) => {
  const cfg = STATUS_MAP[status] ?? { color: 'default', label: status || '未知' };
  return <Tag color={cfg.color}>{cfg.label}</Tag>;
};
