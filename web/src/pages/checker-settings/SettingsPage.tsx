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
  Space,
  Switch,
  Tag,
  message,
} from 'antd';
import { ApiOutlined, SaveOutlined } from '@ant-design/icons';
import {
  fetchSettings,
  testMinioConnection,
  testPgConnection,
  updateSettings,
} from '../../api/settingsApi';
import type { ConnectionTestResult, MinioTestResult } from '../../types/settings';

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
  disconnect_wait_sec: number;
  enable_multi_range: boolean;
  multi_range_threshold_mb: number;
  multi_range_parts: number;
  write_buffer_mb: number;
  max_retries: number;
}

const GB = 1024 * 1024 * 1024;
const MB = 1024 * 1024;

/** 系统设置与连通性测试页面（PG / MinIO / 400MB/s 调优热更新） */
export const SettingsPage: React.FC = () => {
  const [form] = Form.useForm<SettingsFormValues>();
  const [saving, setSaving] = React.useState(false);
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
        disconnect_wait_sec: s.download_tuning.default_disconnect_wait_sec,
        enable_multi_range: s.download_tuning.enable_multi_range,
        multi_range_threshold_mb: Math.round(s.download_tuning.multi_range_threshold_bytes / MB),
        multi_range_parts: s.download_tuning.multi_range_parts,
        write_buffer_mb: Math.max(1, Math.round(s.download_tuning.write_buffer_bytes / MB)),
        max_retries: s.download_tuning.max_retries,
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
        download_tuning: {
          default_reserve_bytes: Math.round((v.reserve_gb ?? 5) * GB),
          default_disk_concurrency: v.disk_concurrency ?? 3,
          default_disconnect_wait_sec: v.disconnect_wait_sec ?? 30,
          enable_multi_range: Boolean(v.enable_multi_range),
          multi_range_threshold_bytes: Math.round((v.multi_range_threshold_mb ?? 256) * MB),
          multi_range_parts: v.multi_range_parts ?? 4,
          write_buffer_bytes: Math.round((v.write_buffer_mb ?? 8) * MB),
          max_retries: v.max_retries ?? 5,
        },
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

        <Card size="small" title="USB3 (~400 MB/s) 极速下载与防掉盘调优参数">
          <Row gutter={12}>
            <Col xs={12} md={6}>
              <Form.Item label="默认安全预留空间 (GB)" name="reserve_gb">
                <InputNumber min={0} max={500} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={6}>
              <Form.Item label="默认单盘并发写流数 (1~6)" name="disk_concurrency">
                <InputNumber min={1} max={6} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={6}>
              <Form.Item label="默认掉盘等待秒数 (0切盘/-1无限)" name="disconnect_wait_sec">
                <InputNumber min={-1} max={3600} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={6}>
              <Form.Item label="网络抖动重试次数" name="max_retries">
                <InputNumber min={0} max={10} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
          </Row>
          <Divider style={{ margin: '6px 0 12px' }} />
          <Row gutter={12}>
            <Col xs={12} md={6}>
              <Form.Item label="顺序写缓冲区 (MB)" name="write_buffer_mb">
                <InputNumber min={1} max={16} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={6}>
              <Form.Item label="大文件多 Range 并发写" name="enable_multi_range" valuePropName="checked">
                <Switch />
              </Form.Item>
            </Col>
            <Col xs={12} md={6}>
              <Form.Item label="多 Range 触发阈值 (MB)" name="multi_range_threshold_mb">
                <InputNumber min={16} max={1024} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={6}>
              <Form.Item label="大文件分段并发数 (2~8)" name="multi_range_parts">
                <InputNumber min={2} max={8} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
          </Row>
          <Button type="primary" icon={<SaveOutlined />} loading={saving} onClick={() => void handleSave()}>
            保存并热更新全部配置
          </Button>
        </Card>
      </Space>
    </Form>
  );
};
