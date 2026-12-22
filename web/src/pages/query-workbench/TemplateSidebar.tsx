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
      <div
        style={{
          background: '#fff',
          borderRadius: 8,
          border: '1px solid #f0f0f0',
          padding: 10,
        }}
      >
        <div style={{ fontWeight: 600, marginBottom: 8, display: 'flex', alignItems: 'center', gap: 6 }}>
          <FileTextOutlined />
          <span>SQL 模板库</span>
        </div>
        <List
          size="small"
          dataSource={templates}
          style={{ maxHeight: 240, overflowY: 'auto' }}
          renderItem={(tpl) => {
            const active = tpl.template_id === selectedTemplateId;
            return (
              <List.Item
                onClick={() => onSelectTemplate(tpl)}
                style={{
                  cursor: 'pointer',
                  padding: '6px 8px',
                  borderRadius: 6,
                  background: active ? '#e6f4ff' : undefined,
                  border: active ? '1px solid #91caff' : '1px solid transparent',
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
                            icon={<DeleteOutlined />}
                            onClick={(e) => e.stopPropagation()}
                          />
                        </Popconfirm>,
                      ]
                }
              >
                <div style={{ minWidth: 0, width: '100%' }}>
                  <Space size={4} style={{ width: '100%', justifyContent: 'space-between' }}>
                    <Typography.Text ellipsis strong={active} style={{ fontSize: 12, maxWidth: 165 }}>
                      {tpl.name}
                    </Typography.Text>
                    {tpl.is_builtin ? <Tag color="blue" style={{ margin: 0, fontSize: 10 }}>内置</Tag> : null}
                  </Space>
                </div>
              </List.Item>
            );
          }}
        />
      </div>

      <div
        style={{
          background: '#fff',
          borderRadius: 8,
          border: '1px solid #f0f0f0',
          padding: 10,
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
            <DatabaseOutlined />
            <span style={{ fontWeight: 600 }}>PG 表与字段</span>
          </Space>
          <Tooltip title="刷新表元数据">
            <Button
              size="small"
              type="text"
              icon={<ReloadOutlined spin={loadingTables} />}
              onClick={onRefreshTables}
            />
          </Tooltip>
        </div>

        <Input
          size="small"
          placeholder="筛选表名或字段名..."
          allowClear
          value={tableFilter}
          onChange={(e) => setTableFilter(e.target.value)}
          style={{ marginBottom: 8 }}
        />

        <div style={{ flex: 1, overflowY: 'auto' }}>
          <Collapse
            size="small"
            ghost
            items={filteredTables.map((tbl) => ({
              key: tbl.name,
              label: (
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 4 }}>
                  <Typography.Text
                    ellipsis
                    style={{ fontSize: 12, maxWidth: 145 }}
                    onClick={(e) => {
                      e.stopPropagation();
                      onInsertToken(`public.${tbl.name}`);
                    }}
                  >
                    {tbl.name}
                  </Typography.Text>
                  <Typography.Text type="secondary" className="tabular-nums" style={{ fontSize: 11 }}>
                    ~{tbl.estimated_rows.toLocaleString()}
                  </Typography.Text>
                </div>
              ),
              children: (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 3, paddingLeft: 6 }}>
                  {tbl.columns.map((col) => (
                    <div
                      key={col.name}
                      onClick={() => onInsertToken(col.name)}
                      style={{
                        cursor: 'pointer',
                        display: 'flex',
                        justifyContent: 'space-between',
                        fontSize: 11,
                        padding: '2px 4px',
                        borderRadius: 4,
                      }}
                      title="点击插入字段名"
                    >
                      <span>{col.name}</span>
                      <span style={{ color: '#8c8c8c' }}>{col.data_type}</span>
                    </div>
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
