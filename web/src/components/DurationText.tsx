import React from 'react';

/** 时长展示属性 */
export interface DurationTextProps {
  /** 时长秒数 */
  seconds: number;
  /** 样式补充 */
  className?: string;
}

/** 将秒数格式化为可读时长字符串 */
export function formatDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return '--';
  if (seconds === 0) return '0.0 秒';
  if (seconds < 60) return `${seconds.toFixed(1)} 秒`;
  const totalSec = Math.round(seconds);
  const h = Math.floor(totalSec / 3600);
  const m = Math.floor((totalSec % 3600) / 60);
  const s = totalSec % 60;
  if (h > 0) {
    return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
  }
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
}

/** 时长等宽展示组件 */
export const DurationText: React.FC<DurationTextProps> = ({ seconds, className }) => {
  return <span className={`tabular-nums ${className ?? ''}`}>{formatDuration(seconds)}</span>;
};
