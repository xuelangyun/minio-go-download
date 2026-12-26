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
import type { ActiveRunTelemetry } from '../../types/telemetry';
import { BytesText } from '../../components/BytesText';

const EMPTY_ACTIVE_RUNS: ActiveRunTelemetry[] = [];
const OVERSUBSCRIBE_TOLERANCE_BYTES = 1024 * 1024 * 1024; // 1 GiB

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
  /** 当前批次是否已在后端运行中（用于区分文案） */
  isRunLive: boolean;
  /** 批次总条数兜底（非活跃态估算待分配数） */
  fallbackTotalItems: number;
  /** 批次预估总字节兜底（非活跃态估算待分配体积） */
  fallbackExpectedBytes: number;
  /** 详情接口独立返回的待分配条数 */
  fallbackUnassignedItems?: number;
  /** 详情接口独立返回的待分配预估字节 */
  fallbackUnassignedBytes?: number;
  /** 关闭回调 */
  onClose: () => void;
  /** 重分配成功回调 */
  onReassigned: () => void;
}

/** 恢复并重分配选盘弹窗：支持运行中/暂停态提前加盘、按真实剩余空间整理超配队列及重分配待处理条目 */
export const ReassignDisksModal: React.FC<ReassignDisksModalProps> = React.memo(({
  open,
  runId,
  runName,
  boundDisks,
  isRunLive,
  fallbackTotalItems,
  fallbackExpectedBytes,
  fallbackUnassignedItems,
  fallbackUnassignedBytes,
  onClose,
  onReassigned,
}) => {
  const [disks, setDisks] = React.useState<RegisteredDiskView[]>([]);
  const [selectedUuids, setSelectedUuids] = React.useState<string[]>([]);
  const [rebalanceOversubscribed, setRebalanceOversubscribed] = React.useState(false);
  const [loading, setLoading] = React.useState(false);
  const [submitting, setSubmitting] = React.useState(false);

  // 仅弹窗打开时订阅活跃批次遥测，避免关闭状态下随 500ms SSE 产生多余重渲染
  const activeRuns = useTelemetryStore((s) => (open ? s.activeRuns : EMPTY_ACTIVE_RUNS));

  // 统计哪些磁盘正被其他运行中的批次使用（用于标黄防误选），以及当前批次的实时单盘状态、待分配与超配统计
  const {
    busyByOtherRuns,
    liveBoundStateMap,
    unassignedItems,
    unassignedBytes,
    oversubscribedDisks,
    oversubscribedBytes,
  } = React.useMemo(() => {
    const busy: Record<string, string[]> = {};
    const liveBound: Record<string, string> = {};
    let curLiveRun: ActiveRunTelemetry | null = null;
    for (const r of activeRuns) {
      if (r.run_id === runId) {
        curLiveRun = r;
        for (const d of r.disks ?? []) {
          liveBound[d.disk_uuid] = d.runtime_state;
        }
        continue;
      }
      for (const d of r.disks ?? []) {
        if (d.runtime_state === 'ONLINE' || d.runtime_state === 'WAITING_RECONNECT') {
          if (!busy[d.disk_uuid]) {
            busy[d.disk_uuid] = [];
          }
          busy[d.disk_uuid].push(r.run_name);
        }
      }
    }
    const diskList = curLiveRun?.disks ?? boundDisks;
    const totalItems = curLiveRun?.total_items ?? fallbackTotalItems;
    const expectedBytes = curLiveRun?.expected_bytes ?? fallbackExpectedBytes;
    const assignedItemsSum = diskList.reduce((acc, d) => acc + (d.assigned_items ?? 0), 0);
    const assignedBytesSum = diskList.reduce((acc, d) => acc + (d.assigned_bytes ?? 0), 0);
    const liveUnassignedItems =
      curLiveRun && typeof curLiveRun.unassigned_items === 'number' ? curLiveRun.unassigned_items : null;
    const liveUnassignedBytes =
      curLiveRun && typeof curLiveRun.unassigned_bytes === 'number' ? curLiveRun.unassigned_bytes : null;

    const overList: Array<{ label: string; overflowBytes: number }> = [];
    let overBytes = 0;
    for (const d of curLiveRun?.disks ?? []) {
      if (d.runtime_state !== 'ONLINE' || d.free_bytes <= 0) continue;
      const remNeed = Math.max(0, (d.assigned_bytes ?? 0) - (d.written_bytes ?? 0));
      const usable = Math.max(0, d.free_bytes - (d.reserve_bytes ?? 0));
      if (remNeed > usable + OVERSUBSCRIBE_TOLERANCE_BYTES) {
        const diff = remNeed - usable;
        overList.push({ label: d.label, overflowBytes: diff });
        overBytes += diff;
      }
    }

    return {
      busyByOtherRuns: busy,
      liveBoundStateMap: liveBound,
      unassignedItems:
        liveUnassignedItems !== null
          ? Math.max(0, liveUnassignedItems)
          : typeof fallbackUnassignedItems === 'number'
            ? Math.max(0, fallbackUnassignedItems)
            : Math.max(0, totalItems - assignedItemsSum),
      unassignedBytes:
        liveUnassignedBytes !== null
          ? Math.max(0, liveUnassignedBytes)
          : typeof fallbackUnassignedBytes === 'number'
            ? Math.max(0, fallbackUnassignedBytes)
            : Math.max(0, expectedBytes - assignedBytesSum),
      oversubscribedDisks: overList,
      oversubscribedBytes: overBytes,
    };
  }, [
    activeRuns,
    runId,
    boundDisks,
    fallbackTotalItems,
    fallbackExpectedBytes,
    fallbackUnassignedItems,
    fallbackUnassignedBytes,
  ]);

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
      setRebalanceOversubscribed(oversubscribedDisks.length > 0);
      void loadDisks();
    }
  }, [open, loadDisks]); // eslint-disable-line react-hooks/exhaustive-deps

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

  const selectedUsableBytes = React.useMemo(
    () => selectedUuids.reduce((acc, id) => acc + (diskMap[id]?.usable_bytes ?? 0), 0),
    [selectedUuids, diskMap],
  );

  const totalNeededBytes = unassignedBytes + (rebalanceOversubscribed ? oversubscribedBytes : 0);
  const submitDisabled =
    loading || (isRunLive && selectedUuids.length === 0 && !rebalanceOversubscribed && unassignedItems === 0);

  const handleSubmit = async () => {
    if (!runId) return;
    setSubmitting(true);
    try {
      await resumeDownloadRun(runId, {
        disk_uuids: selectedUuids,
        rebalance_oversubscribed: rebalanceOversubscribed,
      });
      if (selectedUuids.length > 0 && rebalanceOversubscribed) {
        message.success(`已加入选中的 ${selectedUuids.length} 块盘，并按真实剩余空间整理超配队列`);
      } else if (selectedUuids.length > 0) {
        message.success(`已将选中的 ${selectedUuids.length} 块盘加入「${runName}」并触发分配`);
      } else if (rebalanceOversubscribed) {
        message.success(`已按各盘真实剩余空间整理超配队列，超出容量的待下条目已退回待分配`);
      } else {
        message.success(`已按本批次现有在线盘尝试重分配待处理条目`);
      }
      onReassigned();
      onClose();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '加盘 / 重分配失败');
    } finally {
      setSubmitting(false);
    }
  };

  const submitLabel =
    selectedUuids.length > 0
      ? rebalanceOversubscribed
        ? `加入选中的 ${selectedUuids.length} 块盘并整理超配分配`
        : isRunLive
          ? `确认加入选中的 ${selectedUuids.length} 块盘${unassignedItems > 0 ? '并分配剩余' : '（备盘就绪）'}`
          : `确认加入选中的 ${selectedUuids.length} 块盘并恢复运行`
      : rebalanceOversubscribed
        ? '仅整理超配队列（超出的退回待分配）'
        : isRunLive
          ? unassignedItems > 0
            ? '不加新盘，仅按现有在线盘分配剩余'
            : '请勾选要加入的新盘，或勾选整理超配队列'
          : '不加新盘，直接按现有绑定盘恢复运行';

  return (
    <Modal
      title={`加盘与重分配 — 「${runName}」`}
      width={780}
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
          disabled={submitDisabled}
          onClick={() => void handleSubmit()}
        >
          {submitLabel}
        </Button>,
      ]}
    >
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        <Alert
          type={oversubscribedDisks.length > 0 ? 'warning' : 'info'}
          showIcon
          message={
            oversubscribedDisks.length > 0
              ? `检测到 ${oversubscribedDisks.length} 块在线盘待下队列超出真实剩余空间（约超配 ${oversubscribedDisks.map((d) => d.label).join('、')}）`
              : '仅处理待分配/新盘接入，不会打乱或中断已有盘正在下载与已完成的数据'
          }
          description={
            oversubscribedDisks.length > 0
              ? '勾选下方「同步整理超配盘待下队列」后，系统会按每块盘的真实剩余空间修剪尾部超配的未下载条目（已完成与正在下载的条目完全不受影响），优先分配给新勾选的盘，装不下的统一退回「待分配」方便提前备盘。'
              : '系统严格只接入下方你勾选的磁盘，绝不会自动拉入其他并发批次正在使用的在线盘。运行中也可提前勾选新盘绑定就绪；如需加入新插硬盘，请先在「磁盘管理与测速」扫描注册，再点左下角「刷新磁盘列表」。'
          }
        />

        <Checkbox
          checked={rebalanceOversubscribed}
          onChange={(e) => setRebalanceOversubscribed(e.target.checked)}
        >
          <span>
            同步整理超配盘的待下队列（按真实剩余空间重分配，超出的退回待分配；不中断已完成与在途写入）
          </span>
        </Checkbox>

        {unassignedItems > 0 || oversubscribedBytes > 0 || selectedUuids.length > 0 ? (
          <div
            style={{
              display: 'flex',
              flexWrap: 'wrap',
              justifyContent: 'space-between',
              alignItems: 'center',
              gap: 8,
              padding: '8px 12px',
              borderRadius: 6,
              background: 'var(--surface-muted)',
              border: '1px solid var(--border-subtle)',
              fontSize: 13,
            }}
            className="tabular-nums"
          >
            <Space wrap size={12}>
              {unassignedItems > 0 ? (
                <span>
                  待分配：<strong>{unassignedItems} 条</strong>
                  {unassignedBytes > 0 ? (
                    <>
                      （约 <strong><BytesText bytes={unassignedBytes} /></strong>）
                    </>
                  ) : null}
                </span>
              ) : null}
              {oversubscribedBytes > 0 ? (
                <span style={{ color: '#d46b08' }}>
                  超配待整理：约 <strong><BytesText bytes={oversubscribedBytes} /></strong>
                </span>
              ) : null}
              {unassignedItems === 0 && oversubscribedBytes === 0 ? (
                <span style={{ color: 'var(--text-secondary)' }}>当前无待分配缺口（可提前绑盘备好）</span>
              ) : null}
            </Space>
            <Space size={6}>
              <span>
                本次勾选盘合计可用：<strong><BytesText bytes={selectedUsableBytes} /></strong>
              </span>
              {totalNeededBytes > 0 && selectedUuids.length > 0 ? (
                selectedUsableBytes >= totalNeededBytes ? (
                  <Tag color="success" style={{ marginInlineEnd: 0 }}>
                    空间足够
                  </Tag>
                ) : (
                  <Tag color="orange" style={{ marginInlineEnd: 0 }}>
                    尚差 <BytesText bytes={totalNeededBytes - selectedUsableBytes} />（其余继续挂起待分配）
                  </Tag>
                )
              ) : null}
            </Space>
          </div>
        ) : null}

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
              const bound = boundMap[d.disk_uuid];
              const boundState = liveBoundStateMap[d.disk_uuid] ?? bound?.runtime_state ?? '';
              const alreadyOnlineInRun = Boolean(bound && boundState === 'ONLINE');
              const disabled = !d.online || !d.enabled || alreadyOnlineInRun;
              const otherRuns = busyByOtherRuns[d.disk_uuid] ?? [];
              return (
                <div
                  key={d.disk_uuid}
                  onClick={() => {
                    if (!disabled) toggleDisk(d.disk_uuid, !checked);
                  }}
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 8,
                    padding: '7px 10px',
                    borderRadius: 6,
                    cursor: disabled ? 'not-allowed' : 'pointer',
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
                      checked={alreadyOnlineInRun || checked}
                      onClick={(e) => e.stopPropagation()}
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
                    {alreadyOnlineInRun ? (
                      <Tag color="green" style={{ marginInlineEnd: 0 }}>
                        {isRunLive ? '已在线运行中（自动参与）' : '已绑定本批次（恢复时自动参与）'}
                      </Tag>
                    ) : bound ? (
                      <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                        已在本批次 ({boundState}) · 勾选可重新激活
                      </Tag>
                    ) : null}
                    {otherRuns.length > 0 ? (
                      <Tag color="orange" style={{ marginInlineEnd: 0 }}>
                        其他批次占用：{otherRuns.join('、')}
                      </Tag>
                    ) : null}
                  </Space>

                  {checked ? (
                    <Space size={4} onClick={(e) => e.stopPropagation()}>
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
});
