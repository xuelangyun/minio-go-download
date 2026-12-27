import { create } from 'zustand';

/** 顶层业务页面导航键 */
export type NavPageKey = 'query-workbench' | 'manifests' | 'downloads' | 'consolidate' | 'disks' | 'checker-settings';

/** 三态主题偏好（支持恢复跟随操作系统默认主题） */
export type ThemePreference = 'system' | 'light' | 'dark';

/** 实际生效的界面色彩方案 */
export type ResolvedTheme = 'light' | 'dark';

/** 本地持久化主题偏好键名（支持多标签页 storage 同步） */
export const THEME_STORAGE_KEY = 'minio_dl_theme_pref';

/** 解析操作系统当前深浅色偏好 */
export function getSystemTheme(): ResolvedTheme {
  if (typeof window !== 'undefined' && window.matchMedia?.('(prefers-color-scheme: dark)').matches) {
    return 'dark';
  }
  return 'light';
}

/** 读取本地已保存的三态主题偏好 */
export function readStoredThemePreference(): ThemePreference {
  if (typeof window === 'undefined') return 'system';
  try {
    const raw = window.localStorage.getItem(THEME_STORAGE_KEY);
    if (raw === 'light' || raw === 'dark' || raw === 'system') {
      return raw;
    }
  } catch {
    // 忽略隐私模式或禁用存储异常
  }
  return 'system';
}

/** 计算给定偏好下的实际生效主题 */
export function resolveTheme(pref: ThemePreference): ResolvedTheme {
  return pref === 'system' ? getSystemTheme() : pref;
}

/** 全局应用导航、主题偏好与跨页选中态 */
export interface AppState {
  /** 当前激活页面键 */
  activePage: NavPageKey;
  /** 下载监控页当前选中的批次 ID */
  selectedRunId: string;
  /** 盘间任务归类页预选中的批次 ID */
  consolidateRunId: string;
  /** 核查与设置页当前 Tab 键 */
  checkerSettingsTab: 'checker' | 'settings';
  /** 用户三态主题偏好（system/light/dark） */
  themePreference: ThemePreference;
  /** 当前生效主题（light/dark） */
  resolvedTheme: ResolvedTheme;
  /** 切换主页面 */
  setActivePage: (page: NavPageKey) => void;
  /** 跳转到下载监控页并定位到指定批次 */
  openDownloadRun: (runId: string) => void;
  /** 跳转到盘间任务归类页并预选指定批次 */
  openConsolidateRun: (runId: string) => void;
  /** 更新归类页选中的批次 ID */
  setConsolidateRunId: (runId: string) => void;
  /** 切换核查/设置子 Tab */
  setCheckerSettingsTab: (tab: 'checker' | 'settings') => void;
  /** 更新用户三态主题偏好并持久化到 localStorage */
  setThemePreference: (pref: ThemePreference) => void;
  /** 根据系统主题或跨标签页变更同步生效主题 */
  syncResolvedTheme: (pref?: ThemePreference) => void;
}

const initialPref = readStoredThemePreference();

export const useAppStore = create<AppState>((set, get) => ({
  // 默认首屏进入轻量级的「多盘下载监控」（~30KB），避免首屏同步拉取 CodeMirror 6（~566KB）与 PG 表结构请求
  activePage: 'downloads',
  selectedRunId: '',
  consolidateRunId: '',
  checkerSettingsTab: 'checker',
  themePreference: initialPref,
  resolvedTheme: resolveTheme(initialPref),

  setActivePage: (page) => set({ activePage: page }),
  openDownloadRun: (runId) => set({ activePage: 'downloads', selectedRunId: runId }),
  openConsolidateRun: (runId) => set({ activePage: 'consolidate', consolidateRunId: runId }),
  setConsolidateRunId: (runId) => set({ consolidateRunId: runId }),
  setCheckerSettingsTab: (tab) => set({ checkerSettingsTab: tab }),
  setThemePreference: (pref) => {
    try {
      if (pref === 'system') {
        window.localStorage.removeItem(THEME_STORAGE_KEY);
      } else {
        window.localStorage.setItem(THEME_STORAGE_KEY, pref);
      }
    } catch {
      // 忽略存储写入异常
    }
    set({ themePreference: pref, resolvedTheme: resolveTheme(pref) });
  },
  syncResolvedTheme: (pref) => {
    const nextPref = pref ?? get().themePreference;
    set({ themePreference: nextPref, resolvedTheme: resolveTheme(nextPref) });
  },
}));
