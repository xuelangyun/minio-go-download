import React from 'react';
import {
  Alert,
  Button,
  Checkbox,
  Modal,
  Select,
  Space,
  Spin,
  Statistic,
  Table,
  Tag,
  Tooltip,
  Row,
  Col,
  message,
} from 'antd';
import {
  CheckCircleOutlined,
  ExclamationCircleOutlined,
  FileExcelOutlined,
  SafetyCertificateOutlined,
} from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { downloadRunExcelReport, verifyDownloadRunData } from '../../api/downloadApi';
import type {
  DiskVerificationSummary,
  RunVerificationReport,
  VerifyIssueSample,
} from '../../types/consolidate';
import type { DownloadRunDisk } from '../../types/download';
import { BytesText } from '../../components/BytesText';

/** 批次或单盘核对弹窗属性 */
export interface VerifyRunModalProps {
  /** 是否打开弹窗 */
  open: boolean;
  /** 目标下载批次 ID */
  runId: string;
  /** 批次名称 */
  runName: string;
  /** 批次绑定磁盘列表 */
  disks: DownloadRunDisk[];
  /** 初始指定的单盘 UUID（为空表示全批次） */
  initialDiskUuid?: string;
  /** 关闭回调 */
  onClose: () => void;
}

const ISSUE_LABEL_MAP: Readonly<Record<string, { label: string; color: string }>> = {
  MISSING: { label: '缺失目录', color: 'error' },
  MISPLACED: { label: '跨盘偏移', color: 'warning' },
  SIZE_MISMATCH: { label: '大小不一致', color: 'orange' },
  DUPLICATE_RESIDUAL: { label: '残留重复', color: 'magenta' },
};

/** 批次与单盘高效数据核对弹窗（支持快速目录存在性核验、可选深度大小核对、归类残留重复检测与 Excel 导出联动） */
export const VerifyRunModal: React.FC<VerifyRunModalProps> = React.memo(({
  open,
  runId,
  runName,
  disks,
  initialDiskUuid = '',
  onClose,
}) => {
  const [scopeDiskUuid, setScopeDiskUuid] = React.useState(initialDiskUuid);
  const [deepCheckSize, setDeepCheckSize] = React.useState(false);
  const [loading, setLoading] = React.useState(false);
  const [exporting, setExporting] = React.useState(false);
  const [report, setReport] = React.useState<RunVerificationReport | null>(null);

  const runVerify = React.useCallback(
    async (targetDisk: string, deep: boolean) => {
      if (!runId) return;
      setLoading(true);
      try {
        const res = await verifyDownloadRunData(runId, {
          disk_uuid: targetDisk || undefined,
          deep_check_size: deep,
        });
        setReport(res);
      } catch (err) {
        message.error(err instanceof Error ? err.message : '数据核对失败');
      } finally {
        setLoading(false);
      }
    },
    [runId],
  );

  React.useEffect(() => {
    if (open) {
      setScopeDiskUuid(initialDiskUuid);
      setDeepCheckSize(false);
      setReport(null);
      void runVerify(initialDiskUuid, false);
    }
  }, [open, initialDiskUuid, runId, runVerify]);

  const handleExportExcel = async () => {
    if (!runId) return;
    setExporting(true);
    try {
      const filename = await downloadRunExcelReport(runId, runName);
      message.success(`已导出报表：${filename}`);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '导出 Excel 失败');
    } finally {
      setExporting(false);
    }
  };

  const diskColumns: ColumnsType<DiskVerificationSummary> = [
    {
      title: '磁盘 / 挂载点',
      key: 'disk',
      width: 210,
      render: (_, r) => (
        <div style={{ minWidth: 0 }}>
          <div style={{ fontWeight: 600, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
            {r.label}
          </div>
          <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>{r.mount_point || '-'}</div>
        </div>
      ),
    },
    {
      title: '在位',
      key: 'online',
      width: 82,
      render: (_, r) =>
        r.online ? (
          <Tag color="success" style={{ marginInlineEnd: 0 }}>在线</Tag>
        ) : (
          <Tooltip title={r.offline_reason || '磁盘离线'}>
            <Tag color="default" style={{ marginInlineEnd: 0 }}>离线</Tag>
          </Tooltip>
        ),
    },
    {
      title: '实盘通过 / 应落盘',
      key: 'items',
      width: 155,
      render: (_, r) => (
        <span className="tabular-nums">
          <strong style={{ color: r.missing_items > 0 ? '#cf1322' : '#389e0d' }}>
            {r.verified_items.toLocaleString()}
          </strong>{' '}
          / {r.completed_expected_items.toLocaleString()} 条
          {r.offline_unchecked_items > 0 ? (
            <div style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
              离线未验 {r.offline_unchecked_items.toLocaleString()} 条
            </div>
          ) : null}
        </span>
      ),
    },
    {
      title: '核验大小',
      key: 'bytes',
      width: 130,
      render: (_, r) => (
        <span className="tabular-nums">
          <BytesText bytes={r.online ? r.verified_bytes : r.completed_expected_bytes} />
        </span>
      ),
    },
    {
      title: '缺失 / 偏移 / 残留重复',
      key: 'anomalies',
      width: 175,
      render: (_, r) => (
        <Space size={4} wrap className="tabular-nums">
          {r.missing_items === 0 && r.size_mismatch_items === 0 && r.residual_duplicate_items === 0 ? (
            <Tag color="success" style={{ marginInlineEnd: 0 }}>无异常</Tag>
          ) : null}
          {r.missing_items > 0 ? (
            <Tag color="error" style={{ marginInlineEnd: 0 }}>缺 {r.missing_items}</Tag>
          ) : null}
          {r.misplaced_items > 0 ? (
            <Tag color="warning" style={{ marginInlineEnd: 0 }}>移位 {r.misplaced_items}</Tag>
          ) : null}
          {r.size_mismatch_items > 0 ? (
            <Tag color="orange" style={{ marginInlineEnd: 0 }}>大小差 {r.size_mismatch_items}</Tag>
          ) : null}
          {r.residual_duplicate_items > 0 ? (
            <Tag color="magenta" style={{ marginInlineEnd: 0 }}>残留重复 {r.residual_duplicate_items}</Tag>
          ) : null}
        </Space>
      ),
    },
    {
      title: '归类移入 / 移出',
      key: 'moved',
      width: 165,
      render: (_, r) =>
        r.moved_in_items > 0 || r.moved_out_items > 0 ? (
          <div className="tabular-nums" style={{ fontSize: 11, lineHeight: 1.45 }}>
            <div>入 {r.moved_in_items} 条 (<BytesText bytes={r.moved_in_bytes} />)</div>
            <div>出 {r.moved_out_items} 条 (<BytesText bytes={r.moved_out_bytes} />)</div>
          </div>
        ) : (
          <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>无移动记录</span>
        ),
    },
    {
      title: '随盘 CSV',
      key: 'csv',
      width: 85,
      render: (_, r) =>
        !r.online ? (
          <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>
        ) : r.manifest_csv_exists ? (
          <Tag color="blue" style={{ marginInlineEnd: 0 }}>存在</Tag>
        ) : r.completed_expected_items > 0 ? (
          <Tag color="warning" style={{ marginInlineEnd: 0 }}>缺失</Tag>
        ) : (
          <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>无需</span>
        ),
    },
    {
      title: '操作',
      key: 'act',
      width: 82,
      render: (_, r) => (
        <Button
          size="small"
          type="link"
          style={{ paddingInline: 0 }}
          onClick={() => {
            setScopeDiskUuid(r.disk_uuid);
            void runVerify(r.disk_uuid, deepCheckSize);
          }}
        >
          单盘复核
        </Button>
      ),
    },
  ];

  const issueColumns: ColumnsType<VerifyIssueSample> = [
    {
      title: '异常类型',
      dataIndex: 'issue_type',
      key: 'issue_type',
      width: 100,
      render: (t: string) => {
        const meta = ISSUE_LABEL_MAP[t] ?? { label: t, color: 'default' };
        return <Tag color={meta.color} style={{ marginInlineEnd: 0 }}>{meta.label}</Tag>;
      },
    },
    { title: '所属盘', dataIndex: 'disk_label', key: 'disk_label', width: 150, ellipsis: true },
    { title: '任务名', dataIndex: 'task_group', key: 'task_group', width: 160, ellipsis: true },
    { title: '相对路径', dataIndex: 'local_rel_path', key: 'local_rel_path', width: 230, ellipsis: true },
    {
      title: '应有大小',
      dataIndex: 'expected_bytes',
      key: 'expected_bytes',
      width: 105,
      render: (v: number) => <span className="tabular-nums"><BytesText bytes={v} /></span>,
    },
    { title: '说明', dataIndex: 'message', key: 'message', ellipsis: true },
  ];

  return (
    <Modal
      open={open}
      onCancel={onClose}
      width={1060}
      title={`数据核对：${runName}`}
      destroyOnClose
      footer={[
        <Button
          key="export"
          icon={<FileExcelOutlined />}
          loading={exporting}
          onClick={() => void handleExportExcel()}
        >
          导出 Excel 统计表
        </Button>,
        <Button key="close" type="primary" onClick={onClose}>
          关闭
        </Button>,
      ]}
    >
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 10, alignItems: 'center', justifyContent: 'space-between' }}>
          <Space wrap>
            <span>核对范围：</span>
            <Select
              size="small"
              style={{ width: 280 }}
              value={scopeDiskUuid}
              options={[
                { label: '全批次全部绑定盘', value: '' },
                ...disks.map((d) => ({ label: `${d.label} (${d.mount_point || '未知挂载'})`, value: d.disk_uuid })),
              ]}
              onChange={(val) => setScopeDiskUuid(val)}
            />
            <Checkbox
              checked={deepCheckSize}
              onChange={(e) => setDeepCheckSize(e.target.checked)}
            >
              深度核对内部文件大小（较慢）
            </Checkbox>
          </Space>
          <Button
            type="primary"
            size="small"
            icon={<SafetyCertificateOutlined />}
            loading={loading}
            onClick={() => void runVerify(scopeDiskUuid, deepCheckSize)}
          >
            开始核对
          </Button>
        </div>

        <Spin spinning={loading} tip="正在按物理盘顺序核验目录...">
          {report ? (
            <Space direction="vertical" size={12} style={{ width: '100%' }}>
              <Alert
                type={report.all_passed ? 'success' : report.missing_items > 0 || report.residual_duplicate_items > 0 ? 'error' : 'warning'}
                showIcon
                icon={report.all_passed ? <CheckCircleOutlined /> : <ExclamationCircleOutlined />}
                message={
                  report.all_passed
                    ? `核对通过（耗时 ${report.duration_ms}ms，${report.deep_check_size ? '已深度校验文件大小' : '快速文件夹存在性校验'}）`
                    : `核对发现异常或待确认项（耗时 ${report.duration_ms}ms）：缺失 ${report.missing_items} 条 · 偏移 ${report.misplaced_items} 条 · 大小差 ${report.size_mismatch_items} 条 · 残留重复 ${report.residual_duplicate_items} 条 · 离线未验 ${report.offline_unchecked_items} 条`
                }
                description={
                  <span className="tabular-nums" style={{ fontSize: 12 }}>
                    批次总况：共 {report.run_total_items.toLocaleString()} 条（完成 {report.run_completed_items.toLocaleString()} · 空跳过 {report.run_skipped_empty_items.toLocaleString()} · 失败 {report.run_failed_items.toLocaleString()} · 待处理 {report.run_pending_items.toLocaleString()} · 待分配 {report.unassigned_items.toLocaleString()}）
                    {report.moved_total_items > 0 ? (
                      <> · 已累计归类移动 {report.moved_total_items.toLocaleString()} 条（<BytesText bytes={report.moved_total_bytes} />）</>
                    ) : null}
                  </span>
                }
              />

              <Row gutter={[12, 12]}>
                <Col xs={12} md={6}>
                  <Statistic
                    title="实盘存在条数"
                    value={report.verified_items}
                    valueStyle={{ color: '#389e0d', fontSize: 20, fontVariantNumeric: 'tabular-nums' }}
                  />
                </Col>
                <Col xs={12} md={6}>
                  <Statistic
                    title="实盘有效大小"
                    formatter={() => <span className="tabular-nums" style={{ fontSize: 20 }}><BytesText bytes={report.verified_bytes} /></span>}
                  />
                </Col>
                <Col xs={12} md={6}>
                  <Statistic
                    title="缺失 / 大小异常"
                    value={`${report.missing_items} / ${report.size_mismatch_items}`}
                    valueStyle={{
                      color: report.missing_items > 0 || report.size_mismatch_items > 0 ? '#cf1322' : undefined,
                      fontSize: 20,
                      fontVariantNumeric: 'tabular-nums',
                    }}
                  />
                </Col>
                <Col xs={12} md={6}>
                  <Statistic
                    title="归类残留重复 / 离线未验"
                    value={`${report.residual_duplicate_items} / ${report.offline_unchecked_items}`}
                    valueStyle={{
                      color: report.residual_duplicate_items > 0 ? '#c41d7f' : undefined,
                      fontSize: 20,
                      fontVariantNumeric: 'tabular-nums',
                    }}
                  />
                </Col>
              </Row>

              <Table
                size="small"
                rowKey="disk_uuid"
                columns={diskColumns}
                dataSource={report.disks}
                pagination={false}
                scroll={{ x: 1000 }}
              />

              {report.issues.length > 0 ? (
                <div>
                  <div style={{ fontWeight: 600, marginBottom: 6, fontSize: 13 }}>
                    异常明细样本（显示 {report.issues.length} 条{report.has_more_issues ? '，尚有更多未展开' : ''}）
                  </div>
                  <Table
                    size="small"
                    rowKey={(r) => `${r.issue_type}_${r.disk_uuid}_${r.item_id}`}
                    columns={issueColumns}
                    dataSource={report.issues}
                    pagination={{ pageSize: 8, size: 'small' }}
                    scroll={{ x: 960 }}
                  />
                </div>
              ) : null}
            </Space>
          ) : (
            <div style={{ height: 120 }} />
          )}
        </Spin>
      </Space>
    </Modal>
  );
});
