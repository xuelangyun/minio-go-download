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
import { analyzeDiskIO } from '../../components/diskIOStatus';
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
  const inFlightRef = React.useRef(false);
  const benchingRef = React.useRef('');
  benchingRef.current = benchingUuid;

  const loadDisks = React.useCallback(async (silent = false) => {
    if (silent && (inFlightRef.current || document.hidden || benchingRef.current !== '')) {
      return;
    }
    inFlightRef.current = true;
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
      inFlightRef.current = false;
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

  const handleBenchmark = React.useCallback(
    async (d: RegisteredDiskView) => {
      setBenchingUuid(d.disk_uuid);
      try {
        const res = await benchmarkDisk(d.disk_uuid, { size_mb: 512 });
        if (res.usb2_warning) {
          message.warning(`${d.label} 实测 ${res.speed_mbps.toFixed(1)} MB/s：${res.warning_message}`, 6);
        } else {
          message.success(`${d.label} 顺序写测速完成：${res.speed_mbps.toFixed(1)} MB/s`);
        }
        await loadDisks(false);
      } catch (err) {
        message.error(err instanceof Error ? err.message : '顺序写测速失败');
      } finally {
        setBenchingUuid('');
      }
    },
    [loadDisks],
  );

  const handleDelete = React.useCallback(
    async (uuid: string) => {
      try {
        await deleteDisk(uuid);
        message.success('已从台账移除磁盘（盘内已有数据不受影响）');
        await loadDisks(false);
      } catch (err) {
        message.error(err instanceof Error ? err.message : '移除磁盘失败');
      }
    },
    [loadDisks],
  );

  const columns = React.useMemo<ColumnsType<RegisteredDiskView>>(
    () => [
      {
        title: '磁盘',
        key: 'label',
        width: 170,
        render: (_, d) => (
          <div>
            <Space size={6} wrap>
              <span style={{ fontWeight: 600 }}>{d.label}</span>
              {d.media_type === 'HDD' ? (
                <Tag color="gold" style={{ marginInlineEnd: 0 }}>机械盘</Tag>
              ) : d.media_type === 'SSD' ? (
                <Tag color="cyan" style={{ marginInlineEnd: 0 }}>固态盘</Tag>
              ) : null}
            </Space>
            <div className="tabular-nums" style={{ fontSize: 11, color: '#8c8c8c' }} title={d.disk_uuid}>
              {d.disk_uuid.slice(0, 12)}...
            </div>
          </div>
        ),
      },
      {
        title: '挂载路径',
        key: 'path',
        width: 190,
        render: (_, d) => (
          <div>
            <Tag style={{ marginInlineEnd: 0 }}>{d.mount_point}</Tag>
            <div style={{ fontSize: 11, color: '#8c8c8c', marginTop: 2 }}>{d.data_root}</div>
          </div>
        ),
      },
      {
        title: '状态',
        key: 'online',
        width: 145,
        render: (_, d) => (
          <Space direction="vertical" size={2}>
            <Space size={4}>
              {d.online ? <Tag color="success" style={{ marginInlineEnd: 0 }}>在线</Tag> : <Tag color="error" style={{ marginInlineEnd: 0 }}>离线</Tag>}
              {d.enabled ? <Tag color="blue" style={{ marginInlineEnd: 0 }}>已启用</Tag> : <Tag style={{ marginInlineEnd: 0 }}>停用</Tag>}
            </Space>
            {!d.online && d.offline_reason ? (
              <span style={{ fontSize: 11, color: '#cf1322' }}>{d.offline_reason}</span>
            ) : null}
          </Space>
        ),
      },
      {
        title: '空间水位',
        key: 'capacity',
        width: 205,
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
                可用 <BytesText bytes={d.usable_bytes} /> / 剩 <BytesText bytes={d.free_bytes} />
                {lowFree ? ' · 接近预留' : ''}
              </div>
            </div>
          );
        },
      },
      {
        title: '实时 IO',
        key: 'io',
        width: 195,
        render: (_, d) => {
          if (!d.online) return <span style={{ color: '#8c8c8c', fontSize: 12 }}>离线</span>;
          const io = d.io;
          const ioAnalysis = analyzeDiskIO(io, d.media_type);
          if (!io || !ioAnalysis.supported) {
            return <span style={{ color: '#8c8c8c', fontSize: 12 }}>不支持块 IO 采样</span>;
          }
          return (
            <div className="tabular-nums" style={{ fontSize: 11 }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', gap: 6 }}>
                <span>
                  {io.device_name} · <strong>{io.util_pct.toFixed(1)}%</strong>
                </span>
                <Tooltip title={ioAnalysis.tooltip}>
                  <span style={{ color: ioAnalysis.color, fontWeight: 600, cursor: 'help' }}>
                    {ioAnalysis.label}
                  </span>
                </Tooltip>
              </div>
              <Progress percent={Math.round(io.util_pct)} size="small" showInfo={false} strokeColor={ioAnalysis.color} />
              <div style={{ color: 'var(--text-secondary)' }}>
                写 {io.write_mbps.toFixed(1)} MB/s ·{' '}
                <span style={{ color: ioAnalysis.highLatency ? '#fa541c' : undefined }}>
                  {io.write_await_ms.toFixed(1)} ms
                </span>{' '}
                · Q{io.in_flight}
              </div>
            </div>
          );
        },
      },
      {
        title: '并发 / 测速',
        key: 'conc_speed',
        width: 145,
        render: (_, d) => {
          const v = d.last_speed_mbps;
          const isHDD = d.media_type === 'HDD';
          const warnThreshold = isHDD ? 50 : 100;
          const speedTag =
            !v || v <= 0 ? (
              <span style={{ color: '#8c8c8c', fontSize: 12 }}>未测速</span>
            ) : v < warnThreshold ? (
              <Tooltip
                title={
                  isHDD
                    ? '实测机械盘低于 50 MB/s，疑似接口降速、SMR 缓外或后台 I/O 干扰'
                    : '实测低于 100 MB/s，疑似误插 USB2.0 接口或线缆降速'
                }
              >
                <Tag color="orange" icon={<WarningOutlined />} className="tabular-nums" style={{ marginInlineEnd: 0 }}>
                  {v.toFixed(0)} MB/s
                </Tag>
              </Tooltip>
            ) : (
              <Tag color="green" className="tabular-nums" style={{ marginInlineEnd: 0 }}>
                {v.toFixed(0)} MB/s
              </Tag>
            );
          return (
            <Space size={4} wrap>
              <Tag className="tabular-nums" style={{ marginInlineEnd: 0 }}>
                {d.max_concurrency} 路
              </Tag>
              {speedTag}
            </Space>
          );
        },
      },
      {
        title: '操作',
        key: 'actions',
        width: 175,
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
    ],
    [benchingUuid, handleBenchmark, handleDelete],
  );

  return (
    <Card
      size="small"
      title={
        <Space wrap size={8}>
          <span>磁盘台账与实时 IO</span>
          {lastUpdated ? (
            <Tag color="blue" className="tabular-nums" style={{ fontWeight: 400, marginInlineEnd: 0 }}>
              {lastUpdated}
            </Tag>
          ) : null}
        </Space>
      }
      extra={
        <Space wrap size={8}>
          <Space size={4}>
            <span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>自动刷新</span>
            <Switch size="small" checked={autoRefresh} onChange={setAutoRefresh} />
          </Space>
          <Button type="primary" icon={<ScanOutlined />} onClick={() => setScanOpen(true)}>
            扫描挂载盘
          </Button>
          <Button icon={<FolderAddOutlined />} onClick={() => setManualOpen(true)}>
            手动添加
          </Button>
          <Button icon={<ReloadOutlined />} loading={loading} onClick={() => void loadDisks(false)}>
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
        scroll={{ x: 1120 }}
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
