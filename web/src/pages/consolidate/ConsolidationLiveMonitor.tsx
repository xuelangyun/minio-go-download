import React from 'react';
import {
  Alert,
  Button,
  Card,
  Col,
  Popconfirm,
  Progress,
  Row,
  Space,
  Statistic,
  Table,
  Tag,
  Tooltip,
} from 'antd';
import {
  PauseCircleOutlined,
  PlayCircleOutlined,
  StopOutlined,
} from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type {
  ConsolidationDiskTelemetry,
  ConsolidationGroupProgress,
  ConsolidationJobTelemetry,
} from '../../types/consolidate';
import { BytesText } from '../../components/BytesText';
import { DurationText } from '../../components/DurationText';
import { StatusTag } from '../../components/StatusTag';

const ROLE_META: Readonly<Record<string, { label: string; color: string }>> = {
  IDLE: { label: '空闲待命', color: 'default' },
  READING: { label: '读入内存', color: 'processing' },
  WRITING: { label: '顺序落盘', color: 'purple' },
};

const GROUP_STATE_META: Readonly<Record<string, { label: string; color: string }>> = {
  PENDING: { label: '排队中', color: 'default' },
  RUNNING: { label: '搬移中', color: 'processing' },
  DONE: { label: '已完成', color: 'success' },
  SKIPPED: { label: '已跳过', color: 'warning' },
};

/** 归类任务组实时进度列定义（模块级常量避免 500ms SSE 重建表格） */
const GROUP_PROGRESS_COLUMNS: ColumnsType<ConsolidationGroupProgress> = [
  { title: '任务名称', dataIndex: 'task_group', key: 'task_group', width: 220, ellipsis: true },
  { title: '目标盘', dataIndex: 'target_label', key: 'target_label', width: 160, ellipsis: true },
  {
    title: '状态',
    dataIndex: 'state',
    key: 'state',
    width: 90,
    render: (st: string) => {
      const meta = GROUP_STATE_META[st] ?? { label: st, color: 'default' };
      return <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>{meta.label}</Tag>;
    },
  },
  {
    title: '进度',
    key: 'progress',
    width: 240,
    render: (_, g) => {
      const pct = g.total_items > 0 ? Math.min(100, Math.round((g.done_items / g.total_items) * 100)) : 0;
      return (
        <div className="tabular-nums">
          <Progress
            percent={pct}
            size="small"
            status={g.state === 'DONE' ? 'success' : g.state === 'RUNNING' ? 'active' : 'normal'}
            style={{ marginBottom: 0 }}
          />
          <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
            {g.done_items} / {g.total_items} 条 · <BytesText bytes={g.done_bytes} /> / <BytesText bytes={g.total_bytes} />
          </div>
        </div>
      );
    },
  },
];

/** 归类执行监控子组件属性 */
export interface ConsolidationLiveMonitorProps {
  /** 初次加载或刚启动时的兜底快照 */
  fallbackJob: ConsolidationJobTelemetry | null;
  /** 控制按钮请求是否进行中 */
  controlling: boolean;
  /** 暂停、恢复或取消回调 */
  onJobAction: (action: 'pause' | 'resume' | 'cancel', jobId: string) => void | Promise<void>;
}

/** 独立订阅 500ms 归类遥测 SSE 的实时监控卡片，隔离父页面下拉框与计划表重渲染 */
export const ConsolidationLiveMonitor: React.FC<ConsolidationLiveMonitorProps> = React.memo(({
  fallbackJob,
  controlling,
  onJobAction,
}) => {
  const liveJob = useTelemetryStore((s) => s.activeConsolidation);
  const activeJob = liveJob ?? fallbackJob;

  if (!activeJob) {
    return null;
  }

  const jobPct = activeJob.total_bytes > 0
    ? Math.min(100, Math.round((activeJob.done_bytes / activeJob.total_bytes) * 100))
    : 0;

  return (
    <Card
      size="small"
      title={
        <Space size={8} wrap>
          <span>归类执行监控：{activeJob.run_name}</span>
          <StatusTag status={activeJob.status} />
          <span style={{ fontSize: 12, fontWeight: 400, color: 'var(--text-secondary)' }}>
            {activeJob.current_step}
          </span>
        </Space>
      }
      extra={
        <Space wrap>
          {activeJob.status === 'RUNNING' ? (
            <Button
              icon={<PauseCircleOutlined />}
              loading={controlling}
              onClick={() => void onJobAction('pause', activeJob.job_id)}
            >
              暂停归类
            </Button>
          ) : null}
          {activeJob.status === 'PAUSED' ? (
            <Button
              type="primary"
              icon={<PlayCircleOutlined />}
              loading={controlling}
              onClick={() => void onJobAction('resume', activeJob.job_id)}
            >
              继续执行
            </Button>
          ) : null}
          {activeJob.status === 'RUNNING' || activeJob.status === 'PAUSED' ? (
            <Popconfirm
              title="确认取消当前归类作业？"
              description="已完成移动的数据完整保留在目标盘，未完成项保留在源盘，不会丢失或重复。"
              okText="确认取消"
              cancelText="继续执行"
              okButtonProps={{ danger: true }}
              onConfirm={() => void onJobAction('cancel', activeJob.job_id)}
            >
              <Button danger icon={<StopOutlined />} loading={controlling}>
                取消归类
              </Button>
            </Popconfirm>
          ) : null}
        </Space>
      }
    >
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        {activeJob.status === 'FAILED' && activeJob.last_error ? (
          <Alert
            type="error"
            showIcon
            message="归类作业异常中止"
            description={activeJob.last_error}
          />
        ) : null}

        {activeJob.status === 'COMPLETED' && activeJob.emptied_disk_labels && activeJob.emptied_disk_labels.length > 0 ? (
          <Alert
            type="success"
            showIcon
            message={`归类完成，已腾空可复用源盘：${activeJob.emptied_disk_labels.join('、')}`}
            description="上述磁盘在本批次内已无归属条目且旧随盘 CSV 已清理，可直接用于承接后续批次或安全拔出。"
          />
        ) : null}

        <Row gutter={[16, 12]}>
          <Col xs={12} md={6}>
            <Statistic
              title="实时吞吐速率"
              value={activeJob.speed_mbps.toFixed(1)}
              suffix="MB/s"
              valueStyle={{ color: '#1677ff', fontVariantNumeric: 'tabular-nums' }}
            />
          </Col>
          <Col xs={12} md={6}>
            <Statistic
              title="已移动 / 总条数"
              value={`${activeJob.done_items} / ${activeJob.total_items}`}
              suffix={<span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>({activeJob.done_groups}/{activeJob.total_groups} 组)</span>}
              valueStyle={{ fontVariantNumeric: 'tabular-nums' }}
            />
          </Col>
          <Col xs={12} md={6}>
            <Statistic
              title="已移动 / 总大小"
              formatter={() => (
                <span className="tabular-nums">
                  <BytesText bytes={activeJob.done_bytes} /> / <BytesText bytes={activeJob.total_bytes} />
                </span>
              )}
            />
          </Col>
          <Col xs={12} md={6}>
            <Statistic
              title="内存缓冲 / ETA"
              formatter={() => (
                <span className="tabular-nums" style={{ fontSize: 18 }}>
                  <BytesText bytes={activeJob.mem_used_bytes} /> / <DurationText seconds={activeJob.eta_seconds} />
                </span>
              )}
            />
          </Col>
        </Row>

        <Progress
          percent={jobPct}
          status={
            activeJob.status === 'COMPLETED'
              ? 'success'
              : activeJob.status === 'FAILED'
                ? 'exception'
                : activeJob.status === 'RUNNING'
                  ? 'active'
                  : 'normal'
          }
        />

        <div className="disk-card-grid">
          {activeJob.disks.map((d: ConsolidationDiskTelemetry) => {
            const roleMeta = ROLE_META[d.role] ?? { label: d.role, color: 'default' };
            const borderCol =
              d.role === 'READING' ? '#1677ff' : d.role === 'WRITING' ? '#722ed1' : undefined;
            return (
              <article key={d.disk_uuid} className="disk-card-article" aria-label={`归类磁盘 ${d.label}`}>
                <Card
                  size="small"
                  style={{ borderColor: borderCol }}
                  title={
                    <Space size={6}>
                      <strong>{d.label}</strong>
                      {d.media_type ? <Tag style={{ marginInlineEnd: 0 }}>{d.media_type}</Tag> : null}
                    </Space>
                  }
                  extra={<Tag color={roleMeta.color} style={{ marginInlineEnd: 0 }}>{roleMeta.label}</Tag>}
                >
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 6, fontSize: 12 }}>
                    <div className="tabular-nums" style={{ display: 'flex', justifyContent: 'space-between' }}>
                      <span style={{ color: 'var(--text-secondary)' }}>当前速率</span>
                      <strong>{d.speed_mbps.toFixed(1)} MB/s</strong>
                    </div>
                    <div className="tabular-nums" style={{ display: 'flex', justifyContent: 'space-between' }}>
                      <span style={{ color: 'var(--text-secondary)' }}>已移入 / 移出</span>
                      <span>
                        入 {d.moved_in_items} (<BytesText bytes={d.moved_in_bytes} />) · 出 {d.moved_out_items} (<BytesText bytes={d.moved_out_bytes} />)
                      </span>
                    </div>
                    <div className="tabular-nums" style={{ display: 'flex', justifyContent: 'space-between' }}>
                      <span style={{ color: 'var(--text-secondary)' }}>实时剩余空间</span>
                      <span><BytesText bytes={d.free_bytes} /></span>
                    </div>
                    {d.current_full_path ? (
                      <Tooltip title={d.current_full_path}>
                        <div
                          style={{
                            padding: '5px 8px',
                            borderRadius: 4,
                            background: 'var(--surface-muted)',
                            fontSize: 11,
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                          }}
                        >
                          <div>
                            <strong>{d.current_task}</strong>
                            {d.peer_disk_label ? ` (${d.role === 'READING' ? '→' : '←'} ${d.peer_disk_label})` : ''}
                          </div>
                          <div style={{ color: 'var(--text-secondary)', overflow: 'hidden', textOverflow: 'ellipsis' }}>
                            {d.current_full_path}
                          </div>
                        </div>
                      </Tooltip>
                    ) : (
                      <div style={{ fontSize: 11, color: 'var(--text-secondary)', padding: '5px 8px' }}>
                        当前无活跃读写路径
                      </div>
                    )}
                  </div>
                </Card>
              </article>
            );
          })}
        </div>

        <Table
          size="small"
          rowKey="task_group"
          columns={GROUP_PROGRESS_COLUMNS}
          dataSource={activeJob.groups}
          pagination={{ pageSize: 8, size: 'small' }}
          scroll={{ x: 760 }}
        />
      </Space>
    </Card>
  );
});
