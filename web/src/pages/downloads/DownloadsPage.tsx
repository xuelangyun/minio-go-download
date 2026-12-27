import React from 'react';
import {
  Button,
  Card,
  Checkbox,
  Col,
  Empty,
  Popconfirm,
  Row,
  Segmented,
  Select,
  Space,
  Statistic,
  Tag,
  message,
} from 'antd';
import {
  AppstoreOutlined,
  BarsOutlined,
  DeleteOutlined,
  DownOutlined,
  FileExcelOutlined,
  PauseCircleOutlined,
  PlayCircleOutlined,
  PlusCircleOutlined,
  ReloadOutlined,
  RightOutlined,
  SafetyCertificateOutlined,
  StopOutlined,
  SwapOutlined,
  ThunderboltOutlined,
  WarningOutlined,
} from '@ant-design/icons';
import {
  cancelDownloadRun,
  deleteDownloadRun,
  downloadRunExcelReport,
  fetchDownloadRunDetail,
  fetchDownloadRuns,
  forceFailoverDisk,
  pauseDownloadRun,
  pauseRunDisk,
  resumeDownloadRun,
  resumeRunDisk,
  retryOnlineDisk,
} from '../../api/downloadApi';
import type { DownloadRunDetail, DownloadRunDisk, DownloadRunSummary } from '../../types/download';
import { useAppStore } from '../../stores/appStore';
import { useTelemetryStore } from '../../stores/telemetryStore';
import { BytesText } from '../../components/BytesText';
import { DurationText } from '../../components/DurationText';
import { StatusTag, getStatusLabel } from '../../components/StatusTag';
import { DisconnectAlertBanner } from './DisconnectAlertBanner';
import { DiskStatusCard } from './DiskStatusCard';
import { DiskStatusTable } from './DiskStatusTable';
import { DiskSummaryBar } from './DiskSummary';
import { ReassignDisksModal } from './ReassignDisksModal';
import { RemoveDiskModal } from './RemoveDiskModal';
import { RunItemsTable } from './RunItemsTable';
import { VerifyRunModal } from './VerifyRunModal';

// 按需懒加载「实时热调优」抽屉，避免首屏加载 Drawer/Form/InputNumber/Switch 等非首屏组件
const LiveTuningDrawer = React.lazy(() =>
  import('./LiveTuningDrawer').then((m) => ({ default: m.LiveTuningDrawer })),
);

const HIDE_CANCELLED_KEY = 'minio_dl_hide_cancelled_runs';
const DISK_VIEW_MODE_KEY = 'minio_dl_disk_view_mode';

type DiskViewMode = 'card' | 'table';

function readHideCancelledPref(): boolean {
  try {
    return window.localStorage.getItem(HIDE_CANCELLED_KEY) === '1';
  } catch {
    return false;
  }
}

function readDiskViewModePref(): DiskViewMode {
  try {
    return window.localStorage.getItem(DISK_VIEW_MODE_KEY) === 'table' ? 'table' : 'card';
  } catch {
    return 'card';
  }
}

const SSE_TIME_FORMATTER = new Intl.DateTimeFormat('zh-CN', {
  hour12: false,
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
});

/** 比较单盘持久化详情与 task_groups 是否实质一致，未变化时复用旧对象引用保护 React.memo */
function isRunDiskEqual(prev: DownloadRunDisk, next: DownloadRunDisk): boolean {
  if (
    prev.disk_uuid !== next.disk_uuid ||
    prev.label !== next.label ||
    prev.mount_point !== next.mount_point ||
    prev.data_root !== next.data_root ||
    prev.priority_order !== next.priority_order ||
    prev.runtime_state !== next.runtime_state ||
    prev.assigned_items !== next.assigned_items ||
    prev.completed_items !== next.completed_items ||
    prev.assigned_bytes !== next.assigned_bytes ||
    prev.written_bytes !== next.written_bytes ||
    prev.disk_online !== next.disk_online ||
    prev.disk_offline_reason !== next.disk_offline_reason
  ) {
    return false;
  }
  const pg = prev.task_groups ?? [];
  const ng = next.task_groups ?? [];
  if (pg.length !== ng.length) return false;
  for (let i = 0; i < pg.length; i++) {
    if (
      pg[i].task_group !== ng[i].task_group ||
      pg[i].item_count !== ng[i].item_count ||
      pg[i].expected_bytes !== ng[i].expected_bytes
    ) {
      return false;
    }
  }
  return true;
}

/** 合并新详情并按盘复用未变更对象引用，避免单盘操作击穿其余磁盘卡片 memo */
function mergeStableRunDetail(prev: DownloadRunDetail | null, next: DownloadRunDetail): DownloadRunDetail {
  if (!prev || prev.run.run_id !== next.run.run_id) {
    return next;
  }
  const prevByUuid = new Map<string, DownloadRunDisk>();
  for (const d of prev.disks) {
    prevByUuid.set(d.disk_uuid, d);
  }
  let anyChanged = prev.disks.length !== next.disks.length;
  const mergedDisks = next.disks.map((nd, idx) => {
    const pd = prevByUuid.get(nd.disk_uuid);
    if (pd && isRunDiskEqual(pd, nd)) {
      if (prev.disks[idx]?.disk_uuid !== nd.disk_uuid) {
        anyChanged = true;
      }
      return pd;
    }
    anyChanged = true;
    return nd;
  });
  return {
    ...next,
    disks: anyChanged ? mergedDisks : prev.disks,
  };
}

/** 独立的 SSE 状态徽章（按秒量化订阅并复用格式器，降低无意义重渲染） */
const SseRefreshBadge: React.FC = React.memo(() => {
  const sseConnected = useTelemetryStore((s) => s.connected);
  const lastTelemetrySec = useTelemetryStore((s) =>
    s.lastTimestampMs > 0 ? Math.floor(s.lastTimestampMs / 1000) : 0,
  );
  const timeText = lastTelemetrySec > 0 ? SSE_TIME_FORMATTER.format(new Date(lastTelemetrySec * 1000)) : '';
  return (
    <Tag color={sseConnected ? 'success' : 'warning'} className="tabular-nums" style={{ marginInlineEnd: 0 }}>
      {sseConnected ? `0.5s 实时${timeText ? ` · ${timeText}` : ''}` : '重连中...'}
    </Tag>
  );
});

/** 独立的顶部 4 项实时总览指标组件：隔离 500ms SSE 刷新，避免引发 DownloadsPage 整页重渲染 */
const RunOverviewStats: React.FC<{ detail: DownloadRunDetail }> = React.memo(({ detail }) => {
  const liveRun = useTelemetryStore((s) => s.runById[detail.run.run_id] ?? null);
  const totalSpeed = liveRun?.total_speed_mbps ?? 0;
  const avgSpeed = liveRun?.avg_speed_mbps ?? 0;
  const completedItems = liveRun?.completed_items ?? detail.run.completed_items ?? 0;
  const skippedEmpty = liveRun?.skipped_empty_items ?? detail.run.skipped_empty_items ?? 0;
  const failedItems = liveRun?.failed_items ?? detail.run.failed_items ?? 0;
  const totalItems = liveRun?.total_items ?? detail.run.total_items ?? 0;
  const downloadedBytes = liveRun?.downloaded_bytes ?? detail.run.downloaded_bytes ?? 0;
  const expectedBytes = liveRun?.expected_bytes ?? detail.run.expected_bytes ?? 0;
  const etaSec = liveRun?.eta_seconds ?? -1;

  return (
    <Row gutter={[16, 12]}>
      <Col xs={12} md={6}>
        <Statistic
          title="当前总速率 (4s 平滑 / 目标 400 MB/s)"
          value={totalSpeed.toFixed(1)}
          suffix="MB/s"
          valueStyle={{ color: '#1677ff', fontVariantNumeric: 'tabular-nums' }}
        />
        {avgSpeed > 0 ? (
          <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginTop: 2 }} className="tabular-nums">
            本次会话均速：{avgSpeed.toFixed(1)} MB/s
          </div>
        ) : null}
      </Col>
      <Col xs={12} md={6}>
        <Statistic
          title="完成 / 总条数"
          value={`${completedItems} / ${totalItems}`}
          suffix={
            <span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>
              (空跳过 {skippedEmpty} / 失败 {failedItems})
            </span>
          }
          valueStyle={{ fontVariantNumeric: 'tabular-nums' }}
        />
      </Col>
      <Col xs={12} md={6}>
        <Statistic
          title="已写 / 预估字节"
          formatter={() => (
            <span>
              <BytesText bytes={downloadedBytes} /> / <BytesText bytes={expectedBytes} />
            </span>
          )}
        />
      </Col>
      <Col xs={12} md={6}>
        <Statistic
          title="预计剩余时间 (ETA)"
          formatter={() => <DurationText seconds={etaSec} />}
        />
      </Col>
    </Row>
  );
});

const OVERSUBSCRIBE_TOLERANCE_BYTES = 1024 * 1024 * 1024; // 1 GiB 容差，避免 PG 预估与 MinIO 实际微小差误报

/** 独立的「加盘 / 整理超配」入口按钮：仅订阅离散布尔超配状态，运行中 0 整页重渲染 */
const ManageRunDisksButton: React.FC<{
  runId: string;
  runStatus: string;
  onOpen: () => void;
}> = React.memo(({ runId, runStatus, onOpen }) => {
  const hasOversubscribed = useTelemetryStore((s) => {
    const r = runId ? s.runById[runId] : undefined;
    if (!r) return false;
    return (r.disks ?? []).some((d) => {
      if (d.runtime_state !== 'ONLINE' || d.free_bytes <= 0) return false;
      const remNeed = Math.max(0, (d.assigned_bytes ?? 0) - (d.written_bytes ?? 0));
      const usable = Math.max(0, d.free_bytes - (d.reserve_bytes ?? 0));
      return remNeed > usable + OVERSUBSCRIBE_TOLERANCE_BYTES;
    });
  });

  if (runStatus !== 'RUNNING' && runStatus !== 'PAUSED') {
    return null;
  }

  return (
    <Button
      icon={hasOversubscribed ? <WarningOutlined /> : <PlusCircleOutlined />}
      style={
        hasOversubscribed
          ? { borderColor: '#fa8c16', color: '#d46b08' }
          : undefined
      }
      onClick={onOpen}
    >
      {hasOversubscribed ? '加盘 / 整理超配' : '加盘 / 分配'}
    </Button>
  );
});

/** 独立的待分配条数徽章：仅订阅标量数值，数值不变时 0 重渲染 */
const UnassignedItemsBadge: React.FC<{
  runId: string;
  fallbackTotalItems: number;
  fallbackDisks: DownloadRunDisk[];
}> = React.memo(({ runId, fallbackTotalItems, fallbackDisks }) => {
  const unassignedItems = useTelemetryStore((s) => {
    const r = runId ? s.runById[runId] : undefined;
    if (r) {
      if (typeof r.unassigned_items === 'number') {
        return Math.max(0, r.unassigned_items);
      }
      const assignedSum = (r.disks ?? []).reduce((acc, d) => acc + (d.assigned_items ?? 0), 0);
      return Math.max(0, r.total_items - assignedSum);
    }
    const assignedSum = fallbackDisks.reduce((acc, d) => acc + (d.assigned_items ?? 0), 0);
    return Math.max(0, fallbackTotalItems - assignedSum);
  });

  if (unassignedItems <= 0) {
    return null;
  }
  return (
    <Tag color="orange" style={{ marginInlineEnd: 0 }}>
      待分配 {unassignedItems} 条
    </Tag>
  );
});

/** 独立的失败条数徽章：仅订阅 failed_items 标量数值，无失败时 0 占位，折叠明细时仍可一眼感知异常 */
const RunFailedCountBadge: React.FC<{ runId: string; fallbackFailed: number }> = React.memo(({ runId, fallbackFailed }) => {
  const failedItems = useTelemetryStore((s) =>
    runId && s.runById[runId] ? s.runById[runId].failed_items ?? 0 : fallbackFailed,
  );
  if (failedItems <= 0) {
    return null;
  }
  return (
    <Tag color="error" style={{ marginInlineEnd: 0 }}>
      失败 {failedItems} 条
    </Tag>
  );
});

/** 页面 3：多盘下载实时监控大屏 */
export const DownloadsPage: React.FC = () => {
  const selectedRunId = useAppStore((s) => s.selectedRunId);
  const openDownloadRun = useAppStore((s) => s.openDownloadRun);
  const openConsolidateRun = useAppStore((s) => s.openConsolidateRun);

  const [runs, setRuns] = React.useState<DownloadRunSummary[]>([]);
  const [detail, setDetail] = React.useState<DownloadRunDetail | null>(null);
  const [loadingRuns, setLoadingRuns] = React.useState(false);
  const [deletingRun, setDeletingRun] = React.useState(false);
  const [exportingExcel, setExportingExcel] = React.useState(false);
  const [hideCancelled, setHideCancelled] = React.useState<boolean>(() => readHideCancelledPref());
  const [diskViewMode, setDiskViewMode] = React.useState<DiskViewMode>(() => readDiskViewModePref());
  const [tuningOpen, setTuningOpen] = React.useState(false);
  const [tuningMounted, setTuningMounted] = React.useState(false);
  const [reassignOpen, setReassignOpen] = React.useState(false);
  const [removeTarget, setRemoveTarget] = React.useState<{ uuid: string; label: string } | null>(null);
  const [verifyState, setVerifyState] = React.useState<{ open: boolean; diskUuid: string }>({ open: false, diskUuid: '' });
  const [itemsExpanded, setItemsExpanded] = React.useState(false);
  const [itemsRefreshKey, setItemsRefreshKey] = React.useState(0);

  const activeRunId = selectedRunId || runs[0]?.run_id || '';
  // 顶层仅订阅离散标量（活跃与否、状态字符串），正常下载期间值不变，彻底消除每秒 2 次整页重渲染
  const isRunLive = useTelemetryStore((s) => Boolean(activeRunId && s.runById[activeRunId]));
  const liveStatus = useTelemetryStore((s) => (activeRunId ? s.runById[activeRunId]?.status ?? '' : ''));

  const loadRuns = React.useCallback(async (silent = false) => {
    if (!silent) setLoadingRuns(true);
    try {
      const res = await fetchDownloadRuns(1, 50, { hideCancelled });
      setRuns(res.items);
      if (res.items.length === 0) {
        if (selectedRunId) {
          openDownloadRun('');
        }
        setDetail(null);
      } else if (!selectedRunId || !res.items.some((r) => r.run_id === selectedRunId)) {
        openDownloadRun(res.items[0].run_id);
      }
    } catch (err) {
      if (!silent) {
        message.error(err instanceof Error ? err.message : '加载下载批次失败');
      }
    } finally {
      if (!silent) setLoadingRuns(false);
    }
  }, [selectedRunId, openDownloadRun, hideCancelled]);

  const loadDetail = React.useCallback(async () => {
    if (!activeRunId) {
      setDetail(null);
      return;
    }
    try {
      const d = await fetchDownloadRunDetail(activeRunId);
      setDetail((prev) => mergeStableRunDetail(prev, d));
    } catch {
      // 忽略瞬时刷新错误
    }
  }, [activeRunId]);

  const handleItemsRetried = React.useCallback(() => {
    void loadDetail();
    void loadRuns(true);
  }, [loadDetail, loadRuns]);

  React.useEffect(() => {
    void loadRuns();
  }, [loadRuns]);

  React.useEffect(() => {
    void loadDetail();
  }, [loadDetail]);

  // 切到其他标签页超过 3 秒后切回前台时，静默同步一次批次列表与详情，避免后台期间批次完结或切盘后停留在旧快照
  React.useEffect(() => {
    let hiddenAt = document.hidden ? Date.now() : 0;
    const onVisibility = () => {
      if (document.hidden) {
        hiddenAt = Date.now();
      } else if (hiddenAt > 0 && Date.now() - hiddenAt >= 3000) {
        hiddenAt = 0;
        void loadDetail();
        void loadRuns(true);
      } else {
        hiddenAt = 0;
      }
    };
    document.addEventListener('visibilitychange', onVisibility);
    return () => document.removeEventListener('visibilitychange', onVisibility);
  }, [loadDetail, loadRuns]);

  // 批次刚完成或退出 SSE 活跃列表时，自动重拉持久化详情与列表，避免状态停留在旧的 RUNNING
  const prevLiveRunIdRef = React.useRef<string>('');
  React.useEffect(() => {
    const wasActiveSameRun = prevLiveRunIdRef.current !== '' && prevLiveRunIdRef.current === activeRunId;
    if (isRunLive && activeRunId) {
      prevLiveRunIdRef.current = activeRunId;
    } else if (wasActiveSameRun) {
      prevLiveRunIdRef.current = '';
      void loadDetail();
      void loadRuns();
    } else {
      prevLiveRunIdRef.current = '';
    }
  }, [activeRunId, isRunLive, loadDetail, loadRuns]);

  const curStatus = liveStatus || detail?.run.status || '';

  const runSelectOptions = React.useMemo(
    () =>
      runs.map((r) => ({
        label: `${r.run_name}（${getStatusLabel(r.status)}）`,
        value: r.run_id,
      })),
    [runs],
  );

  const handlePause = async () => {
    if (!activeRunId) return;
    try {
      await pauseDownloadRun(activeRunId);
      message.info('已暂停下载批次');
      await loadDetail();
      await loadRuns();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '暂停失败');
    }
  };

  const handleResume = React.useCallback(async () => {
    if (!activeRunId) return;
    if (curStatus === 'PAUSED_WAIT_DISK') {
      setReassignOpen(true);
      return;
    }
    try {
      await resumeDownloadRun(activeRunId);
      message.success('已恢复下载批次');
      await loadDetail();
      await loadRuns();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '恢复失败');
    }
  }, [activeRunId, curStatus, loadDetail, loadRuns]);

  const handleCancel = async () => {
    if (!activeRunId) return;
    try {
      await cancelDownloadRun(activeRunId);
      message.warning('已取消批次并清理 .staging 暂存残片');
      await loadDetail();
      await loadRuns();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '取消失败');
    }
  };

  const handleDeleteRun = async () => {
    if (!activeRunId) return;
    setDeletingRun(true);
    try {
      await deleteDownloadRun(activeRunId);
      message.success('已删除该批次记录（磁盘上已下载的数据文件不受影响）');
      const remaining = runs.filter((r) => r.run_id !== activeRunId);
      openDownloadRun(remaining[0]?.run_id || '');
      setDetail(null);
      await loadRuns();
    } catch (err) {
      message.error(err instanceof Error ? err.message : '删除批次失败');
    } finally {
      setDeletingRun(false);
    }
  };

  const handleToggleHideCancelled = (checked: boolean) => {
    setHideCancelled(checked);
    try {
      window.localStorage.setItem(HIDE_CANCELLED_KEY, checked ? '1' : '0');
    } catch {
      // 忽略本地存储异常
    }
  };

  const handleChangeDiskViewMode = (mode: DiskViewMode) => {
    setDiskViewMode(mode);
    try {
      window.localStorage.setItem(DISK_VIEW_MODE_KEY, mode);
    } catch {
      // 忽略本地存储异常
    }
  };

  const canDeleteCurrentRun =
    Boolean(activeRunId) &&
    (curStatus === 'CANCELLED' || curStatus === 'COMPLETED' || curStatus === 'PARTIAL_FAILED');

  const handleForceFailover = React.useCallback(
    async (diskUuid: string) => {
      if (!activeRunId) return;
      try {
        await forceFailoverDisk(activeRunId, diskUuid);
        message.info('已触发立即切盘改派');
        await loadDetail();
      } catch (err) {
        message.error(err instanceof Error ? err.message : '切盘失败');
      }
    },
    [activeRunId, loadDetail],
  );

  const handleRetryOnline = React.useCallback(
    async (diskUuid: string) => {
      if (!activeRunId) return;
      try {
        await retryOnlineDisk(activeRunId, diskUuid);
        message.info('已触发重插磁盘探测');
        await loadDetail();
      } catch (err) {
        message.error(err instanceof Error ? err.message : '探测失败');
      }
    },
    [activeRunId, loadDetail],
  );

  const handlePauseDisk = React.useCallback(
    async (diskUuid: string) => {
      if (!activeRunId) return;
      try {
        await pauseRunDisk(activeRunId, diskUuid);
        message.info('已暂停该盘下载，待下队列已保留（其他盘继续工作）');
        await loadDetail();
      } catch (err) {
        message.error(err instanceof Error ? err.message : '暂停该盘失败');
      }
    },
    [activeRunId, loadDetail],
  );

  const handleResumeDisk = React.useCallback(
    async (diskUuid: string) => {
      if (!activeRunId) return;
      try {
        await resumeRunDisk(activeRunId, diskUuid);
        message.success('已恢复该盘继续下载');
        await loadDetail();
      } catch (err) {
        message.error(err instanceof Error ? err.message : '恢复该盘失败');
      }
    },
    [activeRunId, loadDetail],
  );

  const handleOpenRemoveDisk = React.useCallback((diskUuid: string, diskLabel: string) => {
    setRemoveTarget({ uuid: diskUuid, label: diskLabel });
  }, []);
  const handleVerifyDisk = React.useCallback((diskUuid: string) => {
    setVerifyState({ open: true, diskUuid });
  }, []);
  const handleCloseVerify = React.useCallback(() => {
    setVerifyState({ open: false, diskUuid: '' });
  }, []);
  const handleExportExcel = React.useCallback(async () => {
    if (!activeRunId) return;
    setExportingExcel(true);
    try {
      const filename = await downloadRunExcelReport(activeRunId, detail?.run.run_name);
      message.success(`已导出报表：${filename}`);
    } catch (err) {
      message.error(err instanceof Error ? err.message : '导出 Excel 失败');
    } finally {
      setExportingExcel(false);
    }
  }, [activeRunId, detail?.run.run_name]);

  const handleCloseTuning = React.useCallback(() => setTuningOpen(false), []);
  const handleTuningChanged = React.useCallback(() => {
    void loadDetail();
  }, [loadDetail]);
  const handleCloseReassign = React.useCallback(() => setReassignOpen(false), []);
  const handleOpenReassign = React.useCallback(() => setReassignOpen(true), []);
  const handleCloseRemove = React.useCallback(() => setRemoveTarget(null), []);
  const handleDiskTopologyChanged = React.useCallback(() => {
    void loadDetail();
    void loadRuns(true);
    setItemsRefreshKey((k) => k + 1);
  }, [loadDetail, loadRuns]);
  const handleBannerForceFailover = React.useCallback(
    (du: string) => {
      void handleForceFailover(du);
    },
    [handleForceFailover],
  );
  const handleBannerResume = React.useCallback(() => {
    void handleResume();
  }, [handleResume]);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12, width: '100%', minWidth: 0 }}>
      <DisconnectAlertBanner
        runId={activeRunId}
        fallbackDetail={detail}
        onForceFailover={handleBannerForceFailover}
        onResumeRun={handleBannerResume}
      />

      <Card
        size="small"
        title={
          <Space wrap size={8}>
            <Select
              style={{ width: 320 }}
              placeholder="暂无下载批次"
              value={activeRunId || undefined}
              options={runSelectOptions}
              onChange={(id) => openDownloadRun(id)}
            />
            {curStatus ? <StatusTag status={curStatus} /> : null}
            <SseRefreshBadge />
            <Checkbox
              checked={hideCancelled}
              onChange={(e) => handleToggleHideCancelled(e.target.checked)}
            >
              隐藏已取消
            </Checkbox>
          </Space>
        }
        extra={
          <Space wrap>
            {isRunLive || curStatus === 'RUNNING' ? (
              <Button icon={<PauseCircleOutlined />} onClick={() => void handlePause()}>
                暂停批次
              </Button>
            ) : null}
            {curStatus === 'PAUSED' || curStatus === 'PAUSED_WAIT_DISK' ? (
              <Button type="primary" icon={<PlayCircleOutlined />} onClick={() => void handleResume()}>
                {curStatus === 'PAUSED_WAIT_DISK'
                  ? isRunLive
                    ? '选盘分配剩余'
                    : '选盘并恢复运行'
                  : '恢复运行'}
              </Button>
            ) : null}
            <ManageRunDisksButton
              runId={activeRunId}
              runStatus={curStatus}
              onOpen={handleOpenReassign}
            />
            {curStatus === 'RUNNING' || curStatus === 'PAUSED' || curStatus === 'PAUSED_WAIT_DISK' ? (
              <Popconfirm title="确认取消当前下载批次并清理 .staging 残片？" onConfirm={() => void handleCancel()}>
                <Button danger icon={<StopOutlined />}>
                  取消批次
                </Button>
              </Popconfirm>
            ) : null}
            {canDeleteCurrentRun ? (
              <Popconfirm
                title="确认删除该批次记录？"
                description="仅从 SQLite 清理该批次及其执行明细，绝不删除磁盘上已下载的数据文件。"
                okText="确认删除"
                cancelText="取消"
                okButtonProps={{ danger: true }}
                onConfirm={() => void handleDeleteRun()}
              >
                <Button danger icon={<DeleteOutlined />} loading={deletingRun}>
                  删除批次
                </Button>
              </Popconfirm>
            ) : null}
            <Button
              icon={<SafetyCertificateOutlined />}
              disabled={!activeRunId}
              onClick={() => setVerifyState({ open: true, diskUuid: '' })}
            >
              数据核对
            </Button>
            <Button
              icon={<FileExcelOutlined />}
              loading={exportingExcel}
              disabled={!activeRunId}
              onClick={() => void handleExportExcel()}
            >
              导出 Excel
            </Button>
            {!isRunLive && activeRunId && (curStatus === 'COMPLETED' || curStatus === 'PARTIAL_FAILED' || curStatus === 'PAUSED') ? (
              <Button icon={<SwapOutlined />} onClick={() => openConsolidateRun(activeRunId)}>
                任务归类
              </Button>
            ) : null}
            <Button
              icon={<ThunderboltOutlined />}
              onClick={() => {
                setTuningMounted(true);
                setTuningOpen(true);
              }}
            >
              实时热调优
            </Button>
            <Button
              icon={<ReloadOutlined />}
              loading={loadingRuns}
              onClick={() => {
                void loadRuns();
                void loadDetail();
              }}
            >
              刷新
            </Button>
          </Space>
        }
      >
        {!detail ? (
          <Empty description="暂无下载批次，请先在「数据集清单库」选择一个清单发起下载批次" />
        ) : (
          <RunOverviewStats detail={detail} />
        )}
      </Card>

      {detail ? (
        <>
          <div
            style={{
              display: 'flex',
              justifyContent: 'space-between',
              alignItems: 'center',
              gap: 8,
              paddingInline: 2,
            }}
          >
            <Space size={8}>
              <span style={{ fontWeight: 600, fontSize: 13 }}>
                目标磁盘监控（{detail.disks.length} 块）
              </span>
              <UnassignedItemsBadge
                runId={detail.run.run_id}
                fallbackTotalItems={detail.run.total_items}
                fallbackDisks={detail.disks}
              />
            </Space>
            <Segmented
              size="small"
              value={diskViewMode}
              onChange={(val) => handleChangeDiskViewMode(val as DiskViewMode)}
              options={[
                { label: '卡片视图', value: 'card', icon: <AppstoreOutlined /> },
                { label: '表格视图', value: 'table', icon: <BarsOutlined /> },
              ]}
            />
          </div>

          {diskViewMode === 'table' ? (
            <Card size="small" styles={{ body: { padding: 0 } }}>
              <DiskStatusTable
                runId={detail.run.run_id}
                runStatus={curStatus}
                runSummary={detail.run}
                disks={detail.disks}
                fallbackUnassignedItems={detail.unassigned_items ?? 0}
                fallbackUnassignedBytes={detail.unassigned_bytes ?? 0}
                onForceFailover={handleForceFailover}
                onRetryOnline={handleRetryOnline}
                onPauseDisk={handlePauseDisk}
                onResumeDisk={handleResumeDisk}
                onRemoveDisk={handleOpenRemoveDisk}
                onVerifyDisk={handleVerifyDisk}
              />
            </Card>
          ) : (
            <>
              <DiskSummaryBar
                runId={detail.run.run_id}
                runStatus={curStatus}
                runSummary={detail.run}
                disks={detail.disks}
                fallbackUnassignedItems={detail.unassigned_items ?? 0}
                fallbackUnassignedBytes={detail.unassigned_bytes ?? 0}
              />
              <div className="disk-card-grid">
                {detail.disks.map((d) => (
                  <DiskStatusCard
                    key={d.disk_uuid}
                    runId={detail.run.run_id}
                    runStatus={curStatus}
                    fallbackDisk={d}
                    onForceFailover={handleForceFailover}
                    onRetryOnline={handleRetryOnline}
                    onPauseDisk={handlePauseDisk}
                    onResumeDisk={handleResumeDisk}
                    onRemoveDisk={handleOpenRemoveDisk}
                    onVerifyDisk={handleVerifyDisk}
                  />
                ))}
              </div>
            </>
          )}

          <Card
            size="small"
            styles={{
              body: itemsExpanded ? undefined : { display: 'none', padding: 0 },
            }}
            title={
              <Space size={8} wrap>
                <span>Episode 下载执行明细</span>
                <RunFailedCountBadge runId={detail.run.run_id} fallbackFailed={detail.run.failed_items} />
                {!itemsExpanded ? (
                  <span style={{ fontSize: 12, fontWeight: 400, color: 'var(--text-secondary)' }}>
                    已默认折叠以聚焦磁盘监控，需排查单条记录或重试失败项时展开
                  </span>
                ) : null}
              </Space>
            }
            extra={
              <Button
                size="small"
                type="text"
                icon={itemsExpanded ? <DownOutlined /> : <RightOutlined />}
                aria-expanded={itemsExpanded}
                onClick={() => setItemsExpanded((prev) => !prev)}
              >
                {itemsExpanded ? '收起明细列表' : '展开明细列表'}
              </Button>
            }
          >
            {itemsExpanded ? (
              <RunItemsTable
                runId={detail.run.run_id}
                disks={detail.disks}
                refreshKey={itemsRefreshKey}
                onRetried={handleItemsRetried}
              />
            ) : null}
          </Card>
        </>
      ) : null}

      {tuningMounted ? (
        <React.Suspense fallback={null}>
          <LiveTuningDrawer
            open={tuningOpen}
            onClose={handleCloseTuning}
            runId={activeRunId}
            runStatus={curStatus}
            runDisks={detail?.disks ?? []}
            onPauseDisk={handlePauseDisk}
            onResumeDisk={handleResumeDisk}
            onChanged={handleTuningChanged}
          />
        </React.Suspense>
      ) : null}

      <ReassignDisksModal
        open={reassignOpen}
        runId={activeRunId}
        runName={detail?.run.run_name || activeRunId}
        boundDisks={detail?.disks ?? []}
        isRunLive={isRunLive}
        fallbackTotalItems={detail?.run.total_items ?? 0}
        fallbackExpectedBytes={detail?.run.expected_bytes ?? 0}
        fallbackUnassignedItems={detail?.unassigned_items ?? 0}
        fallbackUnassignedBytes={detail?.unassigned_bytes ?? 0}
        onClose={handleCloseReassign}
        onReassigned={handleDiskTopologyChanged}
      />

      <RemoveDiskModal
        open={Boolean(removeTarget)}
        runId={activeRunId}
        diskUuid={removeTarget?.uuid ?? ''}
        diskLabel={removeTarget?.label ?? ''}
        onClose={handleCloseRemove}
        onRemoved={handleDiskTopologyChanged}
      />

      <VerifyRunModal
        open={verifyState.open}
        runId={activeRunId}
        runName={detail?.run.run_name || activeRunId}
        disks={detail?.disks ?? []}
        initialDiskUuid={verifyState.diskUuid}
        onRunMutated={handleDiskTopologyChanged}
        onClose={handleCloseVerify}
      />
    </div>
  );
};
