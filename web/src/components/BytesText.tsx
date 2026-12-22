import React from 'react';

/** 字节数等宽格式化属性 */
export interface BytesTextProps {
  /** 字节数值 */
  bytes: number;
  /** 样式补充 */
  className?: string;
}

/** 将字节数格式化为易读单位字符串 */
export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  let val = bytes;
  let idx = 0;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  const digits = idx === 0 ? 0 : val >= 100 ? 1 : 2;
  return `${val.toFixed(digits)} ${units[idx]}`;
}

/** 字节容量等宽展示组件 */
export const BytesText: React.FC<BytesTextProps> = ({ bytes, className }) => {
  return <span className={`tabular-nums ${className ?? ''}`}>{formatBytes(bytes)}</span>;
};
