import React from 'react';
import {
  Button,
  Checkbox,
  Modal,
  Popconfirm,
  Select,
  Space,
  Spin,
  Table,
  Tag,
  Tooltip,
  message,
} from 'antd';
import {
  CheckCircleOutlined,
  ClockCircleOutlined,
  CloudDownloadOutlined,
  ExclamationCircleOutlined,
  FileExcelOutlined,
  InfoCircleOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  StopOutlined,
  SyncOutlined,
} from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';
import {
  downloadRunExcelReport,
  requeueMissingRunItems,
  verifyDownloadRunData,
} from '../../api/downloadApi';
import { isRequestCancelledError } from '../../api/http';
import { useTelemetryStore } from '../../stores/telemetryStore';
import type {
  DiskVerificationSummary,
  RequeueMissingItemsResult,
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
  /** 当前批次状态（可选，用于精确区分“下载中”与“未完成”） */
  runStatus?: string;
  /** 批次绑定磁盘列表 */
  disks: DownloadRunDisk[];
  /** 缺失项重置补下后通知父页面刷新批次与明细 */
  onRunMutated?: () => void;
  /** 关闭回调 */
  onClose: () => void;
}

const ISSUE_LABEL_MAP: Readonly<Record<string, { label: string; color: string }>> = {
  MISSING: { label: '缺失目录', color: 'error' },
  MISPLACED: { label: '跨盘偏移', color: 'warning' },
  SIZE_MISMATCH: { label: '大小不一致', color: 'orange' },
  DUPLICATE_RESIDUAL: { label: '残留重复', color: 'magenta' },
};

/** 逐盘核对表格展示行（合并台账快照与实盘核验结果） */
interface VerifyDiskRow {
  /** 磁盘 UUID */
  disk_uuid: string;
  /** 磁盘备注名 */
  label: string;
  /** 挂载点 */
  mount_point: string;
  /** 调度优先级 */
  priority_order: number;
  /** 快照运行状态 */
  runtime_state: string;
  /** 台账分配总条数 */
  assigned_items: number;
  /** 台账已完成条数（含空目录跳过） */
  completed_items: number;
  /** 台账已写字节 */
  written_bytes: number;
  /** 快照在线状态 */
  disk_online?: boolean;
  /** 快照离线原因 */
  disk_offline_reason?: string;
  /** 是否已完成本次实盘核对 */
  verified: boolean;
  /** 是否正在核对中 */
  checking: boolean;
  /** 本盘核对耗时（毫秒） */
  duration_ms?: number;
  /** 本盘是否执行了深度大小核对 */
  deep_checked?: boolean;
  /** 实盘核对汇总（未核对时为空） */
  summary: DiskVerificationSummary | null;
}

/** 单盘下载任务完成状态判定结果 */
interface DiskTaskStatusInfo {
  /** 是否已全部完成（无待处理/失败项且分配 > 0） */
  done: boolean;
  /** 状态文案 */
  label: string;
  /** 标签颜色 */
  color: string;
  /** 剩余未完成条数 */
  remaining: number;
  /** 悬停明细提示 */
  tooltip: string;
  /** 是否处于实时下载中 */
  downloading?: boolean;
}

/** 结合实盘核对快照、实时遥测与持久化台账判定单盘下载任务是否完成 */
function resolveDiskTaskStatus(params: {
  assigned: number;
  completed: number;
  runtimeState: string;
  isLive: boolean;
  liveEta?: number;
  summary: DiskVerificationSummary | null;
}): DiskTaskStatusInfo {
  const { isLive, liveEta, runtimeState, summary } = params;

  let totalAssigned = params.assigned;
  let doneCount = params.completed;
  let remaining = Math.max(0, totalAssigned - doneCount);

  // 非活跃态下优先采信最新核对接口返回的实时 SQLite 统计；活跃态下采信实时遥测
  if (!isLive && summary) {
    totalAssigned = summary.total_assigned_items;
    doneCount = summary.completed_expected_items + summary.skipped_empty_items;
    remaining = summary.pending_or_failed_items;
  }

  if (totalAssigned <= 0) {
    return {
      done: false,
      label: '无任务',
      color: 'default',
      remaining: 0,
      tooltip: '本批次未向该盘分配数据条目',
    };
  }

  const isDone = remaining === 0 && (!isLive || (liveEta ?? -1) === 0);
  if (isDone) {
    return {
      done: true,
      label: '已完成',
      color: 'success',
      remaining: 0,
      tooltip: `本盘任务已全部完成（${doneCount.toLocaleString()} / ${totalAssigned.toLocaleString()} 条）`,
    };
  }

  const tooltip = `本盘任务未完成：已完成 ${doneCount.toLocaleString()} / 共分配 ${totalAssigned.toLocaleString()} 条，剩余 ${remaining.toLocaleString()} 条`;
  if (isLive && runtimeState === 'ONLINE') {
    return {
      done: false,
      label: '下载中',
      color: 'processing',
      remaining,
      tooltip,
      downloading: true,
    };
  }
  if (runtimeState === 'PAUSED') {
    return {
      done: false,
      label: '已暂停',
      color: 'default',
      remaining,
      tooltip,
    };
  }
  if (runtimeState === 'FULL') {
    return {
      done: false,
      label: '已满',
      color: 'warning',
      remaining,
      tooltip,
    };
  }
  if (runtimeState === 'OFFLINE' || runtimeState === 'WAITING_RECONNECT') {
    return {
      done: false,
      label: '离线',
      color: 'error',
      remaining,
      tooltip,
    };
  }
  return {
    done: false,
    label: '未完成',
    color: 'warning',
    remaining,
    tooltip,
  };
}

/** 单盘任务完成状态单元格：细粒度订阅单盘实时遥测，避免整弹窗随 500ms SSE 重渲染 */
const DiskTaskStatusCell: React.FC<{
  runId: string;
  runStatus: string;
  row: VerifyDiskRow;
}> = React.memo(({ runId, runStatus, row }) => {
  const key = `${runId}::${row.disk_uuid}`;
  const live = useTelemetryStore((s) => s.diskByKey[key]);
  const isLive = (runStatus === 'RUNNING' || runStatus === 'PAUSED_WAIT_DISK') && Boolean(live);

  const info = resolveDiskTaskStatus({
    assigned: live?.assigned_items ?? row.assigned_items,
    completed: live?.completed_items ?? row.completed_items,
    runtimeState: live?.runtime_state ?? row.runtime_state,
    isLive,
    liveEta: live?.eta_seconds,
    summary: row.summary,
  });

  return (
    <Tooltip title={info.tooltip}>
      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4, whiteSpace: 'nowrap' }}>
        <Tag
          color={info.color}
          icon={
            info.done ? (
              <CheckCircleOutlined />
            ) : info.downloading ? (
              <SyncOutlined spin />
            ) : info.remaining > 0 ? (
              <ClockCircleOutlined />
            ) : undefined
          }
        >
          {info.label}
        </Tag>
        {info.remaining > 0 ? (
          <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--text-secondary)' }}>
            剩{info.remaining.toLocaleString()}
          </span>
        ) : null}
      </span>
    </Tooltip>
  );
});

/** 磁盘名称与挂载点单行展示：名称已含挂载点时自动去重，节省行高以容纳 10 块盘 */
function formatCompactDiskTitle(label: string, mountPoint: string): { main: string; sub: string } {
  const mp = mountPoint.trim();
  if (!mp || label.includes(mp)) {
    return { main: label, sub: '' };
  }
  return { main: label, sub: mp };
}

/** 单盘核对弹窗累计汇总指标 */
interface AccumulatedVerifyTotals {
  /** 已核对盘数 */
  verifiedDisks: number;
  /** 已核实存在条数 */
  verifiedItems: number;
  /** 已核实有效字节 */
  verifiedBytes: number;
  /** 缺失条数 */
  missingItems: number;
  /** 跨盘偏移条数 */
  misplacedItems: number;
  /** 大小不一致条数 */
  sizeMismatchItems: number;
  /** 残留重复条数 */
  residualDuplicateItems: number;
  /** 离线未验条数 */
  offlineUncheckedItems: number;
  /** 是否有更多未展开异常 */
  hasMoreIssues: boolean;
}

/** 查找指定磁盘之后下一个未核对的绑定盘 UUID */
function pickNextUnverifiedDisk(orderedDisks: DownloadRunDisk[], verifiedSet: Set<string>, currentUuid: string): string {
  const curIdx = orderedDisks.findIndex((d) => d.disk_uuid === currentUuid);
  for (let offset = 1; offset <= orderedDisks.length; offset += 1) {
    const idx = (curIdx + offset + orderedDisks.length) % orderedDisks.length;
    const candidate = orderedDisks[idx];
    if (candidate && !verifiedSet.has(candidate.disk_uuid)) {
      return candidate.disk_uuid;
    }
  }
  return currentUuid;
}

/** 批次单盘手动逐个数据核对弹窗（打开不自动执行，支持指定盘单核与可选逐盘顺序核对） */
export const VerifyRunModal: React.FC<VerifyRunModalProps> = React.memo(({
  open,
  runId,
  runName,
  runStatus = '',
  disks,
  onRunMutated,
  onClose,
}) => {
  const [scopeDiskUuid, setScopeDiskUuid] = React.useState('');
  const [deepCheckSize, setDeepCheckSize] = React.useState(false);
  const [loading, setLoading] = React.useState(false);
  const [requeueing, setRequeueing] = React.useState(false);
  const [runningSeq, setRunningSeq] = React.useState(false);
  const [activeDiskUuid, setActiveDiskUuid] = React.useState('');
  const [exporting, setExporting] = React.useState(false);
  const [latestReport, setLatestReport] = React.useState<RunVerificationReport | null>(null);
  const [verifiedMap, setVerifiedMap] = React.useState<Record<string, DiskVerificationSummary>>({});
  const [issuesByDisk, setIssuesByDisk] = React.useState<Record<string, VerifyIssueSample[]>>({});
  const [hasMoreByDisk, setHasMoreByDisk] = React.useState<Record<string, boolean>>({});
  const [durationByDisk, setDurationByDisk] = React.useState<Record<string, number>>({});
  const [deepByDisk, setDeepByDisk] = React.useState<Record<string, boolean>>({});

  const stopSeqRef = React.useRef(false);
  const abortCtrlRef = React.useRef<AbortController | null>(null);
  const sessionGenRef = React.useRef(0);
  const disksRef = React.useRef(disks);
  disksRef.current = disks;

  const sortedDisks = React.useMemo(
    () => [...disks].sort((a, b) => a.priority_order - b.priority_order),
    [disks],
  );

  // 立即中止在途核对 HTTP 请求并推进代次，确保关闭弹窗/切批次/重置/停止时不会串味或遗留后端扫盘
  const abortInFlightVerify = React.useCallback(() => {
    sessionGenRef.current += 1;
    if (abortCtrlRef.current) {
      abortCtrlRef.current.abort();
      abortCtrlRef.current = null;
    }
    setActiveDiskUuid('');
  }, []);

  // 清空本次弹窗内累计的逐盘核对记录
  const resetRecords = React.useCallback(() => {
    abortInFlightVerify();
    setLatestReport(null);
    setVerifiedMap({});
    setIssuesByDisk({});
    setHasMoreByDisk({});
    setDurationByDisk({});
    setDeepByDisk({});
  }, [abortInFlightVerify]);

  React.useEffect(() => {
    if (open) {
      stopSeqRef.current = false;
      const ordered = [...disksRef.current].sort((a, b) => a.priority_order - b.priority_order);
      setScopeDiskUuid(ordered[0]?.disk_uuid ?? '');
      setDeepCheckSize(false);
      setRunningSeq(false);
      setLoading(false);
      resetRecords();
    } else {
      stopSeqRef.current = true;
      abortInFlightVerify();
      setRunningSeq(false);
      setLoading(false);
    }
    return () => {
      stopSeqRef.current = true;
      abortInFlightVerify();
    };
  }, [open, runId, resetRecords, abortInFlightVerify]);

  // 请求后端核对指定单盘并合并结果到累计视图（严格校验代次防止旧请求回写污染）
  const verifySingleDisk = React.useCallback(
    async (targetDisk: string, deep: boolean): Promise<'ok' | 'error' | 'aborted'> => {
      if (!runId || !targetDisk) return 'error';
      if (abortCtrlRef.current) {
        abortCtrlRef.current.abort();
      }
      const ctrl = new AbortController();
      abortCtrlRef.current = ctrl;
      const gen = sessionGenRef.current;
      setActiveDiskUuid(targetDisk);
      try {
        const res = await verifyDownloadRunData(
          runId,
          {
            disk_uuid: targetDisk,
            deep_check_size: deep,
          },
          ctrl.signal,
        );
        if (gen !== sessionGenRef.current) {
          return 'aborted';
        }
        const diskSummary = res.disks.find((d) => d.disk_uuid === targetDisk) ?? res.disks[0];
        setLatestReport(res);
        if (diskSummary) {
          setVerifiedMap((prev) => ({ ...prev, [targetDisk]: diskSummary }));
        }
        setIssuesByDisk((prev) => ({ ...prev, [targetDisk]: res.issues ?? [] }));
        setHasMoreByDisk((prev) => ({ ...prev, [targetDisk]: Boolean(res.has_more_issues) }));
        setDurationByDisk((prev) => ({ ...prev, [targetDisk]: res.duration_ms }));
        setDeepByDisk((prev) => ({ ...prev, [targetDisk]: res.deep_check_size }));
        return 'ok';
      } catch (err) {
        if (gen !== sessionGenRef.current || isRequestCancelledError(err)) {
          return 'aborted';
        }
        message.error(err instanceof Error ? err.message : '单盘数据核对失败');
        return 'error';
      } finally {
        if (abortCtrlRef.current === ctrl) {
          abortCtrlRef.current = null;
        }
        if (gen === sessionGenRef.current) {
          setActiveDiskUuid('');
        }
      }
    },
    [runId],
  );

  // 触发单盘核对并在成功后自动将下拉框指向下一块未核对盘
  const handleVerifyOne = React.useCallback(
    async (targetDisk: string, autoAdvance: boolean) => {
      if (!targetDisk || loading) return;
      const gen = sessionGenRef.current;
      setLoading(true);
      setScopeDiskUuid(targetDisk);
      try {
        const status = await verifySingleDisk(targetDisk, deepCheckSize);
        if (status === 'ok' && autoAdvance && gen === sessionGenRef.current) {
          const verifiedSet = new Set(Object.keys(verifiedMap));
          verifiedSet.add(targetDisk);
          const next = pickNextUnverifiedDisk(sortedDisks, verifiedSet, targetDisk);
          if (next && next !== targetDisk) {
            setScopeDiskUuid(next);
          }
        }
      } finally {
        if (gen === sessionGenRef.current) {
          setLoading(false);
        }
      }
    },
    [deepCheckSize, loading, sortedDisks, verifiedMap, verifySingleDisk],
  );

  // 按优先级顺序逐盘发起单盘请求，每完成一盘立即刷新界面，支持随时真正中止当前盘与后续盘
  const handleVerifyRemainingSequentially = React.useCallback(async () => {
    const remaining = sortedDisks.filter((d) => !verifiedMap[d.disk_uuid]);
    if (remaining.length === 0 || loading) return;
    stopSeqRef.current = false;
    const gen = sessionGenRef.current;
    setLoading(true);
    setRunningSeq(true);
    let stopped = false;
    let okCount = 0;
    let failCount = 0;
    try {
      for (const diskItem of remaining) {
        if (stopSeqRef.current || gen !== sessionGenRef.current) {
          stopped = true;
          break;
        }
        setScopeDiskUuid(diskItem.disk_uuid);
        const status = await verifySingleDisk(diskItem.disk_uuid, deepCheckSize);
        if (status === 'aborted' || stopSeqRef.current || gen !== sessionGenRef.current) {
          stopped = true;
          break;
        }
        if (status === 'ok') {
          okCount += 1;
        } else {
          failCount += 1;
        }
      }
      if (stopped) {
        message.info('已停止核对并中止当前扫描，已完成的结果已保留');
      } else if (failCount > 0) {
        message.warning(`逐盘核对结束：成功 ${okCount} 块，失败 ${failCount} 块`);
      } else {
        message.success(`已完成剩余 ${okCount} 块磁盘的逐盘核对`);
      }
    } finally {
      setRunningSeq(false);
      setLoading(false);
    }
  }, [deepCheckSize, loading, sortedDisks, verifiedMap, verifySingleDisk]);

  const handleClose = React.useCallback(() => {
    stopSeqRef.current = true;
    abortInFlightVerify();
    onClose();
  }, [abortInFlightVerify, onClose]);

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

  /** 格式化缺失项一键重置补下的中文反馈摘要 */
  const formatRequeueFeedback = (res: RequeueMissingItemsResult): string => {
    const parts: string[] = [`已重置 ${res.requeued_count} 条实盘缺失项待补下`];
    const routeParts: string[] = [];
    if (res.kept_on_original_disk > 0) routeParts.push(`留原盘 ${res.kept_on_original_disk} 条`);
    if (res.reassigned_to_other_disk > 0) routeParts.push(`改派其他健康盘 ${res.reassigned_to_other_disk} 条`);
    if (res.unassigned_count > 0) routeParts.push(`空间不足转待分配 ${res.unassigned_count} 条`);
    if (routeParts.length > 0) parts.push(`（${routeParts.join('，')}）`);
    if (res.csv_synched_disks && res.csv_synched_disks.length > 0) {
      parts.push(`，已同步随盘 CSV：${res.csv_synched_disks.join('、')}`);
    }
    if (res.auto_started) {
      parts.push('，已加入补下队列');
    } else if (res.run_status === 'PAUSED' || res.run_status === 'PAUSED_WAIT_DISK') {
      parts.push('，批次保持暂停，恢复批次即可补下');
    }
    if ((res.skipped_misplaced_count ?? 0) > 0) {
      parts.push(`；跳过跨盘偏移 ${res.skipped_misplaced_count} 条`);
    }
    return parts.join('');
  };

  /** 二次实时复核并重置指定盘（或全部已核出纯缺失盘）的纯缺失项待补下，同步统计与随盘 CSV 后自动重核刷新 */
  const handleRequeueMissing = React.useCallback(
    async (targetDiskUuid?: string) => {
      if (!runId || loading || requeueing) return;
      const diskUuids = targetDiskUuid
        ? [targetDiskUuid]
        : sortedDisks
            .filter((d) => {
              const s = verifiedMap[d.disk_uuid];
              return Boolean(s && s.online && s.missing_items > s.misplaced_items);
            })
            .map((d) => d.disk_uuid);
      if (diskUuids.length === 0) return;

      setRequeueing(true);
      try {
        const merged: RequeueMissingItemsResult = {
          requeued_count: 0,
          requeued_bytes: 0,
          kept_on_original_disk: 0,
          reassigned_to_other_disk: 0,
          unassigned_count: 0,
          skipped_present_count: 0,
          skipped_misplaced_count: 0,
          csv_synched_disks: [],
          run_status: '',
          auto_started: false,
        };
        const syncedCsvSet = new Set<string>();
        for (const du of diskUuids) {
          const res = await requeueMissingRunItems(runId, {
            disk_uuid: du,
            auto_start: true,
          });
          merged.requeued_count += res.requeued_count;
          merged.requeued_bytes += res.requeued_bytes;
          merged.kept_on_original_disk += res.kept_on_original_disk;
          merged.reassigned_to_other_disk += res.reassigned_to_other_disk;
          merged.unassigned_count += res.unassigned_count;
          merged.skipped_present_count = (merged.skipped_present_count ?? 0) + (res.skipped_present_count ?? 0);
          merged.skipped_misplaced_count = (merged.skipped_misplaced_count ?? 0) + (res.skipped_misplaced_count ?? 0);
          merged.run_status = res.run_status || merged.run_status;
          merged.auto_started = Boolean(merged.auto_started || res.auto_started);
          for (const lbl of res.csv_synched_disks ?? []) {
            syncedCsvSet.add(lbl);
          }
        }
        merged.csv_synched_disks = Array.from(syncedCsvSet);

        if (merged.requeued_count > 0) {
          message.success(formatRequeueFeedback(merged), 6);
          onRunMutated?.();
          for (const du of diskUuids) {
            await verifySingleDisk(du, Boolean(deepByDisk[du]));
          }
        } else {
          message.info(
            `二次复核未发现需要重置的纯缺失项（实盘已存在 ${merged.skipped_present_count ?? 0} 条，跨盘偏移 ${merged.skipped_misplaced_count ?? 0} 条）`,
          );
        }
      } catch (err) {
        message.error(err instanceof Error ? err.message : '重置缺失项失败');
      } finally {
        setRequeueing(false);
      }
    },
    [deepByDisk, loading, onRunMutated, requeueing, runId, sortedDisks, verifiedMap, verifySingleDisk],
  );

  const rows: VerifyDiskRow[] = React.useMemo(
    () =>
      sortedDisks.map((d) => {
        const summary = verifiedMap[d.disk_uuid] ?? null;
        return {
          disk_uuid: d.disk_uuid,
          label: summary?.label || d.label || d.disk_uuid,
          mount_point: summary?.mount_point || d.mount_point || '',
          priority_order: d.priority_order,
          runtime_state: d.runtime_state || '',
          assigned_items: d.assigned_items,
          completed_items: d.completed_items,
          written_bytes: d.written_bytes,
          disk_online: d.disk_online,
          disk_offline_reason: d.disk_offline_reason,
          verified: summary !== null,
          checking: activeDiskUuid === d.disk_uuid,
          duration_ms: durationByDisk[d.disk_uuid],
          deep_checked: deepByDisk[d.disk_uuid],
          summary,
        };
      }),
    [activeDiskUuid, deepByDisk, durationByDisk, sortedDisks, verifiedMap],
  );

  const taskDoneDiskCount = React.useMemo(() => {
    let done = 0;
    for (const r of rows) {
      const info = resolveDiskTaskStatus({
        assigned: r.assigned_items,
        completed: r.completed_items,
        runtimeState: r.runtime_state,
        isLive: false,
        summary: r.summary,
      });
      if (info.done) done += 1;
    }
    return done;
  }, [rows]);

  const totals: AccumulatedVerifyTotals = React.useMemo(() => {
    const acc: AccumulatedVerifyTotals = {
      verifiedDisks: 0,
      verifiedItems: 0,
      verifiedBytes: 0,
      missingItems: 0,
      misplacedItems: 0,
      sizeMismatchItems: 0,
      residualDuplicateItems: 0,
      offlineUncheckedItems: 0,
      hasMoreIssues: false,
    };
    for (const d of sortedDisks) {
      const s = verifiedMap[d.disk_uuid];
      if (!s) continue;
      acc.verifiedDisks += 1;
      acc.verifiedItems += s.verified_items;
      acc.verifiedBytes += s.verified_bytes;
      acc.missingItems += s.missing_items;
      acc.misplacedItems += s.misplaced_items;
      acc.sizeMismatchItems += s.size_mismatch_items;
      acc.residualDuplicateItems += s.residual_duplicate_items;
      acc.offlineUncheckedItems += s.offline_unchecked_items;
      if (hasMoreByDisk[d.disk_uuid]) {
        acc.hasMoreIssues = true;
      }
    }
    return acc;
  }, [hasMoreByDisk, sortedDisks, verifiedMap]);

  const allIssues: VerifyIssueSample[] = React.useMemo(() => {
    const merged: VerifyIssueSample[] = [];
    for (const d of sortedDisks) {
      const list = issuesByDisk[d.disk_uuid];
      if (list && list.length > 0) {
        merged.push(...list);
      }
    }
    return merged;
  }, [issuesByDisk, sortedDisks]);

  const remainingCount = sortedDisks.length - totals.verifiedDisks;
  const hasAnomaly =
    totals.missingItems > 0 ||
    totals.sizeMismatchItems > 0 ||
    totals.residualDuplicateItems > 0 ||
    totals.offlineUncheckedItems > 0;
  const allDisksVerified = sortedDisks.length > 0 && totals.verifiedDisks === sortedDisks.length;
  const activeDiskLabel = activeDiskUuid
    ? sortedDisks.find((d) => d.disk_uuid === activeDiskUuid)?.label || activeDiskUuid
    : '';

  const diskColumns: ColumnsType<VerifyDiskRow> = [
    {
      title: '#',
      key: 'idx',
      width: 34,
      align: 'center',
      render: (_, __, idx) => (
        <span className="tabular-nums" style={{ color: 'var(--text-secondary)', fontSize: 11 }}>
          {idx + 1}
        </span>
      ),
    },
    {
      title: '磁盘',
      key: 'disk',
      width: 225,
      ellipsis: true,
      render: (_, r) => {
        const { main, sub } = formatCompactDiskTitle(r.label, r.mount_point);
        return (
          <Tooltip title={sub ? `${main} (${sub})` : main}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 5, minWidth: 0 }}>
              <span
                style={{
                  fontWeight: 600,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
              >
                {main}
              </span>
              {sub ? (
                <span
                  style={{
                    fontSize: 11,
                    color: 'var(--text-secondary)',
                    overflow: 'hidden',
                    textOverflow: 'ellipsis',
                    whiteSpace: 'nowrap',
                    flexShrink: 1,
                  }}
                >
                  {sub}
                </span>
              ) : null}
            </div>
          </Tooltip>
        );
      },
    },
    {
      title: '盘任务状态',
      key: 'task_status',
      width: 116,
      render: (_, r) => <DiskTaskStatusCell runId={runId} runStatus={runStatus} row={r} />,
    },
    {
      title: '核对状态',
      key: 'state',
      width: 82,
      render: (_, r) => {
        if (r.checking) {
          return <Tag color="processing">核对中</Tag>;
        }
        if (!r.summary) {
          return <Tag color="default">待核对</Tag>;
        }
        if (r.summary.online) {
          return (
            <Tooltip title={`耗时 ${r.duration_ms ?? 0}ms · ${r.deep_checked ? '深度大小' : '快速目录'}`}>
              <Tag color="success">在线已核</Tag>
            </Tooltip>
          );
        }
        return (
          <Tooltip title={r.summary.offline_reason || '磁盘离线'}>
            <Tag color="warning">离线未验</Tag>
          </Tooltip>
        );
      },
    },
    {
      title: '实盘 / 应落盘',
      key: 'items',
      width: 136,
      align: 'right',
      render: (_, r) => {
        if (!r.summary) {
          return (
            <span className="tabular-nums" style={{ color: 'var(--text-secondary)' }}>
              台账 {r.completed_items.toLocaleString()}
            </span>
          );
        }
        const s = r.summary;
        const tip = s.offline_unchecked_items > 0
          ? `离线未验 ${s.offline_unchecked_items.toLocaleString()} 条`
          : undefined;
        return (
          <Tooltip title={tip}>
            <span className="tabular-nums" style={{ whiteSpace: 'nowrap' }}>
              <strong style={{ color: s.missing_items > 0 ? '#cf1322' : '#389e0d' }}>
                {s.verified_items.toLocaleString()}
              </strong>
              <span style={{ color: 'var(--text-secondary)' }}>
                {' '}
                / {s.completed_expected_items.toLocaleString()}
              </span>
            </span>
          </Tooltip>
        );
      },
    },
    {
      title: '有效大小',
      key: 'bytes',
      width: 92,
      align: 'right',
      render: (_, r) => {
        if (!r.summary) {
          return (
            <span className="tabular-nums" style={{ color: 'var(--text-secondary)', whiteSpace: 'nowrap' }}>
              <BytesText bytes={r.written_bytes} />
            </span>
          );
        }
        const s = r.summary;
        return (
          <span className="tabular-nums" style={{ whiteSpace: 'nowrap' }}>
            <BytesText bytes={s.online ? s.verified_bytes : s.completed_expected_bytes} />
          </span>
        );
      },
    },
    {
      title: '异常情况',
      key: 'anomalies',
      width: 148,
      render: (_, r) => {
        if (!r.summary) {
          return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>;
        }
        const s = r.summary;
        if (!s.online) {
          return <Tag color="warning">离线未核验</Tag>;
        }
        return (
          <Space size={3} wrap className="tabular-nums">
            {s.missing_items === 0 && s.size_mismatch_items === 0 && s.residual_duplicate_items === 0 ? (
              <Tag color="success">无异常</Tag>
            ) : null}
            {s.missing_items > 0 ? <Tag color="error">缺 {s.missing_items}</Tag> : null}
            {s.misplaced_items > 0 ? <Tag color="warning">移位 {s.misplaced_items}</Tag> : null}
            {s.size_mismatch_items > 0 ? <Tag color="orange">差 {s.size_mismatch_items}</Tag> : null}
            {s.residual_duplicate_items > 0 ? <Tag color="magenta">残留 {s.residual_duplicate_items}</Tag> : null}
          </Space>
        );
      },
    },
    {
      title: '归类变动',
      key: 'moved',
      width: 94,
      render: (_, r) => {
        if (!r.summary) {
          return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>;
        }
        const s = r.summary;
        if (s.moved_in_items <= 0 && s.moved_out_items <= 0) {
          return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>无</span>;
        }
        return (
          <Tooltip
            title={
              <span className="tabular-nums">
                移入 {s.moved_in_items} 条 (<BytesText bytes={s.moved_in_bytes} />) · 移出 {s.moved_out_items} 条 (
                <BytesText bytes={s.moved_out_bytes} />)
              </span>
            }
          >
            <span className="tabular-nums" style={{ fontSize: 11, whiteSpace: 'nowrap' }}>
              入{s.moved_in_items}/出{s.moved_out_items}
            </span>
          </Tooltip>
        );
      },
    },
    {
      title: 'CSV',
      key: 'csv',
      width: 56,
      align: 'center',
      render: (_, r) => {
        if (!r.summary || !r.summary.online) {
          return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>--</span>;
        }
        if (r.summary.manifest_csv_exists) {
          return <Tag color="blue">存在</Tag>;
        }
        if (r.summary.completed_expected_items > 0) {
          return <Tag color="warning">缺失</Tag>;
        }
        return <span style={{ color: 'var(--text-secondary)', fontSize: 11 }}>无需</span>;
      },
    },
    {
      title: '操作',
      key: 'act',
      width: 118,
      align: 'right',
      render: (_, r) => {
        const pureMissing = r.summary && r.summary.online
          ? Math.max(0, r.summary.missing_items - r.summary.misplaced_items)
          : 0;
        return (
          <Space size={8} wrap={false}>
            <Button
              size="small"
              type="link"
              disabled={loading || requeueing}
              onClick={() => void handleVerifyOne(r.disk_uuid, !r.verified)}
            >
              {r.verified ? '重核' : '核对'}
            </Button>
            {pureMissing > 0 ? (
              <Popconfirm
                title={`重置「${r.label}」的 ${pureMissing} 条纯缺失项补下？`}
                description="后端将实时二次复核确认缺失（自动跳过跨盘偏移项），原盘满盘时自动改派至其他健康盘或待分配，并同步更新统计与随盘 CSV；暂停批次保持暂停，已完结批次自动拉起补下。"
                okText="确认重置补下"
                cancelText="取消"
                onConfirm={() => void handleRequeueMissing(r.disk_uuid)}
              >
                <Button
                  size="small"
                  type="link"
                  danger
                  disabled={loading || requeueing}
                >
                  重置补下
                </Button>
              </Popconfirm>
            ) : null}
          </Space>
        );
      },
    },
  ];

  const issueColumns: ColumnsType<VerifyIssueSample> = [
    {
      title: '异常类型',
      dataIndex: 'issue_type',
      key: 'issue_type',
      width: 92,
      render: (t: string) => {
        const meta = ISSUE_LABEL_MAP[t] ?? { label: t, color: 'default' };
        return <Tag color={meta.color}>{meta.label}</Tag>;
      },
    },
    { title: '所属盘', dataIndex: 'disk_label', key: 'disk_label', width: 150, ellipsis: true },
    { title: '任务名', dataIndex: 'task_group', key: 'task_group', width: 150, ellipsis: true },
    { title: '相对路径', dataIndex: 'local_rel_path', key: 'local_rel_path', width: 220, ellipsis: true },
    {
      title: '应有大小',
      dataIndex: 'expected_bytes',
      key: 'expected_bytes',
      width: 96,
      align: 'right',
      render: (v: number) => <span className="tabular-nums"><BytesText bytes={v} /></span>,
    },
    { title: '说明', dataIndex: 'message', key: 'message', ellipsis: true },
  ];

  const bannerTone = totals.verifiedDisks === 0
    ? 'info'
    : !hasAnomaly
      ? allDisksVerified
        ? 'success'
        : 'info'
      : totals.missingItems > 0 || totals.residualDuplicateItems > 0
        ? 'error'
        : 'warning';

  const bannerTitle = totals.verifiedDisks === 0
    ? '尚未开始核对：可单选磁盘核对或逐盘顺序核对剩余磁盘'
    : allDisksVerified && !hasAnomaly
      ? `全部 ${sortedDisks.length} 块盘核对通过（无缺失 · 无大小差 · 无残留）`
      : `已核对 ${totals.verifiedDisks}/${sortedDisks.length} 块盘${hasAnomaly ? ' · 发现待处理异常' : ' · 当前已核盘均通过'}`;

  const bannerIcon = bannerTone === 'success' ? (
    <CheckCircleOutlined style={{ color: '#52c41a', fontSize: 15 }} />
  ) : bannerTone === 'error' ? (
    <ExclamationCircleOutlined style={{ color: '#ff4d4f', fontSize: 15 }} />
  ) : bannerTone === 'warning' ? (
    <ExclamationCircleOutlined style={{ color: '#faad14', fontSize: 15 }} />
  ) : (
    <InfoCircleOutlined style={{ color: '#1677ff', fontSize: 15 }} />
  );

  return (
    <Modal
      open={open}
      onCancel={handleClose}
      className="verify-run-modal"
      style={{ top: 20 }}
      width={1180}
      title={
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, paddingRight: 24, minWidth: 0 }}>
          <SafetyCertificateOutlined style={{ color: '#1677ff', flexShrink: 0 }} />
          <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
            数据核对：{runName}
          </span>
          <Tag color="default" style={{ marginInlineEnd: 0, fontWeight: 400, flexShrink: 0 }}>
            {sortedDisks.length} 块盘 · {taskDoneDiskCount} 盘任务完成
          </Tag>
        </div>
      }
      destroyOnClose
      footer={[
        <Button
          key="export"
          size="small"
          icon={<FileExcelOutlined />}
          loading={exporting}
          onClick={() => void handleExportExcel()}
        >
          导出 Excel 统计表
        </Button>,
        <Button key="close" size="small" type="primary" onClick={handleClose}>
          关闭
        </Button>,
      ]}
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
        <div className="verify-toolbar">
          <Space size={8} wrap>
            <span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>目标盘</span>
            <Select
              size="small"
              style={{ width: 320 }}
              value={scopeDiskUuid || undefined}
              placeholder="请选择要核对的单块磁盘"
              disabled={loading || sortedDisks.length === 0}
              options={sortedDisks.map((d) => {
                const summary = verifiedMap[d.disk_uuid] ?? null;
                const taskInfo = resolveDiskTaskStatus({
                  assigned: d.assigned_items,
                  completed: d.completed_items,
                  runtimeState: d.runtime_state || '',
                  isLive: false,
                  summary,
                });
                const taskHint = taskInfo.done
                  ? '已完成'
                  : taskInfo.remaining > 0
                    ? `${taskInfo.label}·剩${taskInfo.remaining}`
                    : '无任务';
                const verifyHint = activeDiskUuid === d.disk_uuid
                  ? ' · 核对中'
                  : summary
                    ? ' · 已核'
                    : '';
                const { main, sub } = formatCompactDiskTitle(d.label || d.disk_uuid, d.mount_point || '');
                return {
                  label: `${main}${sub ? ` (${sub})` : ''} [${taskHint}${verifyHint}]`,
                  value: d.disk_uuid,
                };
              })}
              onChange={(val) => setScopeDiskUuid(val)}
            />
            <Tooltip title="开启后递归统计每个目录内所有常规文件的真实字节数，耗时较长">
              <Checkbox
                checked={deepCheckSize}
                disabled={loading}
                style={{ fontSize: 12 }}
                onChange={(e) => setDeepCheckSize(e.target.checked)}
              >
                深度核对文件大小
              </Checkbox>
            </Tooltip>
          </Space>
          <Space size={6} wrap>
            <Button
              type="primary"
              size="small"
              icon={<SafetyCertificateOutlined />}
              loading={loading && !runningSeq}
              disabled={!scopeDiskUuid || loading}
              onClick={() => void handleVerifyOne(scopeDiskUuid, true)}
            >
              {verifiedMap[scopeDiskUuid] ? '重核选中盘' : '核对选中盘'}
            </Button>
            {runningSeq ? (
              <Button
                danger
                size="small"
                icon={<StopOutlined />}
                onClick={() => {
                  stopSeqRef.current = true;
                  abortInFlightVerify();
                }}
              >
                停止核对
              </Button>
            ) : (
              <Button
                size="small"
                disabled={remainingCount === 0 || loading}
                onClick={() => void handleVerifyRemainingSequentially()}
              >
                逐盘核对剩余 ({remainingCount})
              </Button>
            )}
            {totals.verifiedDisks > 0 ? (
              <Button
                size="small"
                icon={<ReloadOutlined />}
                disabled={loading}
                onClick={resetRecords}
              >
                重置
              </Button>
            ) : null}
          </Space>
        </div>

        <Spin
          spinning={loading || requeueing}
          tip={requeueing ? '正在二次复核并重置缺失项、同步统计与随盘 CSV...' : activeDiskLabel ? `正在核验磁盘「${activeDiskLabel}」...` : '正在核验...'}
        >
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
            <div className={`verify-summary-banner verify-summary-banner--${bannerTone}`}>
              <div className="verify-summary-top">
                <div style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13, fontWeight: 600 }}>
                  {bannerIcon}
                  <span>{bannerTitle}</span>
                </div>
                <div className="verify-summary-kpis tabular-nums">
                  <span className="verify-kpi-pill">
                    已核 <strong style={{ color: allDisksVerified ? '#389e0d' : undefined }}>{totals.verifiedDisks}/{sortedDisks.length}</strong> 盘
                  </span>
                  <span className="verify-kpi-pill">
                    实盘 <strong style={{ color: '#389e0d' }}>{totals.verifiedItems.toLocaleString()}</strong> 条 · <BytesText bytes={totals.verifiedBytes} />
                  </span>
                  <span className="verify-kpi-pill">
                    缺 <strong style={{ color: totals.missingItems > 0 ? '#cf1322' : undefined }}>{totals.missingItems}</strong>
                    {totals.misplacedItems > 0 ? <> · 偏移 <strong style={{ color: '#d46b08' }}>{totals.misplacedItems}</strong></> : null}
                    {' '}· 大小差 <strong style={{ color: totals.sizeMismatchItems > 0 ? '#d46b08' : undefined }}>{totals.sizeMismatchItems}</strong>
                  </span>
                  {totals.residualDuplicateItems > 0 || totals.offlineUncheckedItems > 0 ? (
                    <span className="verify-kpi-pill">
                      残留 <strong style={{ color: totals.residualDuplicateItems > 0 ? '#c41d7f' : undefined }}>{totals.residualDuplicateItems}</strong>
                      {' '}· 离线未验 <strong>{totals.offlineUncheckedItems}</strong>
                    </span>
                  ) : null}
                </div>
              </div>
              <div className="verify-summary-meta tabular-nums">
                {latestReport ? (
                  <>
                    批次总况：共 {latestReport.run_total_items.toLocaleString()} 条（完成 {latestReport.run_completed_items.toLocaleString()} · 空跳过 {latestReport.run_skipped_empty_items.toLocaleString()} · 失败 {latestReport.run_failed_items.toLocaleString()} · 待处理 {latestReport.run_pending_items.toLocaleString()} · 待分配 {latestReport.unassigned_items.toLocaleString()}）
                    {latestReport.moved_total_items > 0 ? (
                      <> · 已归类移动 {latestReport.moved_total_items.toLocaleString()} 条（<BytesText bytes={latestReport.moved_total_bytes} />）</>
                    ) : null}
                  </>
                ) : (
                  <>
                    共绑定 {sortedDisks.length} 块磁盘（{taskDoneDiskCount} 块盘任务已完成
                    {sortedDisks.length - taskDoneDiskCount > 0 ? ` · ${sortedDisks.length - taskDoneDiskCount} 块未完成/无任务` : ''}
                    ）；单次仅扫描指定盘，不并发抢占其他磁盘 I/O。
                  </>
                )}
              </div>
            </div>

            <Table
              className="verify-compact-table"
              size="small"
              rowKey="disk_uuid"
              columns={diskColumns}
              dataSource={rows}
              pagination={false}
              rowClassName={(r) => {
                if (r.checking || r.disk_uuid === scopeDiskUuid) return 'verify-row-active';
                if (
                  r.summary &&
                  r.summary.online &&
                  (r.summary.missing_items > 0 || r.summary.size_mismatch_items > 0 || r.summary.residual_duplicate_items > 0)
                ) {
                  return 'verify-row-anomaly';
                }
                return '';
              }}
              scroll={{ x: 1080, y: rows.length > 10 ? 330 : undefined }}
            />

            {allIssues.length > 0 ? (
              <div>
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 8,
                    marginBottom: 4,
                    flexWrap: 'wrap',
                  }}
                >
                  <span style={{ fontWeight: 600, fontSize: 12 }}>
                    异常明细样本（显示 {allIssues.length} 条{totals.hasMoreIssues ? '，部分盘尚有更多未展开' : ''}）
                  </span>
                  {totals.missingItems - totals.misplacedItems > 0 ? (
                    <Popconfirm
                      title={`一键重置全部 ${totals.missingItems - totals.misplacedItems} 条纯缺失项补下？`}
                      description="将逐盘实时二次复核确认缺失（自动跳过跨盘偏移项），原盘已满时自动改派到同批其他有空间盘，并同步刷新统计与随盘 CSV。"
                      okText="确认重置补下"
                      cancelText="取消"
                      onConfirm={() => void handleRequeueMissing()}
                    >
                      <Button
                        size="small"
                        type="primary"
                        danger
                        icon={<CloudDownloadOutlined />}
                        loading={requeueing}
                        disabled={loading}
                      >
                        一键重置缺失项补下（{totals.missingItems - totals.misplacedItems} 条）
                      </Button>
                    </Popconfirm>
                  ) : null}
                </div>
                <Table
                  className="verify-compact-table"
                  size="small"
                  rowKey={(r) => `${r.issue_type}_${r.disk_uuid}_${r.item_id}`}
                  columns={issueColumns}
                  dataSource={allIssues}
                  pagination={{ pageSize: 5, size: 'small', hideOnSinglePage: true }}
                  scroll={{ x: 920, y: 175 }}
                />
              </div>
            ) : null}
          </div>
        </Spin>
      </div>
    </Modal>
  );
});
