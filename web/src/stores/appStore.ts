import { create } from 'zustand';

/** 顶层业务页面导航键 */
export type NavPageKey = 'query-workbench' | 'manifests' | 'downloads' | 'disks' | 'checker-settings';

/** 全局应用导航与跨页选中态 */
export interface AppState {
  /** 当前激活页面键 */
  activePage: NavPageKey;
  /** 下载监控页当前选中的批次 ID */
  selectedRunId: string;
  /** 核查与设置页当前 Tab 键 */
  checkerSettingsTab: 'checker' | 'settings';
  /** 切换主页面 */
  setActivePage: (page: NavPageKey) => void;
  /** 跳转到下载监控页并定位到指定批次 */
  openDownloadRun: (runId: string) => void;
  /** 切换核查/设置子 Tab */
  setCheckerSettingsTab: (tab: 'checker' | 'settings') => void;
}

export const useAppStore = create<AppState>((set) => ({
  activePage: 'query-workbench',
  selectedRunId: '',
  checkerSettingsTab: 'checker',

  setActivePage: (page) => set({ activePage: page }),
  openDownloadRun: (runId) => set({ activePage: 'downloads', selectedRunId: runId }),
  setCheckerSettingsTab: (tab) => set({ checkerSettingsTab: tab }),
}));
