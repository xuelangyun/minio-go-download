import React from 'react';
import { Checkbox, InputNumber, Space, Typography } from 'antd';
import type { QuotaOptions } from '../../types/query';

/** 配额截断条组件属性 */
export interface QuotaFilterBarProps {
  /** 当前配额条件 */
  quota: QuotaOptions;
  /** 配额变更回调 */
  onChange: (next: QuotaOptions) => void;
}

const GB_BYTES = 1024 * 1024 * 1024;

/** 凑容量(GB) / 凑时长(小时) / 凑条数 流式配额截断配置条 */
export const QuotaFilterBar: React.FC<QuotaFilterBarProps> = ({ quota, onChange }) => {
  const maxGB = quota.max_total_bytes > 0 ? Number((quota.max_total_bytes / GB_BYTES).toFixed(2)) : null;
  const maxHours =
    quota.max_total_duration_sec > 0 ? Number((quota.max_total_duration_sec / 3600).toFixed(2)) : null;
  const maxRows = quota.max_row_count > 0 ? quota.max_row_count : null;

  return (
    <Space
      wrap
      size={12}
      style={{
        background: 'var(--surface-muted)',
        border: '1px solid var(--border-subtle)',
        padding: '8px 12px',
        borderRadius: 6,
        width: '100%',
      }}
    >
      <Typography.Text strong style={{ fontSize: 12 }}>
        流式配额截断（留空或 0 不限）：
      </Typography.Text>

      <Space size={4}>
        <span style={{ fontSize: 12 }}>凑容量(GB)</span>
        <InputNumber
          size="small"
          aria-label="凑容量(GB)"
          min={0}
          step={10}
          style={{ width: 95 }}
          placeholder="如 500"
          value={maxGB}
          onChange={(v) =>
            onChange({
              ...quota,
              max_total_bytes: v && v > 0 ? Math.round(v * GB_BYTES) : 0,
            })
          }
        />
      </Space>

      <Space size={4}>
        <span style={{ fontSize: 12 }}>凑时长(小时)</span>
        <InputNumber
          size="small"
          aria-label="凑时长(小时)"
          min={0}
          step={1}
          style={{ width: 95 }}
          placeholder="如 20"
          value={maxHours}
          onChange={(v) =>
            onChange({
              ...quota,
              max_total_duration_sec: v && v > 0 ? v * 3600 : 0,
            })
          }
        />
      </Space>

      <Space size={4}>
        <span style={{ fontSize: 12 }}>最多条数</span>
        <InputNumber
          size="small"
          aria-label="最多条数"
          min={0}
          step={100}
          precision={0}
          style={{ width: 95 }}
          placeholder="如 1000"
          value={maxRows}
          onChange={(v) =>
            onChange({
              ...quota,
              max_row_count: v && v > 0 ? Math.floor(v) : 0,
            })
          }
        />
      </Space>

      <Checkbox
        checked={quota.skip_empty_path}
        onChange={(e) => onChange({ ...quota, skip_empty_path: e.target.checked })}
      >
        <span style={{ fontSize: 12 }}>跳过空路径</span>
      </Checkbox>
    </Space>
  );
};
