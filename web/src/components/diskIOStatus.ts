import type { DiskIOStats } from '../types/disk';

/** 物理盘实时 IO 中文判读结果 */
export interface DiskIOAnalysis {
  /** 当前平台是否支持块设备 IO 采集 */
  supported: boolean;
  /** 简短中文状态标签（如 排队/链路拥堵、磁头满载、正常忙碌、IO 充裕、空闲） */
  label: string;
  /** 状态主色（用于进度条与文字高亮） */
  color: string;
  /** 是否命中高繁忙 + 高延迟 + 低吞吐的排队/链路拥堵特征 */
  congested: boolean;
  /** 写延迟是否偏高（用于延迟数值标色） */
  highLatency: boolean;
  /** 悬停提示文案 */
  tooltip: string;
}

/**
 * 统一判读 Linux 块设备实时 IO 状态：
 * 当繁忙度高（>=80%）、写延迟高（HDD >=45ms / SSD >=30ms）但物理写速率偏低（HDD <50MB/s / SSD <100MB/s）时，
 * 明确识别为「排队/链路拥堵」，避免把硬盘盒桥接芯片或单线排队误判为单盘「磁头满载」。
 */
export function analyzeDiskIO(io?: DiskIOStats, mediaType?: string): DiskIOAnalysis {
  if (!io?.supported) {
    return {
      supported: false,
      label: '',
      color: '#52c41a',
      congested: false,
      highLatency: false,
      tooltip: '',
    };
  }

  const isSSD = mediaType === 'SSD';
  const lowWriteThreshold = isSSD ? 100 : 50;
  const awaitThreshold = isSSD ? 30 : 45;

  const congested =
    io.util_pct >= 80 &&
    io.write_await_ms >= awaitThreshold &&
    io.write_mbps > 0.5 &&
    io.write_mbps < lowWriteThreshold;

  const highLatency = congested || io.write_await_ms >= 80;

  if (congested) {
    return {
      supported: true,
      label: '排队/链路拥堵',
      color: '#fa8c16',
      congested: true,
      highLatency: true,
      tooltip:
        'IO 繁忙度与写延迟偏高，但物理写速率偏低：通常不是单盘写满，而是多盘共用硬盘盒桥接芯片/单根线缆排队拥堵，或叠瓦盘缓外降速。',
    };
  }

  if (io.util_pct >= 90) {
    return {
      supported: true,
      label: isSSD ? '满载写入' : '磁头满载',
      color: '#fa541c',
      congested: false,
      highLatency,
      tooltip: '物理盘正在高吞吐满载写入，已接近单盘物理性能上限。',
    };
  }

  if (io.util_pct >= 50) {
    return {
      supported: true,
      label: '正常忙碌',
      color: '#1677ff',
      congested: false,
      highLatency,
      tooltip: '物理盘处于正常中高负载工作状态。',
    };
  }

  if (io.util_pct >= 5) {
    return {
      supported: true,
      label: 'IO 充裕',
      color: '#52c41a',
      congested: false,
      highLatency,
      tooltip: '物理盘 IO 余量充足。',
    };
  }

  return {
    supported: true,
    label: '空闲',
    color: '#52c41a',
    congested: false,
    highLatency,
    tooltip: '物理盘当前基本空闲。',
  };
}
