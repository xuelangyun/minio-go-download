import React from 'react';
import {
  Alert,
  Button,
  Card,
  Col,
  Divider,
  Drawer,
  Form,
  InputNumber,
  Row,
  Select,
  Space,
  Switch,
  Tag,
  Typography,
  message,
} from 'antd';
import {
  PauseCircleOutlined,
  PlayCircleOutlined,
  ReloadOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons';
import { fetchSettings, updateDownloadTuning } from '../../api/settingsApi';
import { fetchDisks, updateDisk } from '../../api/diskApi';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { DownloadTuningConfig, SerialWriteMode } from '../../types/settings';
import type { RegisteredDiskView } from '../../types/disk';
import type { DownloadRunDisk } from '../../types/download';
import type { DiskTelemetry } from '../../types/telemetry';
import { StatusTag } from '../../components/StatusTag';

const EMPTY_LIVE_DISKS: DiskTelemetry[] = [];

export interface LiveTuningDrawerProps {
  /** 是否打开实时热调优抽屉 */
  open: boolean;
  /** 关闭回调 */
  onClose: () => void;
  /** 当前批次 ID */
  runId: string;
  /** 当前批次状态 */
  runStatus: string;
  /** 当前批次绑定的磁盘快照 */
  runDisks: DownloadRunDisk[];
  /** 暂停指定盘下载 */
  onPauseDisk: (diskUuid: string) => Promise<void>;
  /** 恢复指定盘下载 */
  onResumeDisk: (diskUuid: string) => Promise<void>;
  /** 刷新外层批次详情 */
  onChanged?: () => void;
}

interface TuningFormValues {
  episode_concurrency_per_disk: number;
  default_disk_concurrency: number;
  small_file_concurrency: number;
  small_file_threshold_mb: number;
  enable_file_fsync: boolean;
  write_buffer_mb: number;
  max_retries: number;
  enable_multi_range: boolean;
  multi_range_threshold_mb: number;
  multi_range_parts: number;
  reserve_gb: number;
  disconnect_wait_sec: number;
  serial_write_mode: SerialWriteMode;
  disk_mem_buffer_mb: number;
  serial_flush_chunk_mb: number;
}

const GB = 1024 * 1024 * 1024;
const MB = 1024 * 1024;

interface PresetProfile {
  key: string;
  name: string;
  desc: string;
  values: Partial<TuningFormValues>;
  diskConc: number;
}

const PRESETS: PresetProfile[] = [
  {
    key: 'hdd_ec2',
    name: '28 盘机械阵列推荐',
    desc: '单盘 2 Episode / 4 大流 / 6 小流 / 关 fsync 与多 Range，适合 90% 高水位 EC:2 机械池',
    values: {
      episode_concurrency_per_disk: 2,
      default_disk_concurrency: 4,
      small_file_concurrency: 6,
      small_file_threshold_mb: 4,
      enable_file_fsync: false,
      enable_multi_range: false,
      serial_write_mode: 'auto',
    },
    diskConc: 4,
  },
  {
    key: 'aggressive',
    name: '高并发压测',
    desc: '单盘 3 Episode / 6 大流 / 8 小流，源盘 r_await 低于 15 ms 时用于进一步拉高聚合吞吐',
    values: {
      episode_concurrency_per_disk: 3,
      default_disk_concurrency: 6,
      small_file_concurrency: 8,
      small_file_threshold_mb: 4,
      enable_file_fsync: false,
      enable_multi_range: false,
      serial_write_mode: 'auto',
    },
    diskConc: 6,
  },
  {
    key: 'target_hdd_seq',
    name: '目标机械盘大内存串行写（XFS/HDD 极速推荐）',
    desc: '开启大内存有界缓冲(1GB/盘, 32MB突发) + 单盘 2 Episode / 3 大流 / 6 小流并发拉取 + 单协程顺序落盘',
    values: {
      episode_concurrency_per_disk: 2,
      default_disk_concurrency: 3,
      small_file_concurrency: 6,
      small_file_threshold_mb: 4,
      write_buffer_mb: 16,
      enable_file_fsync: false,
      enable_multi_range: false,
      serial_write_mode: 'on',
      disk_mem_buffer_mb: 1024,
      serial_flush_chunk_mb: 32,
    },
    diskConc: 3,
  },
  {
    key: 'conservative',
    name: '保守稳态',
    desc: '单盘 1 Episode / 3 大流 / 4 小流，出现严重慢盘或需要为业务让出源端 IO 时使用',
    values: {
      episode_concurrency_per_disk: 1,
      default_disk_concurrency: 3,
      small_file_concurrency: 4,
      small_file_threshold_mb: 4,
      enable_file_fsync: false,
      enable_multi_range: false,
      serial_write_mode: 'auto',
    },
    diskConc: 3,
  },
];

/** 下载监控页实时热调优抽屉：支持零中断热更新并发调度参数、逐盘并发流数与单盘启停 */
export const LiveTuningDrawer: React.FC<LiveTuningDrawerProps> = React.memo(({
  open,
  onClose,
  runId,
  runStatus,
  runDisks,
  onPauseDisk,
  onResumeDisk,
  onChanged,
}) => {
  // 仅在抽屉打开时订阅当前批次单盘实时遥测，关闭态彻底 0 重渲染
  const liveDisks = useTelemetryStore((s) =>
    open && runId ? s.runById[runId]?.disks ?? EMPTY_LIVE_DISKS : EMPTY_LIVE_DISKS,
  );
  const [form] = Form.useForm<TuningFormValues>();
  const [loading, setLoading] = React.useState(false);
  const [savingGlobal, setSavingGlobal] = React.useState(false);
  const [regDisks, setRegDisks] = React.useState<RegisteredDiskView[]>([]);
  const [diskConcDraft, setDiskConcDraft] = React.useState<Record<string, number>>({});
  const [savingDiskUuid, setSavingDiskUuid] = React.useState('');
  const [togglingDiskUuid, setTogglingDiskUuid] = React.useState('');

  const loadAll = React.useCallback(async () => {
    setLoading(true);
    try {
      const [settings, disks] = await Promise.all([fetchSettings(), fetchDisks()]);
      const dt = settings.download_tuning;
      form.setFieldsValue({
        episode_concurrency_per_disk: dt.episode_concurrency_per_disk,
        default_disk_concurrency: dt.default_disk_concurrency,
        small_file_concurrency: dt.small_file_concurrency,
        small_file_threshold_mb: Number((dt.small_file_threshold_bytes / MB).toFixed(2)),
        enable_file_fsync: dt.enable_file_fsync,
        write_buffer_mb: Math.max(1, Math.round(dt.write_buffer_bytes / MB)),
        max_retries: dt.max_retries,
        enable_multi_range: dt.enable_multi_range,
        multi_range_threshold_mb: Math.round(dt.multi_range_threshold_bytes / MB),
        multi_range_parts: dt.multi_range_parts,
        reserve_gb: Number((dt.default_reserve_bytes / GB).toFixed(2)),
        disconnect_wait_sec: dt.default_disconnect_wait_sec,
        serial_write_mode: dt.serial_write_mode || 'auto',
        disk_mem_buffer_mb: dt.disk_mem_buffer_mb || 1024,
        serial_flush_chunk_mb: dt.serial_flush_chunk_mb || 32,
      });
      setRegDisks(disks);
      const nextDraft: Record<string, number> = {};
      for (const d of disks) {
        nextDraft[d.disk_uuid] = d.max_concurrency;
      }
      setDiskConcDraft(nextDraft);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载实时调优配置失败');
    } finally {
      setLoading(false);
    }
  }, [form]);

  React.useEffect(() => {
    if (open) {
      void loadAll();
    }
  }, [open, loadAll]);

  const regByUuid = React.useMemo(() => {
    const m: Record<string, RegisteredDiskView> = {};
    for (const d of regDisks) m[d.disk_uuid] = d;
    return m;
  }, [regDisks]);

  const liveByUuid = React.useMemo(() => {
    const m: Record<string, DiskTelemetry> = {};
    for (const d of liveDisks) m[d.disk_uuid] = d;
    return m;
  }, [liveDisks]);

  const buildPayloadFromValues = (v: TuningFormValues): DownloadTuningConfig => ({
    default_reserve_bytes: Math.round((v.reserve_gb ?? 5) * GB),
    default_disk_concurrency: v.default_disk_concurrency ?? 4,
    episode_concurrency_per_disk: v.episode_concurrency_per_disk ?? 2,
    small_file_concurrency: v.small_file_concurrency ?? 6,
    small_file_threshold_bytes: Math.round((v.small_file_threshold_mb ?? 4) * MB),
    enable_file_fsync: Boolean(v.enable_file_fsync),
    default_disconnect_wait_sec: v.disconnect_wait_sec ?? 30,
    enable_multi_range: Boolean(v.enable_multi_range),
    multi_range_threshold_bytes: Math.round((v.multi_range_threshold_mb ?? 256) * MB),
    multi_range_parts: v.multi_range_parts ?? 4,
    write_buffer_bytes: Math.round((v.write_buffer_mb ?? 8) * MB),
    max_retries: v.max_retries ?? 5,
    serial_write_mode: v.serial_write_mode ?? 'auto',
    disk_mem_buffer_mb: v.disk_mem_buffer_mb ?? 1024,
    serial_flush_chunk_mb: v.serial_flush_chunk_mb ?? 32,
  });

  const handleApplyGlobal = async () => {
    const v = await form.validateFields();
    setSavingGlobal(true);
    try {
      await updateDownloadTuning(buildPayloadFromValues(v));
      message.success('全局下载参数已热更新并即时生效（零连接中断）');
      onChanged?.();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '热更新下载参数失败');
    } finally {
      setSavingGlobal(false);
    }
  };

  const mergeUpdatedDisks = React.useCallback((updatedList: RegisteredDiskView[]) => {
    if (updatedList.length === 0) return;
    const byUuid = new Map(updatedList.map((d) => [d.disk_uuid, d]));
    setRegDisks((prev) => prev.map((d) => byUuid.get(d.disk_uuid) ?? d));
    setDiskConcDraft((prev) => {
      const next = { ...prev };
      for (const d of updatedList) {
        next[d.disk_uuid] = d.max_concurrency;
      }
      return next;
    });
  }, []);

  const handleApplyPreset = async (preset: PresetProfile) => {
    form.setFieldsValue(preset.values);
    const v = form.getFieldsValue(true) as TuningFormValues;
    setSavingGlobal(true);
    try {
      await updateDownloadTuning(buildPayloadFromValues(v));
      // 同步将当前批次已注册目标盘的大文件并发流数热更新为预设值（顺序提交避免 SQLite 写锁争抢，跳过已一致项）
      const targets = runDisks
        .map((rd) => regByUuid[rd.disk_uuid])
        .filter((d): d is RegisteredDiskView => Boolean(d) && d.max_concurrency !== preset.diskConc);
      const updatedDisks: RegisteredDiskView[] = [];
      for (const d of targets) {
        const updated = await updateDisk(d.disk_uuid, {
          label: d.label,
          data_subdir: d.data_subdir,
          reserve_bytes: d.reserve_bytes,
          max_concurrency: preset.diskConc,
          enabled: d.enabled,
        });
        updatedDisks.push(updated);
      }
      mergeUpdatedDisks(updatedDisks);
      message.success(`已一键应用「${preset.name}」并实时生效`);
      onChanged?.();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '应用预设失败');
    } finally {
      setSavingGlobal(false);
    }
  };

  const handleApplySingleDiskConc = async (diskUuid: string) => {
    const reg = regByUuid[diskUuid];
    if (!reg) {
      message.warning('该盘不在当前磁盘台账中，无法热更新并发数');
      return;
    }
    const nextConc = diskConcDraft[diskUuid] ?? reg.max_concurrency;
    setSavingDiskUuid(diskUuid);
    try {
      const updated = await updateDisk(diskUuid, {
        label: reg.label,
        data_subdir: reg.data_subdir,
        reserve_bytes: reg.reserve_bytes,
        max_concurrency: nextConc,
        enabled: reg.enabled,
      });
      mergeUpdatedDisks([updated]);
      message.success(`${reg.label} 大文件并发流已热更新为 ${nextConc} 路`);
      onChanged?.();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '热更新单盘并发失败');
    } finally {
      setSavingDiskUuid('');
    }
  };

  const handleToggleDiskRunState = async (diskUuid: string, currentState: string) => {
    setTogglingDiskUuid(diskUuid);
    try {
      if (currentState === 'PAUSED') {
        await onResumeDisk(diskUuid);
      } else {
        await onPauseDisk(diskUuid);
      }
      onChanged?.();
    } finally {
      setTogglingDiskUuid('');
    }
  };

  // 仅当批次处于活跃状态且后端正在推送实时单盘遥测时，才允许触发单盘暂停/恢复接口
  const isRunActive =
    (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && liveDisks.length > 0;

  return (
    <Drawer
      title={
        <Space>
          <ThunderboltOutlined />
          <span>实时热调优与单盘控制</span>
          <Tag color="green">零中断热生效</Tag>
        </Space>
      }
      width={680}
      open={open}
      onClose={onClose}
      extra={
        <Space>
          <Button size="small" icon={<ReloadOutlined />} loading={loading} onClick={() => void loadAll()}>
            刷新
          </Button>
          <Button
            size="small"
            type="primary"
            icon={<ThunderboltOutlined />}
            loading={savingGlobal}
            onClick={() => void handleApplyGlobal()}
          >
            应用全局热调优
          </Button>
        </Space>
      }
    >
      <Space direction="vertical" size={14} style={{ width: '100%' }}>
        <Alert
          type="info"
          showIcon
          message="所有调度参数均支持运行中实时热更新，无需暂停批次、不会重置 MinIO/PG 连接池"
          description="调大并发会立即唤醒更多下载流；调小并发不中断在途传输，待当前文件自然完成后平滑收敛。单盘暂停会中止该盘在途 .staging 并保留其未完成队列，其他盘不受影响。"
        />

        <Card size="small" title="一键场景预设（同时热更新全局参数与本批次各盘大文件并发）">
          <Space direction="vertical" size={8} style={{ width: '100%' }}>
            {PRESETS.map((p) => (
              <div
                key={p.key}
                style={{
                  display: 'flex',
                  justifyContent: 'space-between',
                  alignItems: 'center',
                  gap: 12,
                  padding: '6px 10px',
                  borderRadius: 6,
                  border: '1px solid var(--border-subtle)',
                  background: 'var(--surface-muted)',
                }}
              >
                <div style={{ minWidth: 0 }}>
                  <div style={{ fontWeight: 600, fontSize: 13 }}>{p.name}</div>
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    {p.desc}
                  </Typography.Text>
                </div>
                <Button
                  size="small"
                  loading={savingGlobal}
                  onClick={() => void handleApplyPreset(p)}
                >
                  一键应用
                </Button>
              </div>
            ))}
          </Space>
        </Card>

        {runId && runDisks.length > 0 ? (
          <Card
            size="small"
            title={
              <Space size={6}>
                <span>当前批次目标盘实时控制（单盘启停 + 大文件并发热调）</span>
                {!isRunActive ? <Tag style={{ marginInlineEnd: 0 }}>批次未运行</Tag> : null}
              </Space>
            }
          >
            <Space direction="vertical" size={8} style={{ width: '100%' }}>
              {runDisks.map((rd) => {
                const live = liveByUuid[rd.disk_uuid];
                const reg = regByUuid[rd.disk_uuid];
                const state = live?.runtime_state ?? rd.runtime_state;
                const speed = live?.speed_mbps ?? 0;
                const activeFiles = live?.active_files ?? 0;
                const isDiskLive = Boolean(live);
                const canPause = isRunActive && isDiskLive && state === 'ONLINE';
                const canResume = isRunActive && isDiskLive && state === 'PAUSED';
                return (
                  <div
                    key={rd.disk_uuid}
                    style={{
                      display: 'flex',
                      flexWrap: 'wrap',
                      justifyContent: 'space-between',
                      alignItems: 'center',
                      gap: 8,
                      padding: '8px 10px',
                      borderRadius: 6,
                      border: '1px solid var(--border-subtle)',
                    }}
                  >
                    <Space size={6} wrap>
                      <span style={{ fontWeight: 600 }}>{live?.label ?? rd.label}</span>
                      {reg?.media_type === 'HDD' ? (
                        <Tag color="gold" style={{ marginInlineEnd: 0 }}>HDD</Tag>
                      ) : reg?.media_type === 'SSD' ? (
                        <Tag color="cyan" style={{ marginInlineEnd: 0 }}>SSD</Tag>
                      ) : null}
                      <Tag>{live?.mount_point ?? rd.mount_point}</Tag>
                      <StatusTag status={state} />
                      <Typography.Text type="secondary" className="tabular-nums" style={{ fontSize: 12 }}>
                        {speed.toFixed(1)} MB/s · 活跃 {activeFiles} 路
                      </Typography.Text>
                    </Space>

                    <Space size={6} wrap>
                      <span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>大文件流</span>
                      <InputNumber
                        size="small"
                        aria-label={`${rd.label} 大文件并发流数`}
                        min={1}
                        max={16}
                        style={{ width: 64 }}
                        value={diskConcDraft[rd.disk_uuid] ?? reg?.max_concurrency ?? 4}
                        onChange={(val) =>
                          setDiskConcDraft((prev) => ({
                            ...prev,
                            [rd.disk_uuid]: Number(val ?? 4),
                          }))
                        }
                      />
                      <Button
                        size="small"
                        loading={savingDiskUuid === rd.disk_uuid}
                        disabled={!reg}
                        onClick={() => void handleApplySingleDiskConc(rd.disk_uuid)}
                      >
                        生效
                      </Button>
                      {canPause ? (
                        <Button
                          size="small"
                          icon={<PauseCircleOutlined />}
                          loading={togglingDiskUuid === rd.disk_uuid}
                          onClick={() => void handleToggleDiskRunState(rd.disk_uuid, state)}
                        >
                          暂停此盘
                        </Button>
                      ) : null}
                      {canResume ? (
                        <Button
                          size="small"
                          type="primary"
                          icon={<PlayCircleOutlined />}
                          loading={togglingDiskUuid === rd.disk_uuid}
                          onClick={() => void handleToggleDiskRunState(rd.disk_uuid, state)}
                        >
                          恢复工作
                        </Button>
                      ) : null}
                    </Space>
                  </div>
                );
              })}
            </Space>
          </Card>
        ) : null}

        <Card size="small" title="全局并发调度与落盘热调优参数（附说明）">
          <Form form={form} layout="vertical" size="small">
            <Row gutter={12}>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={
                    <Space size={4}>
                      <span>单盘并发 Episode 数 (1~6)</span>
                      <Tag color="green">即时热生效</Tag>
                    </Space>
                  }
                  name="episode_concurrency_per_disk"
                  extra="每块目标盘同时推进的 Episode 条数。设为 2~3 可消除尾部拖尾与慢盘队头阻塞，让多组 Erasure Set 持续并行读取。"
                >
                  <InputNumber min={1} max={6} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={
                    <Space size={4}>
                      <span>单盘小文件并发槽 (1~16)</span>
                      <Tag color="green">即时热生效</Tag>
                    </Space>
                  }
                  name="small_file_concurrency"
                  extra="独立于大文件槽位的小文件拉取并发数（默认 6），防止 .json/元数据密集段抢占大文件顺序流导致吞吐骤降。"
                >
                  <InputNumber min={1} max={16} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={
                    <Space size={4}>
                      <span>大小文件分流阈值 (MB)</span>
                      <Tag color="green">即时热生效</Tag>
                    </Space>
                  }
                  name="small_file_threshold_mb"
                  extra="小于此体积的文件进入小文件轻量槽，大于等于此体积走单盘大文件并发流（默认 4 MB，范围 0.1~64 MB）。"
                >
                  <InputNumber min={0.1} max={64} step={1} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={
                    <Space size={4}>
                      <span>逐文件强制 f.Sync() 落盘</span>
                      <Tag color="green">即时热生效</Tag>
                    </Space>
                  }
                  name="enable_file_fsync"
                  valuePropName="checked"
                  extra="默认关闭。已有同盘 .staging + 原子 Rename + 掉盘清理保障完整性；关闭可消除每秒十余次 flush 锯齿抖动。"
                >
                  <Switch checkedChildren="开启" unCheckedChildren="关闭" />
                </Form.Item>
              </Col>
            </Row>

            <Divider style={{ margin: '4px 0 12px' }} />

            <Row gutter={12}>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={
                    <Space size={4}>
                      <span>顺序写缓冲区 (MB)</span>
                      <Tag color="blue">下个文件生效</Tag>
                    </Space>
                  }
                  name="write_buffer_mb"
                  extra="单文件顺序写内存缓冲池上限（1~64 MB，默认 8 MB；大内存写机械盘可调至 16~32 MB），小文件会自动降至 256 KB 档位。"
                >
                  <InputNumber min={1} max={64} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={
                    <Space size={4}>
                      <span>网络抖动重试次数</span>
                      <Tag color="blue">下个文件生效</Tag>
                    </Space>
                  }
                  name="max_retries"
                  extra="单文件网络超时/断流时的自动指数退避重试次数（0~10，默认 5）；物理满盘/掉盘不重试直接走切盘逻辑。"
                >
                  <InputNumber min={0} max={10} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={
                    <Space size={4}>
                      <span>大文件多 Range 并发写</span>
                      <Tag color="blue">下个文件生效</Tag>
                    </Space>
                  }
                  name="enable_multi_range"
                  valuePropName="checked"
                  extra="仅对分段上传超大文件生效。高水位机械盘阵列建议关闭，避免同组多盘内部互相抢寻道推高 r_await。"
                >
                  <Switch checkedChildren="开启" unCheckedChildren="关闭" />
                </Form.Item>
              </Col>
              <Col xs={24} sm={12}>
                <Form.Item
                  label="多 Range 阈值 (MB) / 分段数"
                  extra="仅开启多 Range 时生效；机械盘测试分段数建议不超过 2。"
                >
                  <Space.Compact style={{ width: '100%' }}>
                    <Form.Item name="multi_range_threshold_mb" noStyle>
                      <InputNumber min={16} max={1024} style={{ width: '60%' }} addonAfter="MB" />
                    </Form.Item>
                    <Form.Item name="multi_range_parts" noStyle>
                      <InputNumber min={2} max={8} style={{ width: '40%' }} addonAfter="段" />
                    </Form.Item>
                  </Space.Compact>
                </Form.Item>
              </Col>
            </Row>

            <Divider style={{ margin: '4px 0 12px' }} />

            <Row gutter={12}>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={
                    <Space size={4}>
                      <span>单盘串行顺序写模式</span>
                      <Tag color="blue">下个 Episode 生效</Tag>
                    </Space>
                  }
                  name="serial_write_mode"
                  extra="auto 下机械盘自动启用「并发拉取 + 大内存缓冲 + 单盘单协程顺序写」，SSD 保持直写。"
                >
                  <Select
                    options={[
                      { label: 'auto（HDD 自动开启 / SSD 直写）', value: 'auto' },
                      { label: 'on（强制开启）', value: 'on' },
                      { label: 'off（关闭直写）', value: 'off' },
                    ]}
                  />
                </Form.Item>
              </Col>
              <Col xs={24} sm={12}>
                <Form.Item
                  label="单盘缓冲配额 / 突发写块"
                  extra="配额上限 128~4096 MB（自动钳制在总内存 40% 内）；突发写块 16/32/64 MB 下个文件生效。"
                >
                  <Space.Compact style={{ width: '100%' }}>
                    <Form.Item name="disk_mem_buffer_mb" noStyle>
                      <InputNumber min={128} max={4096} step={128} style={{ width: '58%' }} addonAfter="MB" />
                    </Form.Item>
                    <Form.Item name="serial_flush_chunk_mb" noStyle>
                      <Select
                        style={{ width: '42%' }}
                        options={[
                          { label: '16 MB 块', value: 16 },
                          { label: '32 MB 块', value: 32 },
                          { label: '64 MB 块', value: 64 },
                        ]}
                      />
                    </Form.Item>
                  </Space.Compact>
                </Form.Item>
              </Col>
            </Row>

            <Form.Item name="default_disk_concurrency" hidden>
              <InputNumber />
            </Form.Item>
            <Form.Item name="reserve_gb" hidden>
              <InputNumber />
            </Form.Item>
            <Form.Item name="disconnect_wait_sec" hidden>
              <InputNumber />
            </Form.Item>
          </Form>
        </Card>
      </Space>
    </Drawer>
  );
});
