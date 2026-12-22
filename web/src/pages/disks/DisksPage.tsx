import React from 'react';
import { Button, Card, Popconfirm, Progress, Space, Table, Tag, Tooltip, message } from 'antd';
import {
  DashboardOutlined,
  DeleteOutlined,
  FolderAddOutlined,
  ReloadOutlined,
  ScanOutlined,
  SettingOutlined,
  WarningOutlined,
} from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { benchmarkDisk, deleteDisk, fetchDisks } from '../../api/diskApi';
import type { RegisteredDiskView } from '../../types/disk';
import { BytesText } from '../../components/BytesText';
import { DetectedVolumesModal } from './DetectedVolumesModal';
import { RegisterManualModal } from './RegisterManualModal';
import { DiskConfigModal } from './DiskConfigModal';

/** 页面 4：跨平台磁盘管理与顺序写测速 */
export const DisksPage: React.FC = () => {
  const [disks, setDisks] = React.useState<RegisteredDiskView[]>([]);
  const [loading, setLoading] = React.useState(false);
  const [benchingUuid, setBenchingUuid] = React.useState('');

  const [scanOpen, setScanOpen] = React.useState(false);
  const [manualOpen, setManualOpen] = React.useState(false);
  const [configDisk, setConfigDisk] = React.useState<RegisteredDiskView | null>(null);

  const loadDisks = React.useCallback(async () => {
    setLoading(true);
    try {
      const list = await fetchDisks();
      setDisks(list);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载已注册磁盘失败');
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void loadDisks();
  }, [loadDisks]);

  const handleBenchmark = async (d: RegisteredDiskView) => {
    setBenchingUuid(d.disk_uuid);
    try {
      const res = await benchmarkDisk(d.disk_uuid, { size_mb: 512 });
      if (res.usb2_warning) {
        message.warning(`${d.label} 实测 ${res.speed_mbps.toFixed(1)} MB/s：${res.warning_message}`, 6);
      } else {
        message.success(`${d.label} 顺序写测速完成：${res.speed_mbps.toFixed(1)} MB/s`);
      }
      await loadDisks();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '顺序写测速失败');
    } finally {
      setBenchingUuid('');
    }
  };

  const handleDelete = async (uuid: string) => {
    try {
      await deleteDisk(uuid);
      message.success('已从台账移除磁盘（盘内已有数据不受影响）');
      await loadDisks();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '移除磁盘失败');
    }
  };

  const columns: ColumnsType<RegisteredDiskView> = [
    {
      title: '备注名 / UUID',
      key: 'label',
      width: 200,
      render: (_, d) => (
        <div>
          <div style={{ fontWeight: 600 }}>{d.label}</div>
          <div className="tabular-nums" style={{ fontSize: 11, color: '#8c8c8c' }}>
            {d.disk_uuid.slice(0, 12)}...
          </div>
        </div>
      ),
    },
    {
      title: '挂载点与数据目录',
      key: 'path',
      width: 220,
      render: (_, d) => (
        <div>
          <Tag>{d.mount_point}</Tag>
          <div style={{ fontSize: 11, color: '#8c8c8c' }}>{d.data_root}</div>
        </div>
      ),
    },
    {
      title: '在线与身份状态',
      key: 'online',
      width: 170,
      render: (_, d) => (
        <Space direction="vertical" size={2}>
          <Space size={4}>
            {d.online ? <Tag color="success">在线可写</Tag> : <Tag color="error">离线</Tag>}
            {d.enabled ? <Tag color="blue">已启用</Tag> : <Tag>已停用</Tag>}
          </Space>
          {!d.online && d.offline_reason ? (
            <span style={{ fontSize: 11, color: '#cf1322' }}>{d.offline_reason}</span>
          ) : null}
        </Space>
      ),
    },
    {
      title: '容量水位 / 预留空间',
      key: 'capacity',
      width: 230,
      render: (_, d) => {
        const usedPct =
          d.total_bytes > 0 ? Math.min(100, Math.round(((d.total_bytes - d.free_bytes) / d.total_bytes) * 100)) : 0;
        return (
          <div>
            <Progress
              percent={usedPct}
              size="small"
              status={usedPct >= 92 ? 'exception' : 'normal'}
            />
            <div style={{ fontSize: 11, color: '#595959' }} className="tabular-nums">
              可用 <BytesText bytes={d.usable_bytes} /> / 剩 <BytesText bytes={d.free_bytes} />（预留{' '}
              <BytesText bytes={d.reserve_bytes} />）
            </div>
          </div>
        );
      },
    },
    {
      title: '单盘并发流',
      dataIndex: 'max_concurrency',
      key: 'max_concurrency',
      width: 95,
      render: (v: number) => <Tag className="tabular-nums">{v} 路</Tag>,
    },
    {
      title: '最近顺序写测速',
      dataIndex: 'last_speed_mbps',
      key: 'last_speed_mbps',
      width: 150,
      render: (v: number) => {
        if (!v || v <= 0) return <span style={{ color: '#8c8c8c' }}>未测速</span>;
        if (v < 100) {
          return (
            <Tooltip title="实测低于 100 MB/s，疑似误插 USB2.0 接口或线缆降速">
              <Tag color="orange" icon={<WarningOutlined />} className="tabular-nums">
                {v.toFixed(1)} MB/s
              </Tag>
            </Tooltip>
          );
        }
        return (
          <Tag color="green" className="tabular-nums">
            {v.toFixed(1)} MB/s
          </Tag>
        );
      },
    },
    {
      title: '操作',
      key: 'actions',
      width: 220,
      fixed: 'right',
      render: (_, d) => (
        <Space size={4}>
          <Button
            size="small"
            icon={<DashboardOutlined />}
            disabled={!d.online}
            loading={benchingUuid === d.disk_uuid}
            onClick={() => void handleBenchmark(d)}
          >
            测速
          </Button>
          <Button size="small" icon={<SettingOutlined />} onClick={() => setConfigDisk(d)}>
            配置
          </Button>
          <Popconfirm
            title="从台账移除该磁盘？（不会删除盘上数据）"
            onConfirm={() => void handleDelete(d.disk_uuid)}
          >
            <Button size="small" danger icon={<DeleteOutlined />} />
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <Card
      size="small"
      title="跨平台 SSD 磁盘台账与顺序写测速"
      extra={
        <Space>
          <Button type="primary" icon={<ScanOutlined />} onClick={() => setScanOpen(true)}>
            扫描系统挂载盘
          </Button>
          <Button icon={<FolderAddOutlined />} onClick={() => setManualOpen(true)}>
            手动添加目录
          </Button>
          <Button icon={<ReloadOutlined />} loading={loading} onClick={() => void loadDisks()}>
            刷新
          </Button>
        </Space>
      }
    >
      <Table
        size="small"
        rowKey="disk_uuid"
        loading={loading}
        columns={columns}
        dataSource={disks}
        scroll={{ x: 1220 }}
        pagination={false}
      />

      <DetectedVolumesModal
        open={scanOpen}
        onClose={() => setScanOpen(false)}
        onRegistered={() => void loadDisks()}
      />
      <RegisterManualModal
        open={manualOpen}
        onClose={() => setManualOpen(false)}
        onRegistered={() => void loadDisks()}
      />
      <DiskConfigModal
        disk={configDisk}
        onClose={() => setConfigDisk(null)}
        onSaved={() => void loadDisks()}
      />
    </Card>
  );
};
