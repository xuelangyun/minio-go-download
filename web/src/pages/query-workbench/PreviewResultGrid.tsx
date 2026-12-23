import React from 'react';
import { Alert, Pagination, Space, Tag, Typography } from 'antd';
import type { ColumnDef } from '@tanstack/react-table';
import type { SqlPreviewCell, SqlPreviewResult } from '../../types/query';
import { BytesText } from '../../components/BytesText';
import { DurationText } from '../../components/DurationText';
import { VirtualDataTable } from '../../components/VirtualDataTable';

/** SQL 预览结果网格属性 */
export interface PreviewResultGridProps {
  /** 强类型预览响应数据 */
  result: SqlPreviewResult | null;
  /** 当前页码 */
  page: number;
  /** 每页行数 */
  pageSize: number;
  /** 翻页回调 */
  onPageChange: (nextPage: number, nextPageSize: number) => void;
}

const CONTRACT_LABELS: Record<string, string> = {
  episode_id: 'episode_id',
  minio_path: 'minio_path',
  bucket: 'bucket',
  minio_prefix: 'minio_prefix',
  task_group: 'task_group',
  parent_dir: 'parent_dir',
  folder_name: 'folder_name',
  local_rel_path: 'local_rel_path',
  expected_size: 'expected_size',
  duration: 'duration',
  dataset_type: 'dataset_type',
};

/** 强类型列+行矩阵虚拟滚动预览区及标准契约检查条 */
export const PreviewResultGrid: React.FC<PreviewResultGridProps> = ({
  result,
  page,
  pageSize,
  onPageChange,
}) => {
  const columns = React.useMemo<ColumnDef<SqlPreviewCell[], string | number | boolean | null>[]>(() => {
    if (!result) return [];
    return result.columns.map((col, idx) => ({
      id: `col_${idx}_${col.name}`,
      header: () => (
        <Space size={4}>
          <span>{col.name}</span>
          {col.contract_role !== 'extra' ? (
            <Tag color="green" style={{ margin: 0, fontSize: 10, lineHeight: '14px' }}>
              {CONTRACT_LABELS[col.contract_role] ?? col.contract_role}
            </Tag>
          ) : null}
        </Space>
      ),
      size:
        col.contract_role === 'minio_path' ||
        col.contract_role === 'minio_prefix' ||
        col.contract_role === 'local_rel_path'
          ? 320
          : col.contract_role === 'parent_dir' || col.contract_role === 'folder_name'
            ? 240
            : 165,
      accessorFn: (row) => (row[idx]?.is_null ? null : row[idx]?.text ?? ''),
      cell: (info) => {
        const val = info.getValue();
        if (val === null) {
          return <span style={{ color: '#bfbfbf' }}>NULL</span>;
        }
        const text = String(val);
        return (
          <span title={text} className={col.contract_role === 'expected_size' || col.contract_role === 'duration' ? 'tabular-nums' : undefined}>
            {text}
          </span>
        );
      },
    }));
  }, [result]);

  if (!result) {
    return (
      <div
        style={{
          height: 360,
          background: '#fff',
          border: '1px dashed #d9d9d9',
          borderRadius: 8,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          color: '#8c8c8c',
        }}
      >
        选择左侧预设模板或编写只读 SELECT 语句，点击「执行预览」查看结果与标准列契约校验
      </div>
    );
  }

  const recognizedRoles = result.columns
    .filter((c) => c.contract_role !== 'extra')
    .map((c) => c.contract_role);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
      <div
        style={{
          display: 'flex',
          flexWrap: 'wrap',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          background: '#fff',
          padding: '8px 12px',
          borderRadius: 6,
          border: '1px solid #f0f0f0',
        }}
      >
        <Space wrap size={6}>
          <Typography.Text strong style={{ fontSize: 12 }}>
            标准列契约：
          </Typography.Text>
          {result.contract_valid ? (
            <Tag color="success">通过（可固化为 SQLite 清单）</Tag>
          ) : (
            <Tag color="error">缺失必填列：{result.missing_required_cols.join('、')}</Tag>
          )}
          {recognizedRoles.map((role, idx) => (
            <Tag key={`${role}_${idx}`} color="blue" style={{ margin: 0 }}>
              {role}
            </Tag>
          ))}
        </Space>

        <Space size={16} style={{ fontSize: 12 }}>
          <span>
            命中：<strong className="tabular-nums">{result.estimated_total_rows.toLocaleString()}</strong> 条
          </span>
          <span>
            预估大小：<strong><BytesText bytes={result.estimated_total_bytes} /></strong>
          </span>
          <span>
            预估时长：<strong><DurationText seconds={result.estimated_duration} /></strong>
          </span>
          <Typography.Text type="secondary" className="tabular-nums">
            耗时 {result.elapsed_ms} ms
          </Typography.Text>
        </Space>
      </div>

      {!result.contract_valid ? (
        <Alert
          type="warning"
          showIcon
          message={`当前 SQL 缺少固化清单必填列：${result.missing_required_cols.join('、')}。请通过 AS 别名输出 episode_id 以及 minio_path（或 bucket + minio_prefix）。`}
        />
      ) : null}

      <VirtualDataTable
        data={result.rows}
        columns={columns}
        height={350}
        emptyText="当前 SQL 查询返回 0 行记录"
      />

      <div style={{ display: 'flex', justifyContent: 'flex-end' }}>
        <Pagination
          size="small"
          current={page}
          pageSize={pageSize}
          total={result.estimated_total_rows}
          pageSizeOptions={[50, 100, 200, 500]}
          showSizeChanger
          showTotal={(t) => `共 ${t.toLocaleString()} 条`}
          onChange={onPageChange}
        />
      </div>
    </div>
  );
};
