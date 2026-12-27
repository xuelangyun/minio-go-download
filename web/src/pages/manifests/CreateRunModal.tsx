import React from 'react';
import {
  Alert,
  Button,
  Checkbox,
  Divider,
  Input,
  InputNumber,
  Modal,
  Radio,
  Space,
  Table,
  Tag,
  Typography,
  message,
} from 'antd';
import { ArrowDownOutlined, ArrowUpOutlined, ExperimentOutlined, RocketOutlined } from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import { fetchDisks } from '../../api/diskApi';
import { createDownloadRun, planDownload } from '../../api/downloadApi';
import type { DiskPlanSummary, DownloadPlanPreview, RegisteredDiskView } from '../../types/disk';
import type { ManifestSummary } from '../../types/manifest';
import { BytesText } from '../../components/BytesText';

/** 发起新下载批次弹窗属性 */
export interface CreateRunModalProps {
  /** 目标清单（为 null 时关闭） */
  manifest: ManifestSummary | null;
  /** 关闭回调 */
  onClose: () => void;
  /** 创建成功并启动后回调（跳转到监控大屏） */
  onStarted: (runId: string) => void;
}

/** 选择多块在线 SSD、调整优先级、执行二级亲和分盘 Dry-Run 预演并启动新下载批次 */
export const CreateRunModal: React.FC<CreateRunModalProps> = ({ manifest, onClose, onStarted }) => {
  const [disks, setDisks] = React.useState<RegisteredDiskView[]>([]);
  const [selectedUuids, setSelectedUuids] = React.useState<string[]>([]);
  const [runName, setRunName] = React.useState('');
  const [waitPreset, setWaitPreset] = React.useState<'0' | '30' | '-1' | 'custom'>('30');
  const [customWaitSec, setCustomWaitSec] = React.useState<number>(30);
  const [allowPartial, setAllowPartial] = React.useState(false);

  const [planning, setPlanning] = React.useState(false);
  const [preview, setPreview] = React.useState<DownloadPlanPreview | null>(null);
  const [starting, setStarting] = React.useState(false);

  React.useEffect(() => {
    if (!manifest) return;
    setRunName(`${manifest.name}_批次${(manifest.run_count || 0) + 1}`);
    setPreview(null);
    setAllowPartial(false);
    void (async () => {
      try {
        const list = await fetchDisks();
        setDisks(list);
        const onlineIds = list.filter((d) => d.online && d.enabled).map((d) => d.disk_uuid);
        setSelectedUuids(onlineIds);
      } catch (err) {
        message.error(err instanceof Error ? err.message : '加载已注册磁盘失败');
      }
    })();
  }, [manifest]);

  const effectiveWaitSec =
    waitPreset === '0' ? 0 : waitPreset === '30' ? 30 : waitPreset === '-1' ? -1 : customWaitSec;

  const moveDisk = (uuid: string, dir: -1 | 1) => {
    setSelectedUuids((prev) => {
      const idx = prev.indexOf(uuid);
      const nextIdx = idx + dir;
      if (idx < 0 || nextIdx < 0 || nextIdx >= prev.length) return prev;
      const copy = [...prev];
      const [item] = copy.splice(idx, 1);
      copy.splice(nextIdx, 0, item);
      return copy;
    });
    setPreview(null);
  };

  const toggleDisk = (uuid: string, checked: boolean) => {
    setSelectedUuids((prev) => {
      if (checked) return prev.includes(uuid) ? prev : [...prev, uuid];
      return prev.filter((id) => id !== uuid);
    });
    setPreview(null);
  };

  const handleDryRun = async () => {
    if (!manifest) return;
    if (selectedUuids.length === 0) {
      message.warning('请至少勾选一块在线 SSD');
      return;
    }
    setPlanning(true);
    try {
      const res = await planDownload({
        manifest_id: manifest.manifest_id,
        disk_uuids: selectedUuids,
        override_reserve_bytes: 0,
      });
      setPreview(res);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '分盘预演失败');
    } finally {
      setPlanning(false);
    }
  };

  const handleStart = async () => {
    if (!manifest) return;
    if (selectedUuids.length === 0) {
      message.warning('请至少勾选一块在线 SSD');
      return;
    }
    setStarting(true);
    try {
      const created = await createDownloadRun({
        manifest_id: manifest.manifest_id,
        run_name: runName.trim() || `${manifest.name}_下载`,
        disk_uuids: selectedUuids,
        disconnect_wait_sec: effectiveWaitSec,
        allow_partial_start: allowPartial,
      });
      message.success(`批次「${created.run_name}」已创建并启动`);
      onStarted(created.run_id);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '启动下载批次失败');
    } finally {
      setStarting(false);
    }
  };

  const diskMap = React.useMemo(() => {
    const m: Record<string, RegisteredDiskView> = {};
    for (const d of disks) m[d.disk_uuid] = d;
    return m;
  }, [disks]);

  // 实时汇总已勾选磁盘总可用额度，提前暴露与清单预估大小的容量缺口
  const selectedUsableBytes = React.useMemo(
    () => selectedUuids.reduce((acc, id) => acc + (diskMap[id]?.usable_bytes ?? 0), 0),
    [selectedUuids, diskMap],
  );
  const manifestExpectedBytes = manifest?.total_expected_size ?? 0;
  const capacityShortfallBytes = Math.max(0, manifestExpectedBytes - selectedUsableBytes);
  const startBlockedByUnassigned = Boolean(preview && preview.unassigned_items > 0 && !allowPartial);

  const previewColumns: ColumnsType<DiskPlanSummary> = [
    { title: 'SSD', dataIndex: 'label', key: 'label', width: 140 },
    { title: '挂载点', dataIndex: 'mount_point', key: 'mount_point', width: 120 },
    {
      title: '可用额度',
      dataIndex: 'usable_bytes',
      key: 'usable_bytes',
      width: 110,
      render: (v: number) => <BytesText bytes={v} />,
    },
    {
      title: '分配条数',
      dataIndex: 'assigned_items',
      key: 'assigned_items',
      width: 90,
      render: (v: number) => <span className="tabular-nums">{v.toLocaleString()}</span>,
    },
    {
      title: '分配大小',
      dataIndex: 'assigned_bytes',
      key: 'assigned_bytes',
      width: 110,
      render: (v: number) => <BytesText bytes={v} />,
    },
    {
      title: '整组同盘 / 拆分溢出',
      key: 'groups',
      render: (_, row) => (
        <Space wrap size={4}>
          {row.full_groups.map((g) => (
            <Tag key={`f_${g}`} color="green">
              整组: {g}
            </Tag>
          ))}
          {row.split_groups.map((g) => (
            <Tag key={`s_${g}`} color="orange">
              溢出: {g}
            </Tag>
          ))}
        </Space>
      ),
    },
  ];

  return (
    <Modal
      title={manifest ? `发起下载批次：${manifest.name}` : '发起下载批次'}
      width={860}
      open={Boolean(manifest)}
      onCancel={onClose}
      footer={[
        <Button key="cancel" onClick={onClose}>
          取消
        </Button>,
        <Button key="plan" icon={<ExperimentOutlined />} loading={planning} onClick={() => void handleDryRun()}>
          分盘预演 (Dry-Run)
        </Button>,
        <Button
          key="start"
          type="primary"
          icon={<RocketOutlined />}
          loading={starting}
          disabled={selectedUuids.length === 0 || startBlockedByUnassigned}
          onClick={() => void handleStart()}
        >
          创建并立即启动
        </Button>,
      ]}
    >
      <Space direction="vertical" size={14} style={{ width: '100%' }}>
        <div style={{ display: 'flex', gap: 16, flexWrap: 'wrap', alignItems: 'center' }}>
          <Space>
            <span>批次名称：</span>
            <Input
              style={{ width: 280 }}
              value={runName}
              onChange={(e) => setRunName(e.target.value)}
              placeholder="如：客户交付盘批次03"
            />
          </Space>
          <Space>
            <span>掉盘等待原盘恢复：</span>
            <Radio.Group
              size="small"
              value={waitPreset}
              onChange={(e) => setWaitPreset(e.target.value as '0' | '30' | '-1' | 'custom')}
              options={[
                { label: '0s 立即切盘', value: '0' },
                { label: '30s 等待重连', value: '30' },
                { label: '无限等待', value: '-1' },
                { label: '自定义', value: 'custom' },
              ]}
              optionType="button"
            />
            {waitPreset === 'custom' ? (
              <InputNumber
                size="small"
                min={1}
                max={3600}
                value={customWaitSec}
                addonAfter="秒"
                style={{ width: 100 }}
                onChange={(v) => setCustomWaitSec(v ?? 30)}
              />
            ) : null}
          </Space>
        </div>

        <Divider style={{ margin: '6px 0' }} />

        <div>
          <Space wrap style={{ width: '100%', justifyContent: 'space-between' }}>
            <Typography.Text strong>选择参与本次下载的在线磁盘（按从上到下优先级分配）：</Typography.Text>
            {selectedUuids.length > 0 && manifestExpectedBytes > 0 ? (
              <Space size={6} className="tabular-nums">
                <Tag color={capacityShortfallBytes > 0 ? 'warning' : 'success'} style={{ marginInlineEnd: 0 }}>
                  已选可用 <BytesText bytes={selectedUsableBytes} /> / 清单预估 <BytesText bytes={manifestExpectedBytes} />
                </Tag>
                {capacityShortfallBytes > 0 ? (
                  <Tag color="error" style={{ marginInlineEnd: 0 }}>
                    预计缺口 <BytesText bytes={capacityShortfallBytes} />
                  </Tag>
                ) : null}
              </Space>
            ) : null}
          </Space>
          {disks.length === 0 ? (
            <Alert
              style={{ marginTop: 8 }}
              type="warning"
              showIcon
              message="尚未注册任何磁盘，请先前往「磁盘管理」扫描并注册可用磁盘。"
            />
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 6, marginTop: 8 }}>
              {disks.map((d) => {
                const idx = selectedUuids.indexOf(d.disk_uuid);
                const checked = idx >= 0;
                const disabled = !d.online || !d.enabled;
                return (
                  <div
                    key={d.disk_uuid}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      justifyContent: 'space-between',
                      padding: '6px 10px',
                      borderRadius: 6,
                      border: checked ? '1px solid var(--border-active)' : '1px solid var(--border-subtle)',
                      background: disabled
                        ? 'var(--surface-muted)'
                        : checked
                          ? 'var(--surface-active)'
                          : 'var(--surface-elevated)',
                    }}
                  >
                    <Space wrap>
                      <Checkbox
                        disabled={disabled}
                        checked={checked}
                        onChange={(e) => toggleDisk(d.disk_uuid, e.target.checked)}
                      />
                      <strong>{d.label}</strong>
                      {d.media_type === 'HDD' ? (
                        <Tag color="gold" style={{ marginInlineEnd: 0 }}>HDD</Tag>
                      ) : d.media_type === 'SSD' ? (
                        <Tag color="cyan" style={{ marginInlineEnd: 0 }}>SSD</Tag>
                      ) : null}
                      <Tag>{d.mount_point}</Tag>
                      {d.online ? (
                        <Tag color="success">
                          可用 <BytesText bytes={d.usable_bytes} />
                        </Tag>
                      ) : (
                        <Tag color="error">离线：{d.offline_reason || '不可访问'}</Tag>
                      )}
                      {d.last_speed_mbps > 0 ? (
                        <Tag
                          color={d.last_speed_mbps < (d.media_type === 'HDD' ? 50 : 100) ? 'orange' : 'blue'}
                          className="tabular-nums"
                        >
                          {d.last_speed_mbps.toFixed(1)} MB/s
                        </Tag>
                      ) : null}
                    </Space>
                    {checked ? (
                      <Space size={4}>
                        <Tag color="blue">优先级 #{idx + 1}</Tag>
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
            <Typography.Text type="secondary" style={{ fontSize: 12, marginTop: 6, display: 'block' }}>
              当前调度顺序：{selectedUuids.map((id, i) => `${i + 1}. ${diskMap[id]?.label ?? id}`).join(' -> ')}
            </Typography.Text>
          ) : null}
        </div>

        {preview ? (
          <div>
            <Divider style={{ margin: '6px 0' }} />
            <Space style={{ marginBottom: 8 }} wrap>
              <Typography.Text strong>二级亲和分盘预演报告：</Typography.Text>
              <Tag color="blue" className="tabular-nums">
                整组同盘率：{(preview.single_disk_group_rate * 100).toFixed(1)}%
              </Tag>
              <Tag className="tabular-nums">
                总计 {preview.total_items} 条 / <BytesText bytes={preview.total_bytes} />
              </Tag>
            </Space>

            {preview.unassigned_items > 0 ? (
              <Alert
                type="error"
                showIcon
                style={{ marginBottom: 8 }}
                message={`总可用容量不足：有 ${preview.unassigned_items} 条记录无法分配（缺口 ${(
                  preview.unassigned_bytes /
                  1024 ** 3
                ).toFixed(2)} GB）。`}
                description={
                  <Checkbox checked={allowPartial} onChange={(e) => setAllowPartial(e.target.checked)}>
                    我已知晓空间不足，仅启动当前勾选盘的已分配条目（未勾选盘不会被自动拉入；剩余未分配条目挂起，待后续换盘后点「恢复并重分配」）
                  </Checkbox>
                }
              />
            ) : (
              <Alert
                type="success"
                showIcon
                style={{ marginBottom: 8 }}
                message="所选磁盘可用空间充足，全部 episode 已完成原子级分盘规划（单条 episode 绝不拆盘）。"
              />
            )}

            <Table
              size="small"
              rowKey="disk_uuid"
              columns={previewColumns}
              dataSource={preview.disk_plans}
              pagination={false}
            />
          </div>
        ) : null}
      </Space>
    </Modal>
  );
};
