import React from 'react';
import { Button, Collapse, Input, List, Popconfirm, Space, Tag, Tooltip, Typography } from 'antd';
import { DatabaseOutlined, DeleteOutlined, FileTextOutlined, ReloadOutlined } from '@ant-design/icons';
import type { PgTableMeta, SqlTemplate } from '../../types/query';

/** 左侧模板与 PG 元数据浏览器属性 */
export interface TemplateSidebarProps {
  /** SQL 模板列表 */
  templates: SqlTemplate[];
  /** 当前选中模板 ID */
  selectedTemplateId: string;
  /** PG public schema 表与列元数据 */
  tables: PgTableMeta[];
  /** 是否正在刷新表元数据 */
  loadingTables: boolean;
  /** 选中模板回调 */
  onSelectTemplate: (tpl: SqlTemplate) => void;
  /** 删除自定义模板回调 */
  onDeleteTemplate: (templateId: string) => void;
  /** 点击表名或字段名插入编辑器 */
  onInsertToken: (token: string) => void;
  /** 刷新 PG 表元数据 */
  onRefreshTables: () => void;
}

/** 左侧边栏：内置/自定义 SQL 模板 + PG 表与字段树 */
export const TemplateSidebar: React.FC<TemplateSidebarProps> = ({
  templates,
  selectedTemplateId,
  tables,
  loadingTables,
  onSelectTemplate,
  onDeleteTemplate,
  onInsertToken,
  onRefreshTables,
}) => {
  const [tableFilter, setTableFilter] = React.useState('');

  const filteredTables = React.useMemo(() => {
    const kw = tableFilter.trim().toLowerCase();
    if (!kw) return tables;
    return tables.filter(
      (t) =>
        t.name.toLowerCase().includes(kw) ||
        t.columns.some((c) => c.name.toLowerCase().includes(kw)),
    );
  }, [tables, tableFilter]);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12, height: '100%' }}>
      <div className="sidebar-card">
        <div style={{ fontWeight: 600, marginBottom: 8, display: 'flex', alignItems: 'center', gap: 6 }}>
          <FileTextOutlined aria-hidden="true" />
          <span>SQL 模板库</span>
        </div>
        <List
          size="small"
          dataSource={templates}
          style={{ maxHeight: 240, overflowY: 'auto', overscrollBehavior: 'contain' }}
          renderItem={(tpl) => {
            const active = tpl.template_id === selectedTemplateId;
            return (
              <List.Item
                style={{
                  padding: '6px 8px',
                  borderRadius: 6,
                  background: active ? 'var(--surface-active)' : undefined,
                  border: active ? '1px solid var(--border-active)' : '1px solid transparent',
                  marginBottom: 4,
                }}
                actions={
                  tpl.is_builtin
                    ? []
                    : [
                        <Popconfirm
                          key="del"
                          title="确认删除该自定义模板？"
                          onConfirm={(e) => {
                            e?.stopPropagation();
                            onDeleteTemplate(tpl.template_id);
                          }}
                          onCancel={(e) => e?.stopPropagation()}
                        >
                          <Button
                            type="text"
                            danger
                            size="small"
                            aria-label={`删除自定义模板 ${tpl.name}`}
                            icon={<DeleteOutlined />}
                            onClick={(e) => e.stopPropagation()}
                          />
                        </Popconfirm>,
                      ]
                }
              >
                <button
                  type="button"
                  className="sidebar-item-btn"
                  aria-current={active ? 'true' : undefined}
                  onClick={() => onSelectTemplate(tpl)}
                >
                  <Typography.Text ellipsis strong={active} style={{ fontSize: 12, maxWidth: 165 }}>
                    {tpl.name}
                  </Typography.Text>
                  {tpl.is_builtin ? <Tag color="blue" style={{ margin: 0, fontSize: 10 }}>内置</Tag> : null}
                </button>
              </List.Item>
            );
          }}
        />
      </div>

      <div
        className="sidebar-card"
        style={{
          flex: 1,
          minHeight: 240,
          display: 'flex',
          flexDirection: 'column',
        }}
      >
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            marginBottom: 8,
          }}
        >
          <Space size={6}>
            <DatabaseOutlined aria-hidden="true" />
            <span style={{ fontWeight: 600 }}>PG 表与字段</span>
          </Space>
          <Tooltip title="刷新表元数据">
            <Button
              size="small"
              type="text"
              aria-label="刷新 PG 表元数据"
              icon={<ReloadOutlined spin={loadingTables} />}
              onClick={onRefreshTables}
            />
          </Tooltip>
        </div>

        <Input
          size="small"
          aria-label="筛选 PG 表名或字段名"
          placeholder="筛选表名或字段名..."
          allowClear
          value={tableFilter}
          onChange={(e) => setTableFilter(e.target.value)}
          style={{ marginBottom: 8 }}
        />

        <div style={{ flex: 1, overflowY: 'auto', overscrollBehavior: 'contain' }}>
          <Collapse
            size="small"
            ghost
            items={filteredTables.map((tbl) => ({
              key: tbl.name,
              label: (
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 4 }}>
                  <button
                    type="button"
                    className="sidebar-item-btn"
                    style={{ width: 'auto', maxWidth: 145 }}
                    title={`点击插入表名 public.${tbl.name}`}
                    onClick={(e) => {
                      e.stopPropagation();
                      onInsertToken(`public.${tbl.name}`);
                    }}
                  >
                    <Typography.Text ellipsis style={{ fontSize: 12, maxWidth: 145 }}>
                      {tbl.name}
                    </Typography.Text>
                  </button>
                  <Typography.Text type="secondary" className="tabular-nums" style={{ fontSize: 11 }}>
                    ~{tbl.estimated_rows.toLocaleString()}
                  </Typography.Text>
                </div>
              ),
              children: (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 2, paddingLeft: 6 }}>
                  {tbl.columns.map((col) => (
                    <button
                      type="button"
                      key={col.name}
                      className="sidebar-col-btn"
                      onClick={() => onInsertToken(col.name)}
                      title={`点击插入字段 ${col.name}`}
                    >
                      <span>{col.name}</span>
                      <span style={{ color: 'var(--text-secondary)' }}>{col.data_type}</span>
                    </button>
                  ))}
                </div>
              ),
            }))}
          />
        </div>
      </div>
    </div>
  );
};
