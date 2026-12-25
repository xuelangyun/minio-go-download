import React from 'react';
import {
  Alert,
  Button,
  Checkbox,
  Modal,
  Space,
  Spin,
  Tag,
  Typography,
  message,
} from 'antd';
import { ArrowDownOutlined, ArrowUpOutlined, ReloadOutlined } from '@ant-design/icons';
import { fetchDisks } from '../../api/diskApi';
import { resumeDownloadRun } from '../../api/downloadApi';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type { RegisteredDiskView } from '../../types/disk';
import type { DownloadRunDisk } from '../../types/download';
import { BytesText } from '../../components/BytesText';

/** 恢复并重分配选盘弹窗属性 */
export interface ReassignDisksModalProps {
  /** 是否打开 */
  open: boolean;
  /** 当前批次 ID */
  runId: string;
  /** 当前批次名称 */
  runName: string;
  /** 当前批次已绑定的磁盘列表 */
  boundDisks: DownloadRunDisk[];
  /** 关闭回调 */
  onClose: () => void;
  /** 重分配成功回调 */
  onReassigned: () => void;
}

/** 恢复并重分配选盘弹窗：支持显式勾选要追加或重新激活的目标盘，多批次并行时绝不误拉其他批次的在线盘 */
export const ReassignDisksModal: React.FC<ReassignDisksModalProps> = ({
  open,
  runId,
  runName,
  boundDisks,
  onClose,
  onReassigned,
}) => {
  const [disks, setDisks] = React.useState<RegisteredDiskView[]>([]);
  const [selectedUuids, setSelectedUuids] = React.useState<string[]>([]);
  const [loading, setLoading] = React.useState(false);
  const [submitting, setSubmitting] = React.useState(false);

  const activeRuns = useTelemetryStore((s) => s.activeRuns);

  // 统计哪些磁盘正被其他运行中的批次使用（用于标黄防误选）
  const busyByOtherRuns = React.useMemo(() => {
    const map: Record<string, string[]> = {};
    for (const r of activeRuns) {
      if (r.run_id === runId) continue;
      for (const d of r.disks ?? []) {
        if (d.runtime_state === 'ONLINE' || d.runtime_state === 'WAITING_RECONNECT') {
          if (!map[d.disk_uuid]) {
            map[d.disk_uuid] = [];
          }
          map[d.disk_uuid].push(r.run_name);
        }
      }
    }
    return map;
  }, [activeRuns, runId]);

  const boundMap = React.useMemo(() => {
    const m: Record<string, DownloadRunDisk> = {};
    for (const d of boundDisks) {
      m[d.disk_uuid] = d;
    }
    return m;
  }, [boundDisks]);

  const loadDisks = React.useCallback(async () => {
    setLoading(true);
    try {
      const list = await fetchDisks();
      setDisks(list);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加载已注册磁盘失败');
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    if (open) {
      setSelectedUuids([]);
      void loadDisks();
    }
  }, [open, loadDisks]);

  const toggleDisk = (uuid: string, checked: boolean) => {
    setSelectedUuids((prev) =>
      checked ? (prev.includes(uuid) ? prev : [...prev, uuid]) : prev.filter((id) => id !== uuid),
    );
  };

  const moveDisk = (uuid: string, delta: number) => {
    setSelectedUuids((prev) => {
      const idx = prev.indexOf(uuid);
      if (idx < 0) return prev;
      const next = idx + delta;
      if (next < 0 || next >= prev.length) return prev;
      const copy = [...prev];
      const [item] = copy.splice(idx, 1);
      copy.splice(next, 0, item);
      return copy;
    });
  };

  const diskMap = React.useMemo(() => {
    const m: Record<string, RegisteredDiskView> = {};
    for (const d of disks) {
      m[d.disk_uuid] = d;
    }
    return m;
  }, [disks]);

  const handleSubmit = async () => {
    if (!runId) return;
    setSubmitting(true);
    try {
      await resumeDownloadRun(runId, { disk_uuids: selectedUuids });
      message.success(
        selectedUuids.length > 0
          ? `已仅将选中的 ${selectedUuids.length} 块盘加入「${runName}」并触发重分配`
          : `已按本批次现有在线盘尝试重分配待处理条目`,
      );
      onReassigned();
      onClose();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '恢复并重分配失败');
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Modal
      title={`选择要追加到「${runName}」的目标盘`}
      width={760}
      open={open}
      onCancel={onClose}
      destroyOnClose
      footer={[
        <Button key="reload" icon={<ReloadOutlined />} loading={loading} onClick={() => void loadDisks()}>
          刷新磁盘列表
        </Button>,
        <Button key="cancel" onClick={onClose} disabled={submitting}>
          取消
        </Button>,
        <Button
          key="submit"
          type="primary"
          loading={submitting}
          disabled={loading}
          onClick={() => void handleSubmit()}
        >
          {selectedUuids.length > 0
            ? `确认加入选中的 ${selectedUuids.length} 块盘并重分配`
            : '不加新盘，仅按现有在线盘重分配'}
        </Button>,
      ]}
    >
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        <Alert
          type="info"
          showIcon
          message="精准选盘保护：系统严格只接入下方你勾选的磁盘，绝不会自动拉入其他并发批次正在使用的在线盘。"
          description="如需加入新插硬盘，请先在「磁盘管理与测速」扫描注册，再点左下角「刷新磁盘列表」勾选即可。"
        />

        {loading && disks.length === 0 ? (
          <div style={{ display: 'flex', justifyContent: 'center', padding: 32 }}>
            <Spin tip="正在读取磁盘实时容量与在线状态..." />
          </div>
        ) : disks.length === 0 ? (
          <Alert type="warning" showIcon message="当前尚未注册任何磁盘，请先前往「磁盘管理与测速」注册。" />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 6, maxHeight: 360, overflowY: 'auto' }}>
            {disks.map((d) => {
              const idx = selectedUuids.indexOf(d.disk_uuid);
              const checked = idx >= 0;
              const disabled = !d.online || !d.enabled;
              const bound = boundMap[d.disk_uuid];
              const otherRuns = busyByOtherRuns[d.disk_uuid] ?? [];
              return (
                <div
                  key={d.disk_uuid}
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 8,
                    padding: '7px 10px',
                    borderRadius: 6,
                    border: checked ? '1px solid var(--border-active)' : '1px solid var(--border-subtle)',
                    background: disabled
                      ? 'var(--surface-muted)'
                      : checked
                        ? 'var(--surface-active)'
                        : 'var(--surface-elevated)',
                  }}
                >
                  <Space wrap size={6}>
                    <Checkbox
                      disabled={disabled}
                      checked={checked}
                      onChange={(e) => toggleDisk(d.disk_uuid, e.target.checked)}
                    />
                    <strong>{d.label}</strong>
                    {d.media_type === 'HDD' ? (
                      <Tag color="gold" style={{ marginInlineEnd: 0 }}>
                        HDD
                      </Tag>
                    ) : d.media_type === 'SSD' ? (
                      <Tag color="cyan" style={{ marginInlineEnd: 0 }}>
                        SSD
                      </Tag>
                    ) : null}
                    <Tag style={{ marginInlineEnd: 0 }}>{d.mount_point}</Tag>
                    {!d.enabled ? (
                      <Tag color="default" style={{ marginInlineEnd: 0 }}>
                        已停用
                      </Tag>
                    ) : d.online ? (
                      <Tag color="success" style={{ marginInlineEnd: 0 }}>
                        可用 <BytesText bytes={d.usable_bytes} />
                      </Tag>
                    ) : (
                      <Tag color="error" style={{ marginInlineEnd: 0 }}>
                        离线
                      </Tag>
                    )}
                    {bound ? (
                      <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                        已在本批次 ({bound.runtime_state})
                      </Tag>
                    ) : null}
                    {otherRuns.length > 0 ? (
                      <Tag color="orange" style={{ marginInlineEnd: 0 }}>
                        其他批次占用：{otherRuns.join('、')}
                      </Tag>
                    ) : null}
                  </Space>

                  {checked ? (
                    <Space size={4}>
                      <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                        #{idx + 1}
                      </Tag>
                      <Button
                        size="small"
                        icon={<ArrowUpOutlined />}
                        disabled={idx === 0}
                        onClick={() => moveDisk(d.disk_uuid, -1)}
                      />
                      <Button
                        size="small"
                        icon={<ArrowDownOutlined />}
                        disabled={idx === selectedUuids.length - 1}
                        onClick={() => moveDisk(d.disk_uuid, 1)}
                      />
                    </Space>
                  ) : null}
                </div>
              );
            })}
          </div>
        )}

        {selectedUuids.length > 0 ? (
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            本次追加顺序：{selectedUuids.map((id, i) => `${i + 1}. ${diskMap[id]?.label ?? id}`).join(' -> ')}
          </Typography.Text>
        ) : null}
      </Space>
    </Modal>
  );
};
