import React from 'react';
import ReactDOM from 'react-dom/client';
import { ConfigProvider, theme } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import { App } from './App';
import {
  THEME_STORAGE_KEY,
  readStoredThemePreference,
  useAppStore,
} from './stores/appStore';
import './index.css';

/** 顶层主题同步器：支持系统深浅色联动、三态切换与跨标签页 storage 同步 */
const RootApp: React.FC = () => {
  const resolvedTheme = useAppStore((s) => s.resolvedTheme);
  const syncResolvedTheme = useAppStore((s) => s.syncResolvedTheme);

  React.useEffect(() => {
    document.documentElement.dataset.theme = resolvedTheme;
    document.documentElement.style.colorScheme = resolvedTheme;
  }, [resolvedTheme]);

  React.useEffect(() => {
    const mq = window.matchMedia?.('(prefers-color-scheme: dark)');
    const onMediaChange = () => syncResolvedTheme();
    mq?.addEventListener('change', onMediaChange);

    const onStorage = (evt: StorageEvent) => {
      if (evt.key === null || evt.key === THEME_STORAGE_KEY) {
        syncResolvedTheme(readStoredThemePreference());
      }
    };
    window.addEventListener('storage', onStorage);

    return () => {
      mq?.removeEventListener('change', onMediaChange);
      window.removeEventListener('storage', onStorage);
    };
  }, [syncResolvedTheme]);

  return (
    <ConfigProvider
      locale={zhCN}
      theme={{
        algorithm: resolvedTheme === 'dark' ? theme.darkAlgorithm : theme.defaultAlgorithm,
      }}
    >
      <App />
    </ConfigProvider>
  );
};

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <RootApp />
  </React.StrictMode>,
);
