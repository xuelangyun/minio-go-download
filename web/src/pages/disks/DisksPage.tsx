import React from 'react';
import {
  Alert,
  Button,
  Card,
  Popconfirm,
  Progress,
  Select,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  message,
} from 'antd';
import {
  DashboardOutlined,
  DeleteOutlined,
  FolderAddOutlined,
  ReloadOutlined,
  ScanOutlined,
  SettingOutlined,
  ThunderboltOutlined,
  WarningOutlined,
} from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { benchmarkDisk, benchmarkDisksBatch, deleteDisk, fetchDisks } from '../../api/diskApi';
import type { DiskBatchBenchmarkResult, RegisteredDiskView } from '../../types/disk';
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
  const [benchSizeMB, setBenchSizeMB] = React.useState<number>(1024);
  const [benchingUuids, setBenchingUuids] = React.useState<string[]>([]);
  const [batchBenching, setBatchBenching] = React.useState(false);
  const [selectedRowKeys, setSelectedRowKeys] = React.useState<React.Key[]>([]);
  const [batchResult, setBatchResult] = React.useState<DiskBatchBenchmarkResult | null>(null);

  const [scanOpen, setScanOpen] = React.useState(false);
  const [manualOpen, setManualOpen] = React.useState(false);
  const [configDisk, setConfigDisk] = React.useState<RegisteredDiskView | null>(null);
  const inFlightRef = React.useRef(false);
  const benchingActiveRef = React.useRef(false);
  benchingActiveRef.current = benchingUuids.length > 0 || batchBenching;

  const loadDisks = React.useCallback(async (silent = false) => {
    if (silent && (inFlightRef.current || document.hidden || benchingActiveRef.current)) {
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
      setBenchingUuids((prev) => (prev.includes(d.disk_uuid) ? prev : [...prev, d.disk_uuid]));
      try {
        const res = await benchmarkDisk(d.disk_uuid, { size_mb: benchSizeMB });
        const modeTag = res.direct_io ? '直写' : '滑窗同步';
        const steadyText =
          res.steady_speed_mbps && res.steady_speed_mbps > 0
            ? `，稳态 ${res.steady_speed_mbps.toFixed(1)} MB/s`
            : '';
        if (res.usb2_warning) {
          message.warning(
            `${d.label} [${modeTag}] 实测 ${res.speed_mbps.toFixed(1)} MB/s${steadyText}：${res.warning_message}`,
            6,
          );
        } else {
          message.success(`${d.label} [${modeTag}] 顺序写 ${res.speed_mbps.toFixed(1)} MB/s${steadyText}`);
        }
        await loadDisks(false);
      } catch (err) {
        message.error(err instanceof Error ? err.message : '顺序写测速失败');
      } finally {
        setBenchingUuids((prev) => prev.filter((id) => id !== d.disk_uuid));
      }
    },
    [benchSizeMB, loadDisks],
  );

  const handleBatchBenchmark = React.useCallback(async () => {
    const onlineUuids = disks.filter((d) => d.online).map((d) => d.disk_uuid);
    const chosen = selectedRowKeys
      .map((k) => String(k))
      .filter((id) => onlineUuids.includes(id));
    const targets = chosen.length > 0 ? chosen : onlineUuids;
    if (targets.length === 0) {
      message.warning('当前没有在线可测速的磁盘');
      return;
    }
    setBatchBenching(true);
    setBenchingUuids((prev) => Array.from(new Set([...prev, ...targets])));
    try {
      const res = await benchmarkDisksBatch({ disk_uuids: targets, size_mb: benchSizeMB });
      setBatchResult(res);
      if (res.bottleneck_warning) {
        message.warning(res.summary_message, 7);
      } else {
        message.success(res.summary_message, 5);
      }
      await loadDisks(false);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '多盘并发测速失败');
    } finally {
      setBatchBenching(false);
      setBenchingUuids((prev) => prev.filter((id) => !targets.includes(id)));
    }
  }, [disks, selectedRowKeys, benchSizeMB, loadDisks]);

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
        render: (_, d) => {
          const wt = d.write_tuning;
          const tuneTip = wt
            ? [
                wt.device_name ? `设备：${wt.device_name}` : '',
                wt.media_type || wt.bus_type ? `介质/总线：${[wt.media_type, wt.bus_type].filter(Boolean).join(' / ')}` : '',
                wt.file_system ? `文件系统：${wt.file_system}${wt.mount_opts ? ` (${wt.mount_opts})` : ''}` : '',
                wt.applied_list && wt.applied_list.length > 0 ? `已应用：${wt.applied_list.join('，')}` : '',
              ]
                .filter(Boolean)
                .join('\n')
            : '';
          return (
            <div>
              <Space size={4} wrap>
                <Tag style={{ marginInlineEnd: 0 }}>{d.mount_point}</Tag>
                {d.online && wt?.applied ? (
                  <Tooltip title={<span style={{ whiteSpace: 'pre-line' }}>{tuneTip}</span>}>
                    <Tag color="geekblue" style={{ marginInlineEnd: 0, cursor: 'help' }}>
                      写参数已优
                    </Tag>
                  </Tooltip>
                ) : null}
              </Space>
              <div style={{ fontSize: 11, color: '#8c8c8c', marginTop: 2 }}>{d.data_root}</div>
            </div>
          );
        },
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
          const ioAnalysis = analyzeDiskIO(io, d.media_type, d.last_speed_mbps);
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
              disabled={!d.online || batchBenching}
              loading={benchingUuids.includes(d.disk_uuid)}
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
    [benchingUuids, batchBenching, handleBenchmark, handleDelete],
  );

  const onlineDiskCount = disks.filter((d) => d.online).length;
  const selectedOnlineCount = selectedRowKeys.filter((k) =>
    disks.some((d) => d.disk_uuid === String(k) && d.online),
  ).length;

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
          <Select
            size="small"
            style={{ width: 92 }}
            value={benchSizeMB}
            disabled={batchBenching}
            onChange={setBenchSizeMB}
            options={[
              { label: '512 MB', value: 512 },
              { label: '1 GB', value: 1024 },
              { label: '2 GB', value: 2048 },
            ]}
          />
          <Tooltip title="同步发令同时向多块盘写入不可压缩直写大块，真实测出硬盘盒/单线总线共享带宽瓶颈">
            <Button
              icon={<ThunderboltOutlined />}
              disabled={onlineDiskCount === 0}
              loading={batchBenching}
              onClick={() => void handleBatchBenchmark()}
            >
              {selectedOnlineCount > 0 ? `同时测速 (${selectedOnlineCount} 盘)` : `全部同时测速`}
            </Button>
          </Tooltip>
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
      {batchResult ? (
        <Alert
          type={batchResult.bottleneck_warning ? 'warning' : 'success'}
          showIcon
          closable
          onClose={() => setBatchResult(null)}
          style={{ marginBottom: 12 }}
          message={
            <Space wrap size={12} className="tabular-nums">
              <span>
                <strong>
                  多盘并发测速完成（{batchResult.success_count}/{batchResult.disk_count} 盘）
                </strong>
              </span>
              <span>
                聚合总速率：<strong>{batchResult.aggregate_speed_mbps.toFixed(1)} MB/s</strong>
              </span>
              <span>墙钟耗时：{(batchResult.wall_elapsed_ms / 1000).toFixed(1)} s</span>
              <span>
                累计写入：<BytesText bytes={batchResult.total_bytes} />
              </span>
            </Space>
          }
          description={
            <div>
              <div style={{ marginBottom: 8 }}>{batchResult.summary_message}</div>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }} className="tabular-nums">
                {batchResult.results.map((r) => (
                  <Tag
                    key={r.disk_uuid}
                    color={r.error ? 'error' : r.usb2_warning ? 'orange' : 'green'}
                    style={{ padding: '2px 8px', marginInlineEnd: 0 }}
                  >
                    {r.label || r.disk_uuid.slice(0, 8)}：
                    {r.error
                      ? `失败 (${r.error})`
                      : `${r.speed_mbps.toFixed(1)} MB/s (稳态 ${(r.steady_speed_mbps ?? r.speed_mbps).toFixed(1)} · ${r.direct_io ? '直写' : '滑窗'})`}
                  </Tag>
                ))}
              </div>
            </div>
          }
        />
      ) : null}

      <Table
        size="small"
        rowKey="disk_uuid"
        loading={loading}
        rowSelection={{
          selectedRowKeys,
          onChange: setSelectedRowKeys,
          getCheckboxProps: (d) => ({ disabled: !d.online }),
        }}
        columns={columns}
        dataSource={disks}
        scroll={{ x: 1160 }}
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
