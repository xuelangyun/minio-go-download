import React from 'react';
import { Button, Card, Form, Input, Modal, Popconfirm, Space, Table, Tag, message } from 'antd';
import { DeleteOutlined, EditOutlined, EyeOutlined, ReloadOutlined, RocketOutlined } from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { deleteManifest, fetchManifests, updateManifest } from '../../api/manifestApi';
import type { ManifestSummary } from '../../types/manifest';
import { useAppStore } from '../../stores/appStore';
import { BytesText } from '../../components/BytesText';
import { DurationText } from '../../components/DurationText';
import { ManifestDetailDrawer } from './ManifestDetailDrawer';
import { CreateRunModal } from './CreateRunModal';

interface EditManifestValues {
  name: string;
  description: string;
}

/** 页面 2：SQLite 数据集清单库（1:N 复用中心） */
export const ManifestListPage: React.FC = () => {
  const openDownloadRun = useAppStore((s) => s.openDownloadRun);

  const [items, setItems] = React.useState<ManifestSummary[]>([]);
  const [total, setTotal] = React.useState(0);
  const [page, setPage] = React.useState(1);
  const [pageSize, setPageSize] = React.useState(20);
  const [keyword, setKeyword] = React.useState('');
  const [loading, setLoading] = React.useState(false);

  const [detailId, setDetailId] = React.useState('');
  const [runTarget, setRunTarget] = React.useState<ManifestSummary | null>(null);
  const [editTarget, setEditTarget] = React.useState<ManifestSummary | null>(null);
  const [savingEdit, setSavingEdit] = React.useState(false);
  const [deletingId, setDeletingId] = React.useState('');
  const [editForm] = Form.useForm<EditManifestValues>();

  const loadList = React.useCallback(async () => {
    setLoading(true);
    try {
      const res = await fetchManifests(page, pageSize, keyword);
      setItems(res.items);
      setTotal(res.total);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载清单库失败');
    } finally {
      setLoading(false);
    }
  }, [page, pageSize, keyword]);

  React.useEffect(() => {
    void loadList();
  }, [loadList]);

  const handleSaveEdit = async () => {
    if (!editTarget) return;
    const vals = await editForm.validateFields();
    setSavingEdit(true);
    try {
      await updateManifest(editTarget.manifest_id, {
        name: vals.name.trim(),
        description: (vals.description ?? '').trim(),
      });
      message.success('清单信息已更新');
      setEditTarget(null);
      await loadList();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '更新清单失败');
    } finally {
      setSavingEdit(false);
    }
  };

  const handleDelete = async (manifestId: string) => {
    if (deletingId) return;
    setDeletingId(manifestId);
    try {
      await deleteManifest(manifestId);
      message.success('已删除清单');
      // 删除当前非首页最后一条记录后自动回退上一页，避免出现空白页
      if (items.length === 1 && page > 1) {
        setPage(page - 1);
      } else {
        await loadList();
      }
    } catch (err) {
      message.error(err instanceof Error ? err.message : '删除清单失败');
    } finally {
      setDeletingId('');
    }
  };

  const columns: ColumnsType<ManifestSummary> = [
    {
      title: '清单名称',
      dataIndex: 'name',
      key: 'name',
      width: 220,
      render: (name: string, row) => (
        <div>
          <div style={{ fontWeight: 600 }}>{name}</div>
          {row.description ? (
            <div style={{ fontSize: 12, color: '#8c8c8c' }}>{row.description}</div>
          ) : null}
        </div>
      ),
    },
    {
      title: '来源数据集',
      dataIndex: 'dataset_type',
      key: 'dataset_type',
      width: 120,
      render: (v: string) => <Tag color="blue">{v || 'mixed'}</Tag>,
    },
    {
      title: '条数 / 分组数',
      key: 'counts',
      width: 130,
      render: (_, row) => (
        <span className="tabular-nums">
          {row.total_items.toLocaleString()} 条 / {row.total_groups} 组
        </span>
      ),
    },
    {
      title: '预估总大小',
      dataIndex: 'total_expected_size',
      key: 'total_expected_size',
      width: 120,
      render: (v: number) => <BytesText bytes={v} />,
    },
    {
      title: '预估总时长',
      dataIndex: 'total_duration_sec',
      key: 'total_duration_sec',
      width: 110,
      render: (v: number) => <DurationText seconds={v} />,
    },
    {
      title: '历史下载批次',
      dataIndex: 'run_count',
      key: 'run_count',
      width: 110,
      render: (v: number) => (
        <Tag color={v > 0 ? 'geekblue' : 'default'} className="tabular-nums">
          已复用 {v} 次
        </Tag>
      ),
    },
    {
      title: '创建时间',
      dataIndex: 'created_at',
      key: 'created_at',
      width: 165,
      render: (v: string) => <span className="tabular-nums">{v.replace('T', ' ').slice(0, 19)}</span>,
    },
    {
      title: '操作',
      key: 'actions',
      width: 260,
      fixed: 'right',
      render: (_, row) => (
        <Space size={6}>
          <Button type="primary" size="small" icon={<RocketOutlined />} onClick={() => setRunTarget(row)}>
            发起下载批次
          </Button>
          <Button size="small" icon={<EyeOutlined />} onClick={() => setDetailId(row.manifest_id)}>
            详情
          </Button>
          <Button
            size="small"
            icon={<EditOutlined />}
            onClick={() => {
              setEditTarget(row);
              editForm.setFieldsValue({ name: row.name, description: row.description });
            }}
          />
          <Popconfirm
            title="确认删除该清单及其已终结的历史批次记录？"
            description="若存在运行中、已暂停或无盘挂起的批次，需先在「多盘下载监控」取消或等待完成后再删除。"
            disabled={Boolean(deletingId)}
            onConfirm={() => void handleDelete(row.manifest_id)}
          >
            <Button
              size="small"
              danger
              aria-label={`删除清单 ${row.name}`}
              icon={<DeleteOutlined />}
              loading={deletingId === row.manifest_id}
              disabled={Boolean(deletingId) && deletingId !== row.manifest_id}
            />
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <Card
      size="small"
      title="SQLite 数据集清单库（同一清单支持 1:N 反复烧录新 SSD）"
      extra={
        <Space>
          <Input.Search
            allowClear
            placeholder="搜索清单名称 / 数据集"
            style={{ width: 240 }}
            onSearch={(v) => {
              setKeyword(v);
              setPage(1);
            }}
          />
          <Button icon={<ReloadOutlined />} onClick={() => void loadList()}>
            刷新
          </Button>
        </Space>
      }
    >
      <Table
        size="small"
        rowKey="manifest_id"
        loading={loading}
        columns={columns}
        dataSource={items}
        scroll={{ x: 1180 }}
        pagination={{
          current: page,
          pageSize,
          total,
          showSizeChanger: true,
          showTotal: (t) => `共 ${t} 个清单快照`,
          onChange: (p, s) => {
            setPage(p);
            setPageSize(s);
          },
        }}
      />

      <ManifestDetailDrawer manifestId={detailId} onClose={() => setDetailId('')} />

      <CreateRunModal
        manifest={runTarget}
        onClose={() => setRunTarget(null)}
        onStarted={(runId) => {
          setRunTarget(null);
          openDownloadRun(runId);
        }}
      />

      <Modal
        title="修改清单名称与备注"
        open={Boolean(editTarget)}
        confirmLoading={savingEdit}
        onCancel={() => setEditTarget(null)}
        onOk={() => void handleSaveEdit()}
      >
        <Form form={editForm} layout="vertical">
          <Form.Item label="清单名称" name="name" rules={[{ required: true, message: '请输入清单名称' }]}>
            <Input />
          </Form.Item>
          <Form.Item label="备注说明" name="description">
            <Input.TextArea rows={2} />
          </Form.Item>
        </Form>
      </Modal>
    </Card>
  );
};
