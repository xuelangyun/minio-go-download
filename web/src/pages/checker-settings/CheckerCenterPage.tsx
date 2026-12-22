import React from 'react';
import {
  Alert,
  Button,
  Card,
  Checkbox,
  Col,
  Form,
  Input,
  InputNumber,
  Progress,
  Row,
  Select,
  Space,
  Statistic,
  Table,
  Tag,
  message,
} from 'antd';
import { PlayCircleOutlined, ReloadOutlined, StopOutlined } from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { fetchCheckerStats, fetchCheckJobs, startCheckJob, stopCheckJob } from '../../api/checkerApi';
import type { CheckerTableStats, CheckJobSummary } from '../../types/checker';
import { useTelemetryStore } from '../../stores/telemetryStore';
import { StatusTag } from '../../components/StatusTag';

interface StartCheckFormValues {
  dataset_type: string;
  mode: string;
  stale_days: number;
  workers: number;
  batch_size: number;
  limit_count: number;
  start_time: string;
  end_time: string;
  retry_errors: boolean;
  retry_empty: boolean;
  include_deleted: boolean;
  episode_ids_text: string;
}

/** PG 核查中心页面（银河2.2 / 银河2.1 核查状态、实时进度与历史） */
export const CheckerCenterPage: React.FC = () => {
  const activeCheck = useTelemetryStore((s) => s.activeCheck);

  const [stats, setStats] = React.useState<CheckerTableStats[]>([]);
  const [jobs, setJobs] = React.useState<CheckJobSummary[]>([]);
  const [totalJobs, setTotalJobs] = React.useState(0);
  const [page, setPage] = React.useState(1);
  const [loadingStats, setLoadingStats] = React.useState(false);
  const [loadingJobs, setLoadingJobs] = React.useState(false);
  const [starting, setStarting] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);

  const [form] = Form.useForm<StartCheckFormValues>();
  const watchDataset = Form.useWatch('dataset_type', form);
  const watchMode = Form.useWatch('mode', form);

  const loadStats = React.useCallback(async () => {
    setLoadingStats(true);
    try {
      const list = await fetchCheckerStats();
      setStats(list);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载 PG 核查表统计失败');
    } finally {
      setLoadingStats(false);
    }
  }, []);

  const loadJobs = React.useCallback(async () => {
    setLoadingJobs(true);
    try {
      const res = await fetchCheckJobs(page, 15);
      setJobs(res.items);
      setTotalJobs(res.total);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载核查任务历史失败');
    } finally {
      setLoadingJobs(false);
    }
  }, [page]);

  React.useEffect(() => {
    form.setFieldsValue({
      dataset_type: 'kupasi_v21',
      mode: 'incremental',
      stale_days: 7,
      workers: 12,
      batch_size: 200,
      limit_count: 0,
      start_time: '',
      end_time: '',
      retry_errors: true,
      retry_empty: false,
      include_deleted: false,
      episode_ids_text: '',
    });
    void loadStats();
    void loadJobs();
  }, [form, loadStats, loadJobs]);

  const handleStart = async () => {
    const vals = await form.validateFields();
    setStarting(true);
    try {
      const episodeIds = (vals.episode_ids_text ?? '')
        .split(/[\s,，]+/)
        .map((s) => s.trim())
        .filter((s) => s.length > 0);
      await startCheckJob({
        dataset_type: vals.dataset_type,
        mode: vals.mode,
        stale_days: vals.stale_days ?? 7,
        include_deleted: Boolean(vals.include_deleted),
        retry_errors: Boolean(vals.retry_errors),
        retry_empty: Boolean(vals.retry_empty),
        workers: vals.workers ?? 12,
        batch_size: vals.batch_size ?? 200,
        start_time: (vals.start_time ?? '').trim(),
        end_time: (vals.end_time ?? '').trim(),
        limit_count: vals.limit_count ?? 0,
        episode_ids: episodeIds,
      });
      message.success('PG 核查任务已启动');
      await loadJobs();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '启动核查任务失败');
    } finally {
      setStarting(false);
    }
  };

  const handleStop = async () => {
    if (!activeCheck) return;
    setStopping(true);
    try {
      await stopCheckJob(activeCheck.check_job_id);
      message.info('已发送优雅停止信号，等待在途批次写入 PG 后安全退出');
    } catch (err) {
      message.error(err instanceof Error ? err.message : '停止核查任务失败');
    } finally {
      setStopping(false);
    }
  };

  const jobColumns: ColumnsType<CheckJobSummary> = [
    {
      title: '数据集',
      dataIndex: 'dataset_type',
      key: 'dataset_type',
      width: 115,
      render: (v: string) => <Tag color="blue">{v === 'galbot_v22' ? '银河2.2' : '银河2.1'}</Tag>,
    },
    { title: '模式', dataIndex: 'mode', key: 'mode', width: 100 },
    {
      title: '状态',
      dataIndex: 'status',
      key: 'status',
      width: 100,
      render: (s: string) => <StatusTag status={s} />,
    },
    {
      title: '进度',
      key: 'progress',
      width: 140,
      render: (_, r) => (
        <span className="tabular-nums">
          {r.scanned_count.toLocaleString()} / {r.total_target.toLocaleString()}
        </span>
      ),
    },
    {
      title: '结果分布 (正常/缺MCAP/缺视频/空/错)',
      key: 'dist',
      width: 270,
      render: (_, r) => (
        <span className="tabular-nums">
          {r.normal_count} / {r.missing_mcap} / {r.missing_video} / {r.empty_count} / {r.error_count}
        </span>
      ),
    },
    {
      title: '启动时间',
      dataIndex: 'started_at',
      key: 'started_at',
      width: 165,
      render: (v: string) => <span className="tabular-nums">{v.replace('T', ' ').slice(0, 19)}</span>,
    },
    { title: '最近错误', dataIndex: 'last_error', key: 'last_error', ellipsis: true },
  ];

  const activePct =
    activeCheck && activeCheck.total_target > 0
      ? Math.min(100, Math.round((activeCheck.scanned_count / activeCheck.total_target) * 100))
      : 0;

  return (
    <Space direction="vertical" size={12} style={{ width: '100%' }}>
      {activeCheck ? (
        <Alert
          type="info"
          showIcon
          message={
            <Space>
              <strong>
                正在核查：{activeCheck.dataset_type === 'galbot_v22' ? '银河2.2' : '银河2.1'} ({activeCheck.mode})
              </strong>
              <span className="tabular-nums">
                {activeCheck.scanned_count.toLocaleString()} / {activeCheck.total_target.toLocaleString()}
              </span>
              <Tag color="green">正常 {activeCheck.normal_count}</Tag>
              <Tag color="warning">缺MCAP {activeCheck.missing_mcap}</Tag>
              <Tag color="orange">缺视频 {activeCheck.missing_video}</Tag>
              <Tag>空目录 {activeCheck.empty_count}</Tag>
              <Tag color="error">异常 {activeCheck.error_count}</Tag>
            </Space>
          }
          description={<Progress percent={activePct} status="active" size="small" style={{ marginTop: 6 }} />}
          action={
            <Button danger size="small" icon={<StopOutlined />} loading={stopping} onClick={() => void handleStop()}>
              优雅停止
            </Button>
          }
        />
      ) : null}

      <Row gutter={[12, 12]}>
        {stats.map((st) => (
          <Col key={st.dataset_type} xs={24} lg={12}>
            <Card
              size="small"
              title={`${st.dataset_type === 'galbot_v22' ? '银河2.2' : '银河2.1'} 核查表 (${st.table_name})`}
              extra={
                <Button size="small" type="text" icon={<ReloadOutlined spin={loadingStats} />} onClick={() => void loadStats()} />
              }
            >
              <Row gutter={[8, 8]}>
                <Col span={6}>
                  <Statistic title="源表总计" value={st.source_total} valueStyle={{ fontSize: 16 }} />
                </Col>
                <Col span={6}>
                  <Statistic title="已核查" value={st.total_checked} valueStyle={{ fontSize: 16 }} />
                </Col>
                <Col span={6}>
                  <Statistic title="normal 正常" value={st.normal_count} valueStyle={{ fontSize: 16, color: '#16a34a' }} />
                </Col>
                <Col span={6}>
                  <Statistic title="empty 空目录" value={st.empty_count} valueStyle={{ fontSize: 16, color: '#8c8c8c' }} />
                </Col>
                <Col span={6}>
                  <Statistic title="缺 MCAP" value={st.missing_mcap} valueStyle={{ fontSize: 15, color: '#d46b08' }} />
                </Col>
                <Col span={6}>
                  <Statistic title="缺视频" value={st.missing_video} valueStyle={{ fontSize: 15, color: '#d46b08' }} />
                </Col>
                <Col span={6}>
                  <Statistic title="仅其他文件" value={st.partial_other} valueStyle={{ fontSize: 15 }} />
                </Col>
                <Col span={6}>
                  <Statistic title="error 异常" value={st.error_count} valueStyle={{ fontSize: 15, color: '#cf1322' }} />
                </Col>
              </Row>
            </Card>
          </Col>
        ))}
      </Row>

      <Card
        size="small"
        title="启动纯 Go MinIO 核查任务（仅维护两张现有 PG check 表，原业务表严格只读）"
      >
        <Form form={form} layout="vertical">
          <Row gutter={12}>
            <Col xs={12} md={6}>
              <Form.Item label="数据集" name="dataset_type" rules={[{ required: true }]}>
                <Select
                  options={[
                    { label: '银河2.1 (kupasi_v21 动态多桶)', value: 'kupasi_v21' },
                    { label: '银河2.2 (galbot_v22 rocp-data)', value: 'galbot_v22' },
                  ]}
                />
              </Form.Item>
            </Col>
            <Col xs={12} md={6}>
              <Form.Item label="核查模式" name="mode" rules={[{ required: true }]}>
                <Select
                  options={[
                    { label: '增量核查 (incremental)', value: 'incremental' },
                    { label: '超期复检 (stale)', value: 'stale' },
                    { label: '强制重刷 (force)', value: 'force' },
                  ]}
                />
              </Form.Item>
            </Col>
            <Col xs={12} md={4}>
              <Form.Item label="并发协程数" name="workers">
                <InputNumber min={1} max={64} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={4}>
              <Form.Item label="批量写 PG 数" name="batch_size">
                <InputNumber min={10} max={1000} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
            <Col xs={12} md={4}>
              <Form.Item label="最多扫描条数(0不限)" name="limit_count">
                <InputNumber min={0} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
          </Row>

          <Row gutter={12}>
            {watchMode === 'stale' ? (
              <Col xs={12} md={4}>
                <Form.Item label="超期天数" name="stale_days">
                  <InputNumber min={1} max={365} style={{ width: '100%' }} />
                </Form.Item>
              </Col>
            ) : null}
            <Col xs={12} md={6}>
              <Form.Item label="起始时间 (可选)" name="start_time">
                <Input placeholder="例如 2026-12-01" />
              </Form.Item>
            </Col>
            <Col xs={12} md={6}>
              <Form.Item label="截止时间 (可选)" name="end_time">
                <Input placeholder="例如 2026-12-31" />
              </Form.Item>
            </Col>
            <Col xs={24} md={8}>
              <Form.Item label="定向 episode_id（逗号/换行分隔，可选）" name="episode_ids_text">
                <Input placeholder="如 8c8d1b742c2641fbbf98fa644c77c756" />
              </Form.Item>
            </Col>
          </Row>

          <Space wrap size={16} style={{ marginBottom: 12 }}>
            <Form.Item name="retry_errors" valuePropName="checked" style={{ marginBottom: 0 }}>
              <Checkbox>重试历史 error 记录</Checkbox>
            </Form.Item>
            <Form.Item name="retry_empty" valuePropName="checked" style={{ marginBottom: 0 }}>
              <Checkbox>同时重试历史 empty 记录（适合银河2.1跨桶修复）</Checkbox>
            </Form.Item>
            {watchDataset === 'kupasi_v21' ? (
              <Form.Item name="include_deleted" valuePropName="checked" style={{ marginBottom: 0 }}>
                <Checkbox>包含 del_flag=1 记录</Checkbox>
              </Form.Item>
            ) : null}
          </Space>

          <div>
            <Button
              type="primary"
              icon={<PlayCircleOutlined />}
              loading={starting}
              disabled={Boolean(activeCheck)}
              onClick={() => void handleStart()}
            >
              {activeCheck ? '当前已有核查任务运行中' : '启动核查任务'}
            </Button>
          </div>
        </Form>
      </Card>

      <Card
        size="small"
        title="本地 SQLite 核查任务历史"
        extra={
          <Button size="small" icon={<ReloadOutlined />} loading={loadingJobs} onClick={() => void loadJobs()}>
            刷新
          </Button>
        }
      >
        <Table
          size="small"
          rowKey="check_job_id"
          loading={loadingJobs}
          columns={jobColumns}
          dataSource={jobs}
          scroll={{ x: 1000 }}
          pagination={{
            current: page,
            pageSize: 15,
            total: totalJobs,
            onChange: (p) => setPage(p),
          }}
        />
      </Card>
    </Space>
  );
};
