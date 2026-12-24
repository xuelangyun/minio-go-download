import type { DiskIOStats } from '../types/disk';

/** 物理盘实时 IO 中文判读结果 */
export interface DiskIOAnalysis {
  /** 当前平台是否支持块设备 IO 采集 */
  supported: boolean;
  /** 简短中文状态标签（如 排队/链路拥堵、磁头满载、满载写入、持续写入、正常忙碌、IO 充裕、空闲） */
  label: string;
  /** 状态主色（用于进度条与文字高亮） */
  color: string;
  /** 是否命中高繁忙 + 高延迟 + 低吞吐的排队/链路拥堵特征 */
  congested: boolean;
  /** 是否真正达到满载状态（HDD 磁头满载，或 SSD 接近基准测速/写延迟明显抬升） */
  saturated: boolean;
  /** 写延迟是否偏高（用于延迟数值标色） */
  highLatency: boolean;
  /** 悬停提示文案 */
  tooltip: string;
}

/**
 * 统一判读 Linux 块设备实时 IO 状态：
 * 1. 当繁忙度高（>=80%）、写延迟高（HDD >=45ms / SSD >=30ms）但物理写速率偏低时，
 *    明确识别为「排队/链路拥堵」，避免把硬盘盒桥接芯片或单线排队误判为单盘满载。
 * 2. 对 SSD 而言，Linux %util 仅表示“存在在途 IO 的时间占比”而非通道带宽占比；
 *    当 util >= 90% 时，结合写延迟 w_await 与基准测速 benchmarkSpeedMBps 区分「满载写入」与「持续写入」，避免假满载提示。
 */
export function analyzeDiskIO(
  io?: DiskIOStats,
  mediaType?: string,
  benchmarkSpeedMBps?: number,
): DiskIOAnalysis {
  if (!io?.supported) {
    return {
      supported: false,
      label: '',
      color: '#52c41a',
      congested: false,
      saturated: false,
      highLatency: false,
      tooltip: '',
    };
  }

  const isSSD = mediaType === 'SSD';
  const hasBench = typeof benchmarkSpeedMBps === 'number' && Number.isFinite(benchmarkSpeedMBps) && benchmarkSpeedMBps >= 50;
  const lowWriteThreshold = isSSD
    ? hasBench
      ? Math.max(100, Math.min(200, benchmarkSpeedMBps * 0.4))
      : 100
    : 50;
  const awaitThreshold = isSSD ? 30 : 45;

  const congested =
    io.util_pct >= 80 &&
    io.write_await_ms >= awaitThreshold &&
    io.write_mbps > 0.5 &&
    io.write_mbps < lowWriteThreshold;

  const highLatency = congested || (isSSD ? io.write_await_ms >= 25 : io.write_await_ms >= 80);

  if (congested) {
    return {
      supported: true,
      label: '排队/链路拥堵',
      color: '#fa8c16',
      congested: true,
      saturated: false,
      highLatency: true,
      tooltip: isSSD
        ? 'IO 繁忙度与写延迟偏高，但物理写速率偏低：通常不是 SSD 满速，而是硬盘盒/USB 链路拥堵或写穿 SLC 缓存导致缓外降速。'
        : 'IO 繁忙度与写延迟偏高，但物理写速率偏低：通常不是单盘写满，而是多盘共用硬盘盒桥接芯片/单根线缆排队拥堵，或叠瓦盘缓外降速。',
    };
  }

  if (io.util_pct >= 90) {
    if (isSSD) {
      const nearBenchmark = hasBench && io.write_mbps >= benchmarkSpeedMBps * 0.8;
      const highWriteNoBench = !hasBench && io.write_mbps >= 350;
      const latencyPressured = io.write_await_ms >= 15;
      const ssdSaturated = nearBenchmark || highWriteNoBench || latencyPressured;

      if (ssdSaturated) {
        const reason = nearBenchmark
          ? `当前写速已达基准测速（${benchmarkSpeedMBps.toFixed(0)} MB/s）的 80% 以上`
          : latencyPressured
            ? `当前写延迟已升至 ${io.write_await_ms.toFixed(1)} ms，闪存通道或缓外直写已承压`
            : '当前物理写速处于高位';
        return {
          supported: true,
          label: '满载写入',
          color: '#fa541c',
          congested: false,
          saturated: true,
          highLatency,
          tooltip: `SSD 正在满载写入：${reason}，已接近单盘物理性能上限。`,
        };
      }

      return {
        supported: true,
        label: '持续写入',
        color: '#1677ff',
        congested: false,
        saturated: false,
        highLatency: false,
        tooltip: hasBench
          ? `SSD 正在持续写入（%util 高仅表示几乎每秒都有在途请求），当前写延迟较低且距基准测速（${benchmarkSpeedMBps.toFixed(0)} MB/s）仍有余量，未达物理满载。`
          : 'SSD 正在持续写入（%util 高仅表示几乎每秒都有在途请求），当前写延迟较低，盘端通常仍有并发余量；可先做一次单盘测速以校准满载参考。',
      };
    }

    return {
      supported: true,
      label: '磁头满载',
      color: '#fa541c',
      congested: false,
      saturated: true,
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
      saturated: false,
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
      saturated: false,
      highLatency,
      tooltip: '物理盘 IO 余量充足。',
    };
  }

  return {
    supported: true,
    label: '空闲',
    color: '#52c41a',
    congested: false,
    saturated: false,
    highLatency,
    tooltip: '物理盘当前基本空闲。',
  };
}
