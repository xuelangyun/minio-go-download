import React from 'react';
import {
  Alert,
  Button,
  Checkbox,
  Descriptions,
  Modal,
  Radio,
  Space,
  Spin,
  Table,
  Tag,
  Typography,
  message,
} from 'antd';
import { DeleteOutlined, ReloadOutlined, WarningOutlined } from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { previewRemoveRunDisk, removeRunDisk } from '../../api/downloadApi';
import type { ReassignResult, RemoveDiskItemPreview, RemoveDiskPreview } from '../../types/download';
import { BytesText } from '../../components/BytesText';

/** 单盘移出并改派确认弹窗属性 */
export interface RemoveDiskModalProps {
  /** 是否打开 */
  open: boolean;
  /** 批次 ID */
  runId: string;
  /** 目标磁盘 UUID */
  diskUuid: string;
  /** 磁盘显示名称（加载前兜底展示） */
  diskLabel: string;
  /** 关闭回调 */
  onClose: () => void;
  /** 移出成功回调 */
  onRemoved: (res: ReassignResult) => void;
}

type RemoveMode = 'pending_only' | 'delete_completed';

/** 单盘移出并改派确认弹窗：支持仅移出未完成项，或核对确认待删目录后物理删除本批次已完成数据并全部改派 */
export const RemoveDiskModal: React.FC<RemoveDiskModalProps> = ({
  open,
  runId,
  diskUuid,
  diskLabel,
  onClose,
  onRemoved,
}) => {
  const [loading, setLoading] = React.useState(false);
  const [submitting, setSubmitting] = React.useState(false);
  const [preview, setPreview] = React.useState<RemoveDiskPreview | null>(null);
  const [loadErr, setLoadErr] = React.useState('');
  const [mode, setMode] = React.useState<RemoveMode>('pending_only');
  const [confirmChecked, setConfirmChecked] = React.useState(false);

  const loadPreview = React.useCallback(async () => {
    if (!runId || !diskUuid) return;
    setLoading(true);
    setLoadErr('');
    try {
      const data = await previewRemoveRunDisk(runId, diskUuid);
      setPreview(data);
    } catch (err) {
      setLoadErr(err instanceof Error ? err.message : '加载移出预检信息失败');
    } finally {
      setLoading(false);
    }
  }, [runId, diskUuid]);

  React.useEffect(() => {
    if (open) {
      setMode('pending_only');
      setConfirmChecked(false);
      setPreview(null);
      void loadPreview();
    }
  }, [open, loadPreview]);

  const hasHistoryToClean =
    (preview?.completed_items ?? 0) > 0 ||
    (preview?.skipped_empty_items ?? 0) > 0 ||
    (preview?.failed_items ?? 0) > 0;
  const isDeleteMode = mode === 'delete_completed';
  const canDeletePhysical = Boolean(preview?.disk_online);
  const needExplicitConfirm = isDeleteMode && hasHistoryToClean;

  const handleConfirm = async () => {
    if (!runId || !diskUuid) return;
    if (isDeleteMode && !canDeletePhysical) {
      message.error('磁盘当前离线或挂载异常，无法安全删除盘内已完成数据');
      return;
    }
    if (needExplicitConfirm && !confirmChecked) {
      message.warning('请先核对待删除目录并勾选确认框');
      return;
    }
    setSubmitting(true);
    try {
      const res = await removeRunDisk(runId, diskUuid, {
        delete_completed_data: isDeleteMode,
      });
      const parts: string[] = [];
      if ((res.deleted_completed_items ?? 0) > 0) {
        parts.push(`已删除 ${res.deleted_completed_items} 条已完成数据`);
      }
      if (res.reassigned_count > 0) {
        parts.push(`已改派 ${res.reassigned_count} 条到本批次其他在线盘`);
      }
      if (res.unassigned_count > 0) {
        parts.push(`${res.unassigned_count} 条已挂起等待选盘重分配`);
      }
      if (res.disk_removed) {
        parts.push('该盘已从本批次彻底移除');
      }
      message.success(parts.length > 0 ? `操作完成：${parts.join('，')}` : '已将磁盘移出本批次');
      onRemoved(res);
      onClose();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '移出并改派失败');
    } finally {
      setSubmitting(false);
    }
  };

  const columns: ColumnsType<RemoveDiskItemPreview> = [
    {
      title: '业务 ID',
      dataIndex: 'episode_id',
      key: 'episode_id',
      width: 140,
      ellipsis: true,
    },
    {
      title: '待物理删除目录路径',
      dataIndex: 'full_path',
      key: 'full_path',
      ellipsis: true,
      render: (fullPath: string, row) => (
        <Typography.Text code style={{ fontSize: 11 }} title={fullPath || row.local_rel_path}>
          {fullPath || row.local_rel_path}
        </Typography.Text>
      ),
    },
    {
      title: '大小 / 文件数',
      key: 'size',
      width: 130,
      render: (_, row) => (
        <span className="tabular-nums" style={{ fontSize: 12 }}>
          <BytesText bytes={row.actual_bytes} /> ({row.file_count})
        </span>
      ),
    },
    {
      title: '盘内状态',
      dataIndex: 'exists_on_disk',
      key: 'exists_on_disk',
      width: 112,
      render: (exists: boolean, row) =>
        row.shared_by_other_run ? (
          <Tag color="orange" style={{ marginInlineEnd: 0 }}>
            他批共用保留
          </Tag>
        ) : exists ? (
          <Tag color="red" style={{ marginInlineEnd: 0 }}>
            将被删除
          </Tag>
        ) : (
          <Tag style={{ marginInlineEnd: 0 }}>已不存在</Tag>
        ),
    },
  ];

  return (
    <Modal
      title={`移出磁盘并改派：${preview?.label || diskLabel}`}
      width={780}
      open={open}
      onCancel={onClose}
      destroyOnClose
      footer={[
        <Button key="refresh" icon={<ReloadOutlined />} loading={loading} onClick={() => void loadPreview()}>
          刷新核对
        </Button>,
        <Button key="cancel" onClick={onClose} disabled={submitting}>
          取消
        </Button>,
        <Button
          key="ok"
          type="primary"
          danger={isDeleteMode}
          icon={isDeleteMode ? <DeleteOutlined /> : undefined}
          loading={submitting}
          disabled={
            loading ||
            !preview ||
            (isDeleteMode && !canDeletePhysical) ||
            (needExplicitConfirm && !confirmChecked)
          }
          onClick={() => void handleConfirm()}
        >
          {isDeleteMode ? '确认删除已完成数据并改派' : '确认移出未完成项并改派'}
        </Button>,
      ]}
    >
      {loading && !preview ? (
        <div style={{ display: 'flex', justifyContent: 'center', padding: 36 }}>
          <Spin tip="正在读取该盘待改派与已完成数据明细..." />
        </div>
      ) : loadErr ? (
        <Alert type="error" showIcon message={loadErr} />
      ) : preview ? (
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          {preview.other_active_run_names && preview.other_active_run_names.length > 0 ? (
            <Alert
              type="info"
              showIcon
              message={`该盘同时正在服务其他活跃批次：${preview.other_active_run_names.join('、')}`}
              description="本次移出与清理仅针对当前批次的数据目录、.staging 残片及本批次随盘 CSV，绝不会中断或触碰其他批次的数据。"
            />
          ) : null}

          <Descriptions size="small" bordered column={2}>
            <Descriptions.Item label="挂载点">{preview.mount_point || '-'}</Descriptions.Item>
            <Descriptions.Item label="磁盘状态">
              {preview.disk_online ? <Tag color="success">在线可访问</Tag> : <Tag color="error">离线 / 不可访问</Tag>}
            </Descriptions.Item>
            <Descriptions.Item label="数据根目录" span={2}>
              <Typography.Text code style={{ fontSize: 12 }}>
                {preview.data_root || '-'}
              </Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label="未完成待改派">
              <strong className="tabular-nums">{preview.pending_items} 条</strong>
            </Descriptions.Item>
            <Descriptions.Item label="本批次已完成">
              <strong className="tabular-nums">
                {preview.completed_items} 条（<BytesText bytes={preview.completed_bytes} />）
              </strong>
              {preview.skipped_empty_items > 0 || preview.failed_items > 0 ? (
                <span style={{ marginLeft: 6, fontSize: 12, color: 'var(--text-secondary)' }}>
                  空跳过 {preview.skipped_empty_items} / 失败 {preview.failed_items}
                </span>
              ) : null}
            </Descriptions.Item>
          </Descriptions>

          <div>
            <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
              选择移出方式（无需整批暂停，也不影响其他盘与其他批次）：
            </Typography.Text>
            <Radio.Group
              value={mode}
              onChange={(e) => {
                setMode(e.target.value as RemoveMode);
                setConfirmChecked(false);
              }}
              style={{ width: '100%' }}
            >
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                <div
                  style={{
                    padding: '8px 12px',
                    borderRadius: 6,
                    border:
                      mode === 'pending_only'
                        ? '1px solid var(--border-active)'
                        : '1px solid var(--border-subtle)',
                  }}
                >
                  <Radio value="pending_only">
                    <strong>仅移出未完成队列并改派（保留已完成数据）</strong>
                  </Radio>
                  <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginLeft: 24, marginTop: 2 }}>
                    立即中止该盘在途下载并清理本批次 .staging 残片，仅将 {preview.pending_items}{' '}
                    条未完成项改派给其他在线盘（无可用盘时挂起待选新盘）。已落盘的 {preview.completed_items}{' '}
                    条数据与随盘清单完整保留。
                    {preview.pending_items === 0 && hasHistoryToClean ? (
                      <span style={{ color: '#d46b08', marginLeft: 6 }}>
                        （当前已无未完成项，如需清除并重下已完成数据请选下方选项）
                      </span>
                    ) : null}
                  </div>
                </div>

                <div
                  style={{
                    padding: '8px 12px',
                    borderRadius: 6,
                    border:
                      mode === 'delete_completed'
                        ? '1px solid #ff4d4f'
                        : '1px solid var(--border-subtle)',
                    background: mode === 'delete_completed' ? 'rgba(255, 77, 79, 0.04)' : undefined,
                  }}
                >
                  <Radio value="delete_completed" disabled={!canDeletePhysical}>
                    <strong style={{ color: mode === 'delete_completed' ? '#cf1322' : undefined }}>
                      同时物理删除该盘本批次已完成数据，并全部重新改派
                    </strong>
                  </Radio>
                  <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginLeft: 24, marginTop: 2 }}>
                    物理删除该盘上本批次已落盘的 {preview.completed_items} 个目录（共{' '}
                    <BytesText bytes={preview.completed_bytes} />）及本批次随盘清单（若同盘其他未取消批次也引用同名目录会自动保留不误删），随后将本盘全部条目重置为待下载并改派，并将该盘从本批次彻底移出。
                    {!canDeletePhysical ? (
                      <span style={{ color: '#cf1322', marginLeft: 6 }}>
                        （磁盘当前离线，无法执行物理删除）
                      </span>
                    ) : null}
                  </div>
                </div>
              </Space>
            </Radio.Group>
          </div>

          {isDeleteMode ? (
            <Space direction="vertical" size={8} style={{ width: '100%' }}>
              <Alert
                type="error"
                showIcon
                icon={<WarningOutlined />}
                message={`高危核对：即将永久物理删除 ${preview.completed_items} 个已完成目录（共 ${(
                  preview.completed_bytes /
                  1024 ** 3
                ).toFixed(2)} GB）${preview.manifest_csv_exists ? ' 及本批次随盘 CSV' : ''}`}
                description={
                  <Space direction="vertical" size={2}>
                    <span>
                      执行前会先中止该盘本批次在途下载；若在点击确认前刚有新条目落盘完成，也会一并按本批次规则清理并重置改派。
                    </span>
                    {preview.manifest_csv_exists ? (
                      <span>
                        待删随盘清单：<Typography.Text code>{preview.manifest_csv_path}</Typography.Text>
                      </span>
                    ) : null}
                  </Space>
                }
              />

              {preview.completed_sample.length > 0 ? (
                <div>
                  <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginBottom: 4 }}>
                    待删除目录核对清单（{preview.has_more_completed ? `仅展示前 ${preview.completed_sample.length} 条，共 ${preview.completed_items} 条均将被删除` : `共 ${preview.completed_sample.length} 条`}）：
                  </div>
                  <Table
                    size="small"
                    rowKey="item_id"
                    columns={columns}
                    dataSource={preview.completed_sample}
                    pagination={false}
                    scroll={{ y: 210 }}
                  />
                </div>
              ) : (
                <Alert
                  type="info"
                  showIcon
                  message="当前该盘尚无已完成数据目录，将直接清理残片并重置本盘所有条目改派。"
                />
              )}

              {needExplicitConfirm ? (
                <Checkbox
                  checked={confirmChecked}
                  onChange={(e) => setConfirmChecked(e.target.checked)}
                  style={{ color: '#cf1322', fontWeight: 500 }}
                >
                  我已逐项核对上述待删除目录路径，确认永久删除本批次在该盘的 {preview.completed_items}{' '}
                  条已完成数据并全部重新改派
                </Checkbox>
              ) : null}
            </Space>
          ) : null}
        </Space>
      ) : null}
    </Modal>
  );
};
