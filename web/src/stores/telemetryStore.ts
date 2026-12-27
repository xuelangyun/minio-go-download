import { create } from 'zustand';
import type { CheckJobSummary } from '../types/checker';
import type { ConsolidationJobTelemetry } from '../types/consolidate';
import type { ActiveRunTelemetry, DiskTelemetry, ShutdownStatus, TelemetryFrame } from '../types/telemetry';

/** SSE 实时遥测状态（按盘细粒度索引减少重渲染） */
export interface TelemetryState {
  /** SSE 连接状态 */
  connected: boolean;
  /** 最近帧时间戳（毫秒） */
  lastTimestampMs: number;
  /** 活跃下载批次列表 */
  activeRuns: ActiveRunTelemetry[];
  /** 按 run_id 索引的活跃批次 */
  runById: Record<string, ActiveRunTelemetry>;
  /** 按 `${run_id}::${disk_uuid}` 索引的单盘遥测 */
  diskByKey: Record<string, DiskTelemetry>;
  /** 当前活跃 PG 核查任务 */
  activeCheck: CheckJobSummary | null;
  /** 当前活跃或暂停的盘间任务归类作业 */
  activeConsolidation: ConsolidationJobTelemetry | null;
  /** 服务端安全退出实时收尾状态（正常运行时为 null） */
  shutdown: ShutdownStatus | null;
  /** 设置连接状态 */
  setConnected: (connected: boolean) => void;
  /** 推入一帧 500ms SSE 遥测数据 */
  applyFrame: (frame: TelemetryFrame) => void;
}

export const useTelemetryStore = create<TelemetryState>((set) => ({
  connected: false,
  lastTimestampMs: 0,
  activeRuns: [],
  runById: {},
  diskByKey: {},
  activeCheck: null,
  activeConsolidation: null,
  shutdown: null,

  setConnected: (connected) => set({ connected }),

  applyFrame: (frame) =>
    set(() => {
      const runs = frame.active_runs ?? [];
      const runById: Record<string, ActiveRunTelemetry> = {};
      const diskByKey: Record<string, DiskTelemetry> = {};

      for (const r of runs) {
        runById[r.run_id] = r;
        for (const d of r.disks ?? []) {
          diskByKey[`${r.run_id}::${d.disk_uuid}`] = d;
        }
      }

      return {
        lastTimestampMs: frame.timestamp_ms,
        activeRuns: runs,
        runById,
        diskByKey,
        activeCheck: frame.active_check ?? null,
        activeConsolidation: frame.active_consolidation ?? null,
        shutdown: frame.shutdown ?? null,
      };
    }),
}));
