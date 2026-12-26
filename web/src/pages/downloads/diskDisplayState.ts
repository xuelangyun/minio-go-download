import type { DownloadRunDisk } from '../../types/download';

/** 判断批次是否已进入不可再运行的终态 */
export function isTerminalRunStatus(runStatus: string): boolean {
  return runStatus === 'COMPLETED' || runStatus === 'PARTIAL_FAILED' || runStatus === 'CANCELLED';
}

export interface DiskBadgeDisplay {
  /** 若使用自定义归档/离位标签，返回 label + color；为空时沿用 <StatusTag status={state} /> */
  customLabel?: string;
  customColor?: string;
  /** 悬停说明 */
  tooltip?: string;
  /** 挂载点是否为历史路径（原盘当前已拔出或同挂载点已换新盘） */
  isStaleMount: boolean;
  /** 非活跃态是否确认为原盘已换/不在位 */
  isInactiveAbsent: boolean;
}

/**
 * 统一解析单盘在卡片与表格中的徽章文案与历史挂载点标记：
 * - 活跃运行态：完全沿用后端实时遥测 runtime_state；
 * - 已完结/取消批次：不再展示误导性的绿色「在线」，改按实时 UUID 核验结果展示「已归档·原盘在位 / 原盘离线」；
 * - 未启动暂停批次：若原盘已拔出或同挂载点已换盘，明确提示「原盘离线/已换盘」；若在位且快照为 ONLINE，展示「待恢复·在位」。
 */
export function resolveDiskBadgeDisplay(
  runStatus: string,
  state: string,
  isRunActive: boolean,
  disk: DownloadRunDisk,
  liveLastError?: string,
): DiskBadgeDisplay {
  if (isRunActive) {
    return {
      tooltip: liveLastError || undefined,
      isStaleMount: state === 'OFFLINE' || state === 'WAITING_RECONNECT',
      isInactiveAbsent: false,
    };
  }

  const terminal = isTerminalRunStatus(runStatus);
  const presenceChecked = typeof disk.disk_online === 'boolean';
  const diskOnline = disk.disk_online === true;
  const diskAbsent = presenceChecked && !diskOnline;
  const offlineReason = disk.disk_offline_reason || '';

  if (terminal) {
    if (diskAbsent) {
      return {
        customLabel: '已归档·原盘离线',
        customColor: 'default',
        tooltip: offlineReason || '原挂载点已更换其他磁盘或未挂载，当前展示历史归档记录',
        isStaleMount: true,
        isInactiveAbsent: true,
      };
    }
    if (presenceChecked && diskOnline) {
      return {
        customLabel: '已归档·原盘在位',
        customColor: 'cyan',
        tooltip: '历史批次已结束，原物理磁盘当前仍在位',
        isStaleMount: false,
        isInactiveAbsent: false,
      };
    }
    return {
      customLabel: '已归档',
      customColor: 'default',
      tooltip: '历史批次已结束，展示持久化快照',
      isStaleMount: false,
      isInactiveAbsent: false,
    };
  }

  // 非终态但未启动（如 PAUSED / PAUSED_WAIT_DISK 持久化快照）
  if (diskAbsent) {
    if (state === 'OFFLINE') {
      return {
        tooltip: offlineReason || '原盘当前离线或已换盘',
        isStaleMount: true,
        isInactiveAbsent: true,
      };
    }
    return {
      customLabel: '原盘离线/已换盘',
      customColor: 'error',
      tooltip: offlineReason || '原挂载点已更换其他磁盘或未挂载，恢复前请插回原盘或点击「移出」改派',
      isStaleMount: true,
      isInactiveAbsent: true,
    };
  }

  if (state === 'ONLINE') {
    return {
      customLabel: presenceChecked ? '待恢复·在位' : '待恢复',
      customColor: 'default',
      tooltip: '当前批次未运行（暂停快照），原磁盘在位就绪',
      isStaleMount: false,
      isInactiveAbsent: false,
    };
  }

  return {
    tooltip: offlineReason || undefined,
    isStaleMount: state === 'OFFLINE',
    isInactiveAbsent: false,
  };
}
