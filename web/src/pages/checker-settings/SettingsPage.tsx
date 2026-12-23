import React from 'react';
import {
  Alert,
  Button,
  Card,
  Col,
  Divider,
  Form,
  Input,
  InputNumber,
  Row,
  Select,
  Space,
  Switch,
  Tag,
  message,
} from 'antd';
import { ApiOutlined, SaveOutlined, ThunderboltOutlined } from '@ant-design/icons';
import {
  fetchSettings,
  testMinioConnection,
  testPgConnection,
  updateDownloadTuning,
  updateSettings,
} from '../../api/settingsApi';
import type {
  ConnectionTestResult,
  DownloadTuningConfig,
  MinioTestResult,
  SerialWriteMode,
} from '../../types/settings';

interface SettingsFormValues {
  pg_host: string;
  pg_port: number;
  pg_database: string;
  pg_user: string;
  pg_password: string;
  pg_ssl_mode: string;
  pg_max_conns: number;
  minio_endpoint: string;
  minio_access_key: string;
  minio_secret_key: string;
  minio_use_ssl: boolean;
  minio_region: string;
  reserve_gb: number;
  disk_concurrency: number;
  episode_concurrency_per_disk: number;
  small_file_concurrency: number;
  small_file_threshold_mb: number;
  enable_file_fsync: boolean;
  disconnect_wait_sec: number;
  enable_multi_range: boolean;
  multi_range_threshold_mb: number;
  multi_range_parts: number;
  write_buffer_mb: number;
  max_retries: number;
  serial_write_mode: SerialWriteMode;
  disk_mem_buffer_mb: number;
  serial_flush_chunk_mb: number;
}

const GB = 1024 * 1024 * 1024;
const MB = 1024 * 1024;

/** 系统设置与连通性测试页面（PG / MinIO / 400MB/s 调优热更新） */
export const SettingsPage: React.FC = () => {
  const [form] = Form.useForm<SettingsFormValues>();
  const [saving, setSaving] = React.useState(false);
  const [savingTuning, setSavingTuning] = React.useState(false);
  const [testingPg, setTestingPg] = React.useState(false);
  const [testingMinio, setTestingMinio] = React.useState(false);
  const [pgResult, setPgResult] = React.useState<ConnectionTestResult | null>(null);
  const [minioResult, setMinioResult] = React.useState<MinioTestResult | null>(null);

  const loadSettings = React.useCallback(async () => {
    try {
      const s = await fetchSettings();
      form.setFieldsValue({
        pg_host: s.pg.host,
        pg_port: s.pg.port,
        pg_database: s.pg.database,
        pg_user: s.pg.user,
        pg_password: s.pg.password,
        pg_ssl_mode: s.pg.ssl_mode,
        pg_max_conns: s.pg.max_conns,
        minio_endpoint: s.minio.endpoint,
        minio_access_key: s.minio.access_key,
        minio_secret_key: s.minio.secret_key,
        minio_use_ssl: s.minio.use_ssl,
        minio_region: s.minio.region,
        reserve_gb: Number((s.download_tuning.default_reserve_bytes / GB).toFixed(2)),
        disk_concurrency: s.download_tuning.default_disk_concurrency,
        episode_concurrency_per_disk: s.download_tuning.episode_concurrency_per_disk,
        small_file_concurrency: s.download_tuning.small_file_concurrency,
        small_file_threshold_mb: Number((s.download_tuning.small_file_threshold_bytes / MB).toFixed(2)),
        enable_file_fsync: s.download_tuning.enable_file_fsync,
        disconnect_wait_sec: s.download_tuning.default_disconnect_wait_sec,
        enable_multi_range: s.download_tuning.enable_multi_range,
        multi_range_threshold_mb: Math.round(s.download_tuning.multi_range_threshold_bytes / MB),
        multi_range_parts: s.download_tuning.multi_range_parts,
        write_buffer_mb: Math.max(1, Math.round(s.download_tuning.write_buffer_bytes / MB)),
        max_retries: s.download_tuning.max_retries,
        serial_write_mode: s.download_tuning.serial_write_mode || 'auto',
        disk_mem_buffer_mb: s.download_tuning.disk_mem_buffer_mb || 1024,
        serial_flush_chunk_mb: s.download_tuning.serial_flush_chunk_mb || 32,
      });
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载系统设置失败');
    }
  }, [form]);

  React.useEffect(() => {
    void loadSettings();
  }, [loadSettings]);

  const handleTestPG = async () => {
    const v = form.getFieldsValue(true);
    setTestingPg(true);
    try {
      const res = await testPgConnection({
        host: (v.pg_host ?? '').trim(),
        port: v.pg_port ?? 5432,
        database: (v.pg_database ?? '').trim(),
        user: (v.pg_user ?? '').trim(),
        password: v.pg_password ?? '',
        ssl_mode: (v.pg_ssl_mode ?? '').trim() || 'disable',
        max_conns: v.pg_max_conns ?? 10,
      });
      setPgResult(res);
      if (res.ok) message.success(`PG 连接成功 (${res.latency_ms} ms)`);
      else message.error(res.error);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '测试 PG 失败');
    } finally {
      setTestingPg(false);
    }
  };

  const handleTestMinio = async () => {
    const v = form.getFieldsValue(true);
    setTestingMinio(true);
    try {
      const res = await testMinioConnection({
        endpoint: (v.minio_endpoint ?? '').trim(),
        access_key: (v.minio_access_key ?? '').trim(),
        secret_key: v.minio_secret_key ?? '',
        use_ssl: Boolean(v.minio_use_ssl),
        region: (v.minio_region ?? '').trim(),
      });
      setMinioResult(res);
      if (res.ok) message.success(`MinIO 连接成功，可见 ${res.buckets.length} 个桶`);
      else message.error(res.error);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '测试 MinIO 失败');
    } finally {
      setTestingMinio(false);
    }
  };

  const buildTuningPayload = (v: SettingsFormValues): DownloadTuningConfig => ({
    default_reserve_bytes: Math.round((v.reserve_gb ?? 5) * GB),
    default_disk_concurrency: v.disk_concurrency ?? 4,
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

  const handleSaveTuningOnly = async () => {
    await form.validateFields([
      'reserve_gb',
      'disk_concurrency',
      'episode_concurrency_per_disk',
      'small_file_concurrency',
      'small_file_threshold_mb',
      'enable_file_fsync',
      'disconnect_wait_sec',
      'enable_multi_range',
      'multi_range_threshold_mb',
      'multi_range_parts',
      'write_buffer_mb',
      'max_retries',
      'serial_write_mode',
      'disk_mem_buffer_mb',
      'serial_flush_chunk_mb',
    ]);
    const v = form.getFieldsValue(true) as SettingsFormValues;
    setSavingTuning(true);
    try {
      await updateDownloadTuning(buildTuningPayload(v));
      message.success('下载调优参数已实时热更新到全部运行中批次（未触碰数据库连接）');
      await loadSettings();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '热更新下载参数失败');
    } finally {
      setSavingTuning(false);
    }
  };

  const handleSave = async () => {
    const v = await form.validateFields();
    setSaving(true);
    try {
      await updateSettings({
        pg: {
          host: (v.pg_host ?? '').trim(),
          port: v.pg_port ?? 5432,
          database: (v.pg_database ?? '').trim(),
          user: (v.pg_user ?? '').trim(),
          password: v.pg_password ?? '',
          ssl_mode: (v.pg_ssl_mode ?? '').trim() || 'disable',
          max_conns: v.pg_max_conns ?? 10,
        },
        minio: {
          endpoint: (v.minio_endpoint ?? '').trim(),
          access_key: (v.minio_access_key ?? '').trim(),
          secret_key: v.minio_secret_key ?? '',
          use_ssl: Boolean(v.minio_use_ssl),
          region: (v.minio_region ?? '').trim(),
        },
        download_tuning: buildTuningPayload(v),
      });
      message.success('配置已持久化到 SQLite 并热更新生效');
      await loadSettings();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '保存设置失败');
    } finally {
      setSaving(false);
    }
  };

  return (
    <Form form={form} layout="vertical">
      <Space direction="vertical" size={14} style={{ width: '100%' }}>
        <Card
          size="small"
          title="PostgreSQL 连接配置（原表只读，核查仅写入两张 check 表）"
          extra={
            <Button size="small" icon={<ApiOutlined />} loading={testingPg} onClick={() => void handleTestPG()}>
              测试 PG 连通性
            </Button>
          }
        >
          <Row gutter={12}>
            <Col xs={12} md={6}>
              <Form.Item label="主机 Host" name="pg_host" rules={[{ required: true }]}>
                <Input />
              </Form.Item>
            </Col>
            <Col xs={12} md={4}>
              <Form.Item label="端口" name="pg_port" rules={[{ required: true }]}>
                <InputNumber min={1} max={65535} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={5}>
              <Form.Item label="数据库名" name="pg_database" rules={[{ required: true }]}>
                <Input />
              </Form.Item>
            </Col>
            <Col xs={12} md={4}>
              <Form.Item label="用户名" name="pg_user" rules={[{ required: true }]}>
                <Input />
              </Form.Item>
            </Col>
            <Col xs={12} md={5}>
              <Form.Item label="密码（保持 ****** 不修改）" name="pg_password">
                <Input.Password />
              </Form.Item>
            </Col>
          </Row>
          <Form.Item name="pg_ssl_mode" hidden>
            <Input />
          </Form.Item>
          <Form.Item name="pg_max_conns" hidden>
            <InputNumber />
          </Form.Item>
          {pgResult ? (
            <Alert
              type={pgResult.ok ? 'success' : 'error'}
              showIcon
              message={
                pgResult.ok
                  ? `连接成功 (${pgResult.latency_ms} ms) | 只读事务探针: ${pgResult.read_only_ok ? '通过' : '异常'} | ${pgResult.server_version}`
                  : `连接失败: ${pgResult.error}`
              }
            />
          ) : null}
        </Card>

        <Card
          size="small"
          title="MinIO / S3 连接配置"
          extra={
            <Button size="small" icon={<ApiOutlined />} loading={testingMinio} onClick={() => void handleTestMinio()}>
              测试 MinIO 并列出桶
            </Button>
          }
        >
          <Row gutter={12}>
            <Col xs={12} md={7}>
              <Form.Item label="Endpoint (host:port)" name="minio_endpoint" rules={[{ required: true }]}>
                <Input />
              </Form.Item>
            </Col>
            <Col xs={12} md={5}>
              <Form.Item label="Access Key" name="minio_access_key" rules={[{ required: true }]}>
                <Input />
              </Form.Item>
            </Col>
            <Col xs={12} md={5}>
              <Form.Item label="Secret Key（保持 ****** 不修改）" name="minio_secret_key">
                <Input.Password />
              </Form.Item>
            </Col>
            <Col xs={12} md={3}>
              <Form.Item label="启用 HTTPS" name="minio_use_ssl" valuePropName="checked">
                <Switch />
              </Form.Item>
            </Col>
            <Col xs={12} md={4}>
              <Form.Item label="Region (可选)" name="minio_region">
                <Input />
              </Form.Item>
            </Col>
          </Row>
          {minioResult ? (
            <Alert
              type={minioResult.ok ? 'success' : 'error'}
              showIcon
              message={
                minioResult.ok
                  ? `连接成功 (${minioResult.latency_ms} ms)，可见 ${minioResult.buckets.length} 个桶`
                  : `连接失败: ${minioResult.error}`
              }
              description={
                minioResult.ok ? (
                  <Space wrap size={4} style={{ marginTop: 6 }}>
                    {minioResult.buckets.map((b) => (
                      <Tag key={b} color="blue">
                        {b}
                      </Tag>
                    ))}
                  </Space>
                ) : undefined
              }
            />
          ) : null}
        </Card>

        <Card
          size="small"
          title="多盘高速下载与防掉盘调优参数（支持运行中零中断热更新）"
          extra={
            <Button
              size="small"
              type="primary"
              ghost
              icon={<ThunderboltOutlined />}
              loading={savingTuning}
              onClick={() => void handleSaveTuningOnly()}
            >
              仅热更新下载参数
            </Button>
          }
        >
          <Alert
            type="info"
            showIcon
            style={{ marginBottom: 12 }}
            message="热更新说明：未修改 PG/MinIO 连接地址时不会重置连接池，不会中断当前下载；单盘大文件并发流数也可直接在「多盘下载监控 → 实时热调优」或「磁盘管理」中逐盘即时调整。"
          />
          <Row gutter={12}>
            <Col xs={24} md={6}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>单盘并发 Episode 数 (1~6)</span>
                    <Tag color="green">即时热生效</Tag>
                  </Space>
                }
                name="episode_concurrency_per_disk"
                extra="每块目标盘同时推进的 Episode 流水线数（推荐 2~3）。可消除尾部单文件拖尾与慢盘队头阻塞，让多组 Erasure Set 持续并行。"
              >
                <InputNumber min={1} max={6} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>单盘小文件并发槽 (1~16)</span>
                    <Tag color="green">即时热生效</Tag>
                  </Space>
                }
                name="small_file_concurrency"
                extra="小于分流阈值的小文件（如 .json）走独立并发槽（默认 6），不抢占大文件顺序流，防止遇到小文件批时吞吐骤降。"
              >
                <InputNumber min={1} max={16} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>大小文件分流阈值 (MB)</span>
                    <Tag color="green">即时热生效</Tag>
                  </Space>
                }
                name="small_file_threshold_mb"
                extra="小于该值走小文件轻量槽，大于等于该值走单盘大文件并发流（默认 4 MB，范围 0.1~64 MB）。"
              >
                <InputNumber min={0.1} max={64} step={1} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>逐文件强制 f.Sync() 落盘</span>
                    <Tag color="green">即时热生效</Tag>
                  </Space>
                }
                name="enable_file_fsync"
                valuePropName="checked"
                extra="默认关闭。同盘 .staging + 原子 Rename + 掉盘清理已保障不落半条数据；关闭可消除每秒十余次 flush 锯齿抖动。"
              >
                <Switch checkedChildren="开启" unCheckedChildren="关闭" />
              </Form.Item>
            </Col>
          </Row>
          <Divider style={{ margin: '6px 0 12px' }} />
          <Row gutter={12}>
            <Col xs={24} md={6}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>默认单盘大文件流数 (1~16)</span>
                    <Tag>新盘默认</Tag>
                  </Space>
                }
                name="disk_concurrency"
                extra="新注册盘的默认大文件并发流数（推荐 4~6）；已注册盘请在「磁盘管理」或监控页「实时热调优」逐盘热改。"
              >
                <InputNumber min={1} max={16} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label="默认安全预留空间 (GB)"
                name="reserve_gb"
                extra="新注册盘默认安全水位（默认 5 GB），防止写爆目标盘。"
              >
                <InputNumber min={0} max={500} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label="默认掉盘等待秒数"
                name="disconnect_wait_sec"
                extra="0 表示掉盘立即切盘改派；-1 表示无限等待原盘重连；正数为限时等待秒数（新批次默认）。"
              >
                <InputNumber min={-1} max={3600} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>网络抖动重试次数</span>
                    <Tag color="blue">下个文件生效</Tag>
                  </Space>
                }
                name="max_retries"
                extra="单文件网络超时/断流时的退避重试次数（0~10，默认 5）；物理掉盘或满盘会直接触发切盘保护。"
              >
                <InputNumber min={0} max={10} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
          </Row>
          <Divider style={{ margin: '6px 0 12px' }} />
          <Row gutter={12}>
            <Col xs={24} md={6}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>顺序写缓冲区 (MB)</span>
                    <Tag color="blue">下个文件生效</Tag>
                  </Space>
                }
                name="write_buffer_mb"
                extra="大文件顺序写内存缓冲池上限（1~64 MB，默认 8 MB；大内存服务器写机械盘可调至 16~32 MB），小文件自动按 256 KB 档位复用。"
              >
                <InputNumber min={1} max={64} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>大文件多 Range 并发写</span>
                    <Tag color="blue">下个文件生效</Tag>
                  </Space>
                }
                name="enable_multi_range"
                valuePropName="checked"
                extra="高水位机械盘阵列建议关闭，避免同组 14 盘内部互相抢磁头寻道；仅在纯 SSD 源或单超大文件场景按需开启。"
              >
                <Switch checkedChildren="开启" unCheckedChildren="关闭" />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label="多 Range 触发阈值 (MB)"
                name="multi_range_threshold_mb"
                extra="仅开启多 Range 时生效，大于等于此体积且非单分片 MD5 的对象才会分段并发拉取。"
              >
                <InputNumber min={16} max={1024} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={6}>
              <Form.Item
                label="大文件分段并发数 (2~8)"
                name="multi_range_parts"
                extra="单个超大文件的并发 Range 分段数；机械盘源若短测建议不超过 2。"
              >
                <InputNumber min={2} max={8} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
          </Row>
          <Divider style={{ margin: '6px 0 12px' }} />
          <Row gutter={12}>
            <Col xs={24} md={8}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>大内存缓冲 + 单盘串行顺序写</span>
                    <Tag color="blue">下个 Episode 生效</Tag>
                  </Space>
                }
                name="serial_write_mode"
                extra="多连接并发吃满 MinIO 读带宽 + 固定 4MB Slab 有界缓冲 + 单盘单协程大块顺序写盘，消灭机械盘磁头随机寻道。"
              >
                <Select
                  options={[
                    { label: 'auto（自动：机械盘 HDD 开启，SSD 直写）', value: 'auto' },
                    { label: 'on（强制对所有目标盘开启）', value: 'on' },
                    { label: 'off（关闭，全部常规直写）', value: 'off' },
                  ]}
                />
              </Form.Item>
            </Col>
            <Col xs={24} md={8}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>单盘有界缓冲配额 (MB)</span>
                    <Tag>新批次/重连生效</Tag>
                  </Space>
                }
                name="disk_mem_buffer_mb"
                extra="每块目标盘最大内存缓冲上限（128~4096 MB，默认 1024 MB），后端自动钳制在宿主机总内存 40% 安全线内。"
              >
                <InputNumber min={128} max={4096} step={128} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={24} md={8}>
              <Form.Item
                label={
                  <Space size={4}>
                    <span>串行突发写块大小 (MB)</span>
                    <Tag color="blue">下个文件生效</Tag>
                  </Space>
                }
                name="serial_flush_chunk_mb"
                extra="超大文件单次连续顺写提交粒度（默认 32 MB；大内存写机械盘可选 64 MB 进一步压缩寻道占比）。"
              >
                <Select
                  options={[
                    { label: '16 MB（小内存/保守）', value: 16 },
                    { label: '32 MB（推荐平衡）', value: 32 },
                    { label: '64 MB（大内存极速顺写）', value: 64 },
                  ]}
                />
              </Form.Item>
            </Col>
          </Row>
          <Space wrap>
            <Button type="primary" icon={<SaveOutlined />} loading={saving} onClick={() => void handleSave()}>
              保存并热更新全部配置
            </Button>
            <Button
              icon={<ThunderboltOutlined />}
              loading={savingTuning}
              onClick={() => void handleSaveTuningOnly()}
            >
              仅热更新下载参数（零连接抖动）
            </Button>
          </Space>
        </Card>
      </Space>
    </Form>
  );
};
