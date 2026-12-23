import React from 'react';
import { Descriptions, Drawer, Input, Select, Space, Table, Tag, Typography, message } from 'antd';
import type { ColumnsType } from 'antd/es/table';
import { fetchManifestDetail, fetchManifestItems } from '../../api/manifestApi';
import type { ManifestDetail, ManifestGroupStat, ManifestItem } from '../../types/manifest';
import { BytesText } from '../../components/BytesText';
import { DurationText } from '../../components/DurationText';

/** 清单详情抽屉属性 */
export interface ManifestDetailDrawerProps {
  /** 清单 ID（为空时关闭抽屉） */
  manifestId: string;
  /** 关闭回调 */
  onClose: () => void;
}

/** 展示清单 task_group 分布汇总与明细分页的抽屉 */
export const ManifestDetailDrawer: React.FC<ManifestDetailDrawerProps> = ({ manifestId, onClose }) => {
  const [detail, setDetail] = React.useState<ManifestDetail | null>(null);
  const [items, setItems] = React.useState<ManifestItem[]>([]);
  const [total, setTotal] = React.useState(0);
  const [page, setPage] = React.useState(1);
  const [pageSize, setPageSize] = React.useState(50);
  const [taskGroup, setTaskGroup] = React.useState('');
  const [keyword, setKeyword] = React.useState('');
  const [loading, setLoading] = React.useState(false);

  const loadDetail = React.useCallback(async () => {
    if (!manifestId) return;
    try {
      const d = await fetchManifestDetail(manifestId);
      setDetail(d);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载清单详情失败');
    }
  }, [manifestId]);

  const loadItems = React.useCallback(async () => {
    if (!manifestId) return;
    setLoading(true);
    try {
      const res = await fetchManifestItems(manifestId, page, pageSize, taskGroup, keyword);
      setItems(res.items);
      setTotal(res.total);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载清单明细失败');
    } finally {
      setLoading(false);
    }
  }, [manifestId, page, pageSize, taskGroup, keyword]);

  React.useEffect(() => {
    if (manifestId) {
      setPage(1);
      setTaskGroup('');
      setKeyword('');
      void loadDetail();
    }
  }, [manifestId, loadDetail]);

  React.useEffect(() => {
    if (manifestId) {
      void loadItems();
    }
  }, [manifestId, loadItems]);

  const groupColumns: ColumnsType<ManifestGroupStat> = [
    { title: '任务分组 (task_group)', dataIndex: 'task_group', key: 'task_group', ellipsis: true },
    {
      title: '条数',
      dataIndex: 'item_count',
      key: 'item_count',
      width: 90,
      render: (v: number) => <span className="tabular-nums">{v.toLocaleString()}</span>,
    },
    {
      title: '预估大小',
      dataIndex: 'expected_bytes',
      key: 'expected_bytes',
      width: 120,
      render: (v: number) => <BytesText bytes={v} />,
    },
    {
      title: '预估时长',
      dataIndex: 'duration_sec',
      key: 'duration_sec',
      width: 110,
      render: (v: number) => <DurationText seconds={v} />,
    },
  ];

  const itemColumns: ColumnsType<ManifestItem> = [
    { title: '业务 ID (episode_id)', dataIndex: 'episode_id', key: 'episode_id', width: 150, ellipsis: true },
    { title: '文件夹名 (folder_name)', dataIndex: 'folder_name', key: 'folder_name', width: 220, ellipsis: true },
    {
      title: '父级目录 (parent_dir)',
      dataIndex: 'parent_dir',
      key: 'parent_dir',
      width: 170,
      ellipsis: true,
      render: (v: string) => v || <Typography.Text type="secondary">（根目录）</Typography.Text>,
    },
    { title: '最终本地相对路径', dataIndex: 'local_rel_path', key: 'local_rel_path', width: 260, ellipsis: true },
    { title: '亲和分组', dataIndex: 'task_group', key: 'task_group', width: 130, ellipsis: true },
    { title: '桶名', dataIndex: 'bucket', key: 'bucket', width: 120, render: (b: string) => <Tag>{b}</Tag> },
    { title: 'MinIO 前缀', dataIndex: 'minio_prefix', key: 'minio_prefix', width: 240, ellipsis: true },
    {
      title: '预估大小',
      dataIndex: 'expected_size',
      key: 'expected_size',
      width: 110,
      render: (v: number) => <BytesText bytes={v} />,
    },
  ];

  return (
    <Drawer
      title={detail ? `清单详情：${detail.name}` : '清单详情'}
      width={1060}
      open={Boolean(manifestId)}
      onClose={onClose}
    >
      {detail ? (
        <Space direction="vertical" size={16} style={{ width: '100%' }}>
          <Descriptions bordered size="small" column={3}>
            <Descriptions.Item label="数据集">{detail.dataset_type || '-'}</Descriptions.Item>
            <Descriptions.Item label="总条数">
              <span className="tabular-nums">{detail.total_items.toLocaleString()}</span>
            </Descriptions.Item>
            <Descriptions.Item label="任务分组数">
              <span className="tabular-nums">{detail.total_groups}</span>
            </Descriptions.Item>
            <Descriptions.Item label="预估总大小">
              <BytesText bytes={detail.total_expected_size} />
            </Descriptions.Item>
            <Descriptions.Item label="预估总时长">
              <DurationText seconds={detail.total_duration_sec} />
            </Descriptions.Item>
            <Descriptions.Item label="历史下载批次数">
              <span className="tabular-nums">{detail.run_count}</span>
            </Descriptions.Item>
          </Descriptions>

          <div>
            <Typography.Title level={5} style={{ marginTop: 0 }}>
              task_group 分组分布
            </Typography.Title>
            <Table
              size="small"
              rowKey="task_group"
              columns={groupColumns}
              dataSource={detail.groups}
              pagination={{ pageSize: 6, hideOnSinglePage: true }}
            />
          </div>

          <div>
            <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 8 }}>
              <Typography.Title level={5} style={{ margin: 0 }}>
                清单明细快照
              </Typography.Title>
              <Space>
                <Select
                  size="small"
                  allowClear
                  placeholder="按 task_group 筛选"
                  style={{ width: 200 }}
                  value={taskGroup || undefined}
                  options={detail.groups.map((g) => ({ label: g.task_group, value: g.task_group }))}
                  onChange={(v) => {
                    setTaskGroup(v ?? '');
                    setPage(1);
                  }}
                />
                <Input.Search
                  size="small"
                  allowClear
                  placeholder="搜索 ID / 文件夹名 / 路径"
                  style={{ width: 220 }}
                  onSearch={(v) => {
                    setKeyword(v);
                    setPage(1);
                  }}
                />
              </Space>
            </div>
            <Table
              size="small"
              rowKey="id"
              loading={loading}
              columns={itemColumns}
              dataSource={items}
              scroll={{ x: 1380 }}
              pagination={{
                current: page,
                pageSize,
                total,
                showSizeChanger: true,
                onChange: (p, s) => {
                  setPage(p);
                  setPageSize(s);
                },
              }}
            />
          </div>
        </Space>
      ) : null}
    </Drawer>
  );
};
