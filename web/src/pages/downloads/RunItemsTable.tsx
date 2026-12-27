import React from 'react';
import { Button, Input, Select, Space, Table, Tag, Tooltip, message } from 'antd';
import { RedoOutlined, ReloadOutlined } from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { fetchDownloadRunItems, retryFailedRunItems } from '../../api/downloadApi';
import type { DownloadRunDisk, DownloadRunItemView } from '../../types/download';
import { BytesText } from '../../components/BytesText';
import { StatusTag } from '../../components/StatusTag';

/** 批次明细表属性 */
export interface RunItemsTableProps {
  /** 批次 ID */
  runId: string;
  /** 绑定磁盘列表（用于下拉筛选） */
  disks: DownloadRunDisk[];
  /** 外部递增触发明细表刷新（如移出盘或重分配后） */
  refreshKey?: number;
  /** 重试失败触发后的刷新回调 */
  onRetried: () => void;
}

/** 支持按状态/所属 SSD/关键字筛选与一键重试失败项的下载明细表（React.memo 隔离 500ms 遥测重渲染） */
export const RunItemsTable: React.FC<RunItemsTableProps> = React.memo(({ runId, disks, refreshKey = 0, onRetried }) => {
  const [items, setItems] = React.useState<DownloadRunItemView[]>([]);
  const [total, setTotal] = React.useState(0);
  const [page, setPage] = React.useState(1);
  const [pageSize, setPageSize] = React.useState(50);
  const [status, setStatus] = React.useState('');
  const [diskUuid, setDiskUuid] = React.useState('');
  const [keyword, setKeyword] = React.useState('');
  const [loading, setLoading] = React.useState(false);
  const [retrying, setRetrying] = React.useState(false);

  const loadItems = React.useCallback(async () => {
    if (!runId) return;
    setLoading(true);
    try {
      const res = await fetchDownloadRunItems(runId, {
        page,
        page_size: pageSize,
        status,
        disk_uuid: diskUuid,
        keyword,
      });
      setItems(res.items);
      setTotal(res.total);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载批次明细失败');
    } finally {
      setLoading(false);
    }
  }, [runId, page, pageSize, status, diskUuid, keyword]);

  React.useEffect(() => {
    setPage(1);
  }, [runId]);

  React.useEffect(() => {
    if (diskUuid && diskUuid !== '__UNASSIGNED__' && !disks.some((d) => d.disk_uuid === diskUuid)) {
      setDiskUuid('');
      setPage(1);
    }
  }, [disks, diskUuid]);

  React.useEffect(() => {
    void loadItems();
  }, [loadItems, refreshKey]);

  const handleRetryFailed = async () => {
    setRetrying(true);
    try {
      const res = await retryFailedRunItems(runId);
      if (res.auto_started === false) {
        message.success(`已将 ${res.retried_count} 条失败记录重置为排队待下载（当前批次保持暂停，恢复运行后开始下载）`);
      } else {
        message.success(`已将 ${res.retried_count} 条失败记录重新加入下载队列`);
      }
      onRetried();
      await loadItems();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '重试失败项失败');
    } finally {
      setRetrying(false);
    }
  };

  const columns: ColumnsType<DownloadRunItemView> = [
    { title: '业务 ID (episode_id)', dataIndex: 'episode_id', key: 'episode_id', width: 150, ellipsis: true },
    { title: '文件夹名 (folder_name)', dataIndex: 'folder_name', key: 'folder_name', width: 210, ellipsis: true },
    {
      title: '状态',
      dataIndex: 'status',
      key: 'status',
      width: 110,
      render: (s: string) => <StatusTag status={s} />,
    },
    {
      title: '所属 SSD',
      dataIndex: 'assigned_disk_label',
      key: 'assigned_disk_label',
      width: 250,
      render: (lbl: string, row) => {
        if (!lbl) {
          return <Tag style={{ marginInlineEnd: 0 }}>待分配</Tag>;
        }
        const text = row.reassign_count > 0 ? `${lbl} (切盘x${row.reassign_count})` : lbl;
        return (
          <Tooltip title={text}>
            <Tag
              color={row.reassign_count > 0 ? 'orange' : 'blue'}
              style={{
                maxWidth: '100%',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                verticalAlign: 'bottom',
                marginInlineEnd: 0,
              }}
            >
              {text}
            </Tag>
          </Tooltip>
        );
      },
    },
    { title: '最终本地相对路径', dataIndex: 'local_rel_path', key: 'local_rel_path', width: 280, ellipsis: true },
    {
      title: '文件数',
      dataIndex: 'file_count',
      key: 'file_count',
      width: 80,
      render: (v: number) => <span className="tabular-nums">{v}</span>,
    },
    {
      title: '实际 / 预估大小',
      key: 'size',
      width: 170,
      render: (_, row) => (
        <span className="tabular-nums">
          <BytesText bytes={row.actual_bytes} /> / <BytesText bytes={row.expected_bytes} />
        </span>
      ),
    },
    {
      title: '错误信息',
      dataIndex: 'error_msg',
      key: 'error_msg',
      ellipsis: true,
      render: (err: string) =>
        err ? (
          <Tooltip title={err}>
            <span style={{ color: '#cf1322' }}>{err}</span>
          </Tooltip>
        ) : (
          '-'
        ),
    },
  ];

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', flexWrap: 'wrap', gap: 8 }}>
        <Space wrap>
          <Select
            size="small"
            allowClear
            placeholder="全部状态"
            style={{ width: 135 }}
            value={status || undefined}
            options={[
              { label: '排队中 (PENDING)', value: 'PENDING' },
              { label: '下载中 (DOWNLOADING)', value: 'DOWNLOADING' },
              { label: '已完成 (COMPLETED)', value: 'COMPLETED' },
              { label: '空目录跳过', value: 'SKIPPED_EMPTY' },
              { label: '失败 (FAILED)', value: 'FAILED' },
            ]}
            onChange={(v) => {
              setStatus(v ?? '');
              setPage(1);
            }}
          />
          <Select
            size="small"
            allowClear
            placeholder="全部磁盘"
            style={{ width: 240 }}
            popupMatchSelectWidth={false}
            value={diskUuid || undefined}
            options={[
              { label: '待分配（未归属磁盘）', value: '__UNASSIGNED__' },
              ...disks.map((d) => ({ label: d.label, value: d.disk_uuid })),
            ]}
            onChange={(v) => {
              setDiskUuid(v ?? '');
              setPage(1);
            }}
          />
          <Input.Search
            size="small"
            allowClear
            placeholder="搜索 episode_id / 路径 / 错误"
            style={{ width: 240 }}
            onSearch={(v) => {
              setKeyword(v);
              setPage(1);
            }}
          />
        </Space>

        <Space>
          <Button
            size="small"
            icon={<RedoOutlined />}
            loading={retrying}
            onClick={() => void handleRetryFailed()}
          >
            一键重试失败项
          </Button>
          <Button size="small" icon={<ReloadOutlined />} loading={loading} onClick={() => void loadItems()}>
            刷新明细
          </Button>
        </Space>
      </div>

      <Table
        size="small"
        rowKey="id"
        loading={loading}
        columns={columns}
        dataSource={items}
        scroll={{ x: 1280 }}
        pagination={{
          current: page,
          pageSize,
          total,
          showSizeChanger: true,
          showTotal: (t) => `共 ${t.toLocaleString()} 条`,
          onChange: (p, s) => {
            setPage(p);
            setPageSize(s);
          },
        }}
      />
    </div>
  );
});
