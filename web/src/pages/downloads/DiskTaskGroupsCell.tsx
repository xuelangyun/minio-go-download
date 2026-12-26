import React from 'react';
import { Input, Popover, Tag } from 'antd';
import type { DiskTaskGroupStat } from '../../types/download';
import { formatBytes } from '../../components/BytesText';

export interface DiskTaskGroupsCellProps {
  /** 磁盘显示名称（用于弹层标题） */
  diskLabel: string;
  /** 本盘承接的 task_group 列表（按预估字节降序） */
  groups?: DiskTaskGroupStat[];
  /** 展示形态：table 为表格单元格，card 为卡片内单行条 */
  mode?: 'table' | 'card';
}

/** 弹层内的完整任务组列表（仅在 Popover 打开时挂载，避免关闭状态下渲染大量 DOM） */
const TaskGroupPopoverContent: React.FC<{
  groups: DiskTaskGroupStat[];
}> = React.memo(({ groups }) => {
  const [kw, setKw] = React.useState('');
  const filtered = React.useMemo(() => {
    const q = kw.trim().toLowerCase();
    if (!q) return groups;
    return groups.filter((g) => g.task_group.toLowerCase().includes(q));
  }, [groups, kw]);

  return (
    <div style={{ width: 360, maxWidth: '72vw', display: 'flex', flexDirection: 'column', gap: 8 }}>
      {groups.length > 8 ? (
        <Input
          size="small"
          allowClear
          placeholder={`搜索 task_group（共 ${groups.length} 组）`}
          value={kw}
          onChange={(e) => setKw(e.target.value)}
        />
      ) : null}
      <div
        className="tabular-nums"
        style={{
          maxHeight: 260,
          overflowY: 'auto',
          display: 'flex',
          flexDirection: 'column',
          gap: 4,
          paddingRight: 2,
        }}
      >
        {filtered.length === 0 ? (
          <div style={{ fontSize: 12, color: 'var(--text-secondary)', padding: '8px 0', textAlign: 'center' }}>
            无匹配任务组
          </div>
        ) : (
          filtered.map((g) => (
            <div
              key={g.task_group}
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 10,
                padding: '4px 6px',
                borderRadius: 4,
                background: 'var(--surface-muted)',
                fontSize: 12,
                lineHeight: 1.35,
              }}
            >
              <span
                title={g.task_group}
                style={{
                  minWidth: 0,
                  flex: '1 1 auto',
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                  color: 'var(--text-primary)',
                  fontWeight: 500,
                }}
              >
                {g.task_group}
              </span>
              <span style={{ flexShrink: 0, whiteSpace: 'nowrap', fontSize: 11, color: 'var(--text-secondary)' }}>
                {g.item_count.toLocaleString()} 条
                {g.expected_bytes > 0 ? ` · ${formatBytes(g.expected_bytes)}` : ''}
              </span>
            </div>
          ))
        )}
      </div>
    </div>
  );
});

/**
 * 单盘 task_group 紧凑展示组件：
 * - 不订阅 500ms SSE，零高频重渲染；
 * - 固定单行高度 + 省略截断 + `+N` 徽章，防止多个 task_group 撑乱表格或卡片高度；
 * - 悬停或点击弹出懒渲染 Popover 查看完整列表与每组条数/体积。
 */
export const DiskTaskGroupsCell: React.FC<DiskTaskGroupsCellProps> = React.memo(
  ({ diskLabel, groups, mode = 'table' }) => {
    const list = groups ?? [];

    if (list.length === 0) {
      if (mode === 'card') {
        return (
          <div className="disk-card-taskgroups">
            <span className="disk-card-taskgroups-label">包含任务</span>
            <span style={{ fontSize: 11, color: 'var(--text-secondary)' }}>暂无分配任务</span>
          </div>
        );
      }
      return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>;
    }

    const first = list[0];
    const restCount = list.length - 1;

    const triggerContent = (
      <div
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: 4,
          minWidth: 0,
          maxWidth: '100%',
          overflow: 'hidden',
          cursor: 'pointer',
        }}
      >
        <Tag
          style={{
            marginInlineEnd: 0,
            maxWidth: restCount > 0 ? (mode === 'card' ? 175 : 138) : mode === 'card' ? 220 : 178,
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
            fontSize: 11,
            lineHeight: '18px',
            paddingInline: 6,
          }}
        >
          {first.task_group}
        </Tag>
        {restCount > 0 ? (
          <Tag
            color="blue"
            className="tabular-nums"
            style={{
              marginInlineEnd: 0,
              flexShrink: 0,
              fontSize: 11,
              lineHeight: '18px',
              paddingInline: 5,
            }}
          >
            +{restCount}
          </Tag>
        ) : null}
      </div>
    );

    const popover = (
      <Popover
        trigger={['hover', 'click']}
        placement="topLeft"
        destroyTooltipOnHide
        title={
          <span style={{ fontSize: 12 }}>
            {diskLabel} · 包含 {list.length} 个任务组
          </span>
        }
        content={<TaskGroupPopoverContent groups={list} />}
      >
        {triggerContent}
      </Popover>
    );

    if (mode === 'card') {
      return (
        <div className="disk-card-taskgroups">
          <span className="disk-card-taskgroups-label">包含任务 ({list.length})</span>
          <div style={{ minWidth: 0, flex: '1 1 auto', display: 'flex', justifyContent: 'flex-end', overflow: 'hidden' }}>
            {popover}
          </div>
        </div>
      );
    }

    return (
      <div style={{ display: 'flex', alignItems: 'center', maxWidth: 184, overflow: 'hidden' }}>
        {popover}
      </div>
    );
  },
);
