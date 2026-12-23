import React, { useRef } from 'react';
import {
  flexRender,
  getCoreRowModel,
  useReactTable,
  type ColumnDef,
} from '@tanstack/react-table';
import { useVirtualizer } from '@tanstack/react-virtual';
import { Empty } from 'antd';

/** 高性能虚拟滚动表组件属性 */
export interface VirtualDataTableProps<TData> {
  /** 行数据数组 */
  data: TData[];
  /** TanStack 列定义 */
  columns: ColumnDef<TData, string | number | boolean | null>[];
  /** 容器固定高度（px） */
  height?: number;
  /** 固定行高（px） */
  rowHeight?: number;
  /** 空数据文案 */
  emptyText?: string;
}

/** 基于 TanStack Table + Virtual 的固定行高虚拟滚动表格 */
export function VirtualDataTable<TData>({
  data,
  columns,
  height = 380,
  rowHeight = 34,
  emptyText = '暂无数据',
}: VirtualDataTableProps<TData>): React.ReactElement {
  const scrollRef = useRef<HTMLDivElement | null>(null);

  const table = useReactTable({
    data,
    columns,
    getCoreRowModel: getCoreRowModel(),
  });

  const rows = table.getRowModel().rows;
  const rowVirtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => rowHeight,
    overscan: 12,
  });

  const totalWidth = table.getTotalSize();

  if (rows.length === 0) {
    return (
      <div
        className="virtual-table-wrap"
        style={{ height, display: 'flex', alignItems: 'center', justifyContent: 'center' }}
      >
        <Empty description={emptyText} />
      </div>
    );
  }

  const colCount = table.getVisibleLeafColumns().length;

  return (
    <div
      ref={scrollRef}
      className="virtual-table-wrap"
      role="table"
      aria-rowcount={rows.length + 1}
      aria-colcount={colCount}
      style={{ height }}
    >
      <div style={{ minWidth: totalWidth }}>
        <div role="rowgroup">
          {table.getHeaderGroups().map((hg) => (
            <div key={hg.id} className="virtual-table-header" role="row" aria-rowindex={1}>
              {hg.headers.map((header) => (
                <div
                  key={header.id}
                  className="virtual-table-cell"
                  role="columnheader"
                  style={{ width: header.getSize() }}
                >
                  {header.isPlaceholder
                    ? null
                    : flexRender(header.column.columnDef.header, header.getContext())}
                </div>
              ))}
            </div>
          ))}
        </div>

        <div
          role="rowgroup"
          style={{
            height: `${rowVirtualizer.getTotalSize()}px`,
            position: 'relative',
          }}
        >
          {rowVirtualizer.getVirtualItems().map((vRow) => {
            const row = rows[vRow.index];
            return (
              <div
                key={row.id}
                className="virtual-table-row"
                role="row"
                aria-rowindex={vRow.index + 2}
                style={{
                  position: 'absolute',
                  top: 0,
                  left: 0,
                  width: '100%',
                  height: `${vRow.size}px`,
                  transform: `translateY(${vRow.start}px)`,
                }}
              >
                {row.getVisibleCells().map((cell) => (
                  <div
                    key={cell.id}
                    className="virtual-table-cell"
                    role="cell"
                    style={{ width: cell.column.getSize() }}
                  >
                    {flexRender(cell.column.columnDef.cell, cell.getContext())}
                  </div>
                ))}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
