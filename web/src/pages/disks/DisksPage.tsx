import React from 'react';
import { Button, Card, Popconfirm, Progress, Space, Switch, Table, Tag, Tooltip, message } from 'antd';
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

/** 页面 4：跨平台磁盘台账、实时 IO 监控与顺序写测速 */
export const DisksPage: React.FC = () => {
  const [disks, setDisks] = React.useState<RegisteredDiskView[]>([]);
  const [loading, setLoading] = React.useState(false);
  const [autoRefresh, setAutoRefresh] = React.useState(true);
  const [lastUpdated, setLastUpdated] = React.useState('');
  const [benchingUuid, setBenchingUuid] = React.useState('');

  const [scanOpen, setScanOpen] = React.useState(false);
  const [manualOpen, setManualOpen] = React.useState(false);
  const [configDisk, setConfigDisk] = React.useState<RegisteredDiskView | null>(null);

  const loadDisks = React.useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    try {
      const list = await fetchDisks();
      setDisks(list);
      setLastUpdated(new Date().toLocaleTimeString('zh-CN', { hour12: false }));
    } catch (err) {
      if (!silent) {
        message.error(err instanceof Error ? err.message : '加载已注册磁盘失败');
      }
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void loadDisks(false);
  }, [loadDisks]);

  React.useEffect(() => {
    if (!autoRefresh) return;
    const timer = window.setInterval(() => {
      void loadDisks(true);
    }, 2000);
    return () => window.clearInterval(timer);
  }, [autoRefresh, loadDisks]);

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
      width: 220,
      render: (_, d) => (
        <div>
          <Space size={6} wrap>
            <span style={{ fontWeight: 600 }}>{d.label}</span>
            {d.media_type === 'HDD' ? (
              <Tag color="gold" style={{ marginInlineEnd: 0 }}>机械盘 (HDD)</Tag>
            ) : d.media_type === 'SSD' ? (
              <Tag color="cyan" style={{ marginInlineEnd: 0 }}>固态盘 (SSD)</Tag>
            ) : null}
          </Space>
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
        const lowFree = d.online && d.free_bytes > 0 && d.reserve_bytes > 0 && d.free_bytes < d.reserve_bytes * 2;
        return (
          <div>
            <Progress
              percent={usedPct}
              size="small"
              status={usedPct >= 92 || lowFree ? 'exception' : 'normal'}
            />
            <div style={{ fontSize: 11, color: lowFree ? '#d46b08' : '#595959' }} className="tabular-nums">
              可用 <BytesText bytes={d.usable_bytes} /> / 剩 <BytesText bytes={d.free_bytes} />（预留{' '}
              <BytesText bytes={d.reserve_bytes} />
              {lowFree ? ' · 接近预留水位' : ''}）
            </div>
          </div>
        );
      },
    },
    {
      title: '实时物理 IO（Linux）',
      key: 'io',
      width: 210,
      render: (_, d) => {
        if (!d.online) return <span style={{ color: '#8c8c8c', fontSize: 12 }}>磁盘离线</span>;
        const io = d.io;
        if (!io?.supported) {
          return <span style={{ color: '#8c8c8c', fontSize: 12 }}>当前系统不支持块 IO 采样</span>;
        }
        const utilColor = io.util_pct >= 90 ? '#fa541c' : io.util_pct >= 50 ? '#1677ff' : '#52c41a';
        const stateText =
          io.util_pct >= 90 ? '磁头满载' : io.util_pct >= 50 ? '正常忙碌' : io.util_pct >= 5 ? 'IO 充裕' : '空闲';
        return (
          <div className="tabular-nums" style={{ fontSize: 11 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between' }}>
              <span>
                {io.device_name} · 繁忙 <strong>{io.util_pct.toFixed(1)}%</strong>
              </span>
              <span style={{ color: utilColor, fontWeight: 600 }}>{stateText}</span>
            </div>
            <Progress percent={Math.round(io.util_pct)} size="small" showInfo={false} strokeColor={utilColor} />
            <div style={{ color: 'var(--text-secondary)' }}>
              写 {io.write_mbps.toFixed(1)} MB/s · 延迟 {io.write_await_ms.toFixed(1)} ms · 队列 {io.in_flight}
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
      render: (v: number, d) => {
        if (!v || v <= 0) return <span style={{ color: '#8c8c8c' }}>未测速</span>;
        const isHDD = d.media_type === 'HDD';
        const warnThreshold = isHDD ? 50 : 100;
        if (v < warnThreshold) {
          const tip = isHDD
            ? '实测机械盘低于 50 MB/s，疑似接口降速、SMR 缓外或存在后台 I/O 干扰（如 ext4lazyinit）'
            : '实测低于 100 MB/s，疑似误插 USB2.0 接口或线缆降速';
          return (
            <Tooltip title={tip}>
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
      title={
        <Space wrap>
          <span>跨平台磁盘台账、实时 IO 与顺序写测速</span>
          {lastUpdated ? (
            <Tag color="blue" className="tabular-nums" style={{ fontWeight: 400 }}>
              更新于 {lastUpdated}
            </Tag>
          ) : null}
        </Space>
      }
      extra={
        <Space wrap>
          <Space size={4}>
            <span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>自动刷新 (2s)</span>
            <Switch size="small" checked={autoRefresh} onChange={setAutoRefresh} />
          </Space>
          <Button type="primary" icon={<ScanOutlined />} onClick={() => setScanOpen(true)}>
            扫描系统挂载盘
          </Button>
          <Button icon={<FolderAddOutlined />} onClick={() => setManualOpen(true)}>
            手动添加目录
          </Button>
          <Button icon={<ReloadOutlined />} loading={loading} onClick={() => void loadDisks(false)}>
            立即刷新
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
        scroll={{ x: 1420 }}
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
