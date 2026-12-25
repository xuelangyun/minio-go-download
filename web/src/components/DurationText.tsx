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

/** 根据剩余秒数格式化预计完成时刻（当天 HH:mm，跨天 MM-DD HH:mm） */
export function formatFinishClockTime(etaSeconds: number, nowMs?: number): string {
  if (!Number.isFinite(etaSeconds) || etaSeconds <= 0) return '';
  const base = nowMs && nowMs > 0 ? nowMs : Date.now();
  const target = new Date(base + etaSeconds * 1000);
  const now = new Date(base);
  const hh = String(target.getHours()).padStart(2, '0');
  const mm = String(target.getMinutes()).padStart(2, '0');
  const sameDay =
    target.getFullYear() === now.getFullYear() &&
    target.getMonth() === now.getMonth() &&
    target.getDate() === now.getDate();
  if (sameDay) {
    return `${hh}:${mm}`;
  }
  const mon = String(target.getMonth() + 1).padStart(2, '0');
  const day = String(target.getDate()).padStart(2, '0');
  return `${mon}-${day} ${hh}:${mm}`;
}

/** 时长等宽展示组件 */
export const DurationText: React.FC<DurationTextProps> = ({ seconds, className }) => {
  return <span className={`tabular-nums ${className ?? ''}`}>{formatDuration(seconds)}</span>;
};
