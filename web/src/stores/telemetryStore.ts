import { create } from 'zustand';
import type { CheckJobSummary } from '../types/checker';
import type { ActiveRunTelemetry, DiskTelemetry, TelemetryFrame } from '../types/telemetry';

/** 速率趋势曲线单个采样点 */
export interface SpeedSamplePoint {
  /** 时间标签（HH:mm:ss） */
  label: string;
  /** 全部盘总速率（MB/s） */
  totalSpeed: number;
  /** 各盘按 UUID 索引的瞬时速率 */
  diskSpeeds: Record<string, number>;
}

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
  /** 各批次最近 120 个采样点（60 秒窗口） */
  historyByRun: Record<string, SpeedSamplePoint[]>;
  /** 当前活跃 PG 核查任务 */
  activeCheck: CheckJobSummary | null;
  /** 设置连接状态 */
  setConnected: (connected: boolean) => void;
  /** 推入一帧 500ms SSE 遥测数据 */
  applyFrame: (frame: TelemetryFrame) => void;
}

const MAX_HISTORY_POINTS = 120;

function formatClock(tsMs: number): string {
  const d = new Date(tsMs);
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  const ss = String(d.getSeconds()).padStart(2, '0');
  return `${hh}:${mm}:${ss}`;
}

export const useTelemetryStore = create<TelemetryState>((set) => ({
  connected: false,
  lastTimestampMs: 0,
  activeRuns: [],
  runById: {},
  diskByKey: {},
  historyByRun: {},
  activeCheck: null,

  setConnected: (connected) => set({ connected }),

  applyFrame: (frame) =>
    set((prev) => {
      const runs = frame.active_runs ?? [];
      const runById: Record<string, ActiveRunTelemetry> = {};
      const diskByKey: Record<string, DiskTelemetry> = {};
      const nextHistory: Record<string, SpeedSamplePoint[]> = { ...prev.historyByRun };
      const clock = formatClock(frame.timestamp_ms);

      for (const r of runs) {
        runById[r.run_id] = r;
        const diskSpeeds: Record<string, number> = {};
        for (const d of r.disks ?? []) {
          diskByKey[`${r.run_id}::${d.disk_uuid}`] = d;
          diskSpeeds[d.disk_uuid] = Number(d.speed_mbps.toFixed(2));
        }
        const prevList = nextHistory[r.run_id] ?? [];
        const appended = [
          ...prevList,
          {
            label: clock,
            totalSpeed: Number(r.total_speed_mbps.toFixed(2)),
            diskSpeeds,
          },
        ];
        nextHistory[r.run_id] =
          appended.length > MAX_HISTORY_POINTS
            ? appended.slice(appended.length - MAX_HISTORY_POINTS)
            : appended;
      }

      return {
        lastTimestampMs: frame.timestamp_ms,
        activeRuns: runs,
        runById,
        diskByKey,
        historyByRun: nextHistory,
        activeCheck: frame.active_check ?? null,
      };
    }),
}));
