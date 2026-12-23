import React from 'react';
import { Badge, Layout, Menu, Select, Space, Spin, Tabs, Tag } from 'antd';
import {
  CloudDownloadOutlined,
  ConsoleSqlOutlined,
  DatabaseOutlined,
  HddOutlined,
  SafetyCertificateOutlined,
  SettingOutlined,
  WifiOutlined,
} from '@ant-design/icons';
import type { MenuProps } from 'antd';
import { useAppStore, type NavPageKey, type ThemePreference } from './stores/appStore';
import { useTelemetryStore } from './stores/telemetryStore';
import type { TelemetryFrame } from './types/telemetry';

// 页面级按需代码分割，避免首屏同时解析 CodeMirror 6 等重型模块
const QueryWorkbenchPage = React.lazy(() =>
  import('./pages/query-workbench/QueryWorkbenchPage').then((m) => ({
    default: m.QueryWorkbenchPage,
  })),
);
const ManifestListPage = React.lazy(() =>
  import('./pages/manifests/ManifestListPage').then((m) => ({
    default: m.ManifestListPage,
  })),
);
const DownloadsPage = React.lazy(() =>
  import('./pages/downloads/DownloadsPage').then((m) => ({
    default: m.DownloadsPage,
  })),
);
const DisksPage = React.lazy(() =>
  import('./pages/disks/DisksPage').then((m) => ({
    default: m.DisksPage,
  })),
);
const CheckerCenterPage = React.lazy(() =>
  import('./pages/checker-settings/CheckerCenterPage').then((m) => ({
    default: m.CheckerCenterPage,
  })),
);
const SettingsPage = React.lazy(() =>
  import('./pages/checker-settings/SettingsPage').then((m) => ({
    default: m.SettingsPage,
  })),
);

const { Sider, Header, Content } = Layout;

const THEME_OPTIONS: { label: string; value: ThemePreference }[] = [
  { label: '主题：跟随系统', value: 'system' },
  { label: '主题：浅色', value: 'light' },
  { label: '主题：深色', value: 'dark' },
];

/** 顶层应用骨架：维护单一 500ms SSE 连接（指数退避自动重连）与五大核心业务页面导航 */
export const App: React.FC = () => {
  const activePage = useAppStore((s) => s.activePage);
  const setActivePage = useAppStore((s) => s.setActivePage);
  const checkerTab = useAppStore((s) => s.checkerSettingsTab);
  const setCheckerTab = useAppStore((s) => s.setCheckerSettingsTab);
  const themePreference = useAppStore((s) => s.themePreference);
  const setThemePreference = useAppStore((s) => s.setThemePreference);

  const connected = useTelemetryStore((s) => s.connected);
  const activeRunsCount = useTelemetryStore((s) => s.activeRuns.length);
  const totalSpeed = useTelemetryStore((s) =>
    s.activeRuns.reduce((acc, r) => acc + r.total_speed_mbps, 0),
  );
  const hasActiveCheck = useTelemetryStore((s) => Boolean(s.activeCheck));

  // 单一全局 SSE 通道，断线按 1s -> 2s -> 5s 指数退避重连
  React.useEffect(() => {
    let es: EventSource | null = null;
    let closed = false;
    let retryIdx = 0;
    const delays = [1000, 2000, 5000];
    let retryTimer: number | null = null;

    const connect = () => {
      if (closed) return;
      es = new EventSource('/api/v1/telemetry/stream');
      es.onopen = () => {
        retryIdx = 0;
        useTelemetryStore.getState().setConnected(true);
      };
      es.addEventListener('telemetry', (evt) => {
        try {
          const frame = JSON.parse((evt as MessageEvent<string>).data) as TelemetryFrame;
          useTelemetryStore.getState().applyFrame(frame);
        } catch {
          // 忽略异常帧
        }
      });
      es.onerror = () => {
        useTelemetryStore.getState().setConnected(false);
        es?.close();
        es = null;
        if (!closed) {
          const wait = delays[Math.min(retryIdx, delays.length - 1)];
          retryIdx++;
          retryTimer = window.setTimeout(connect, wait);
        }
      };
    };

    connect();
    return () => {
      closed = true;
      if (retryTimer !== null) window.clearTimeout(retryTimer);
      es?.close();
    };
  }, []);

  const menuItems: MenuProps['items'] = [
    { key: 'query-workbench', icon: <ConsoleSqlOutlined />, label: 'SQL 查询工作台' },
    { key: 'manifests', icon: <DatabaseOutlined />, label: 'SQLite 数据集清单库' },
    {
      key: 'downloads',
      icon: <CloudDownloadOutlined />,
      label: (
        <Space size={6}>
          <span>多盘下载监控</span>
          {activeRunsCount > 0 ? <Badge count={activeRunsCount} size="small" /> : null}
        </Space>
      ),
    },
    { key: 'disks', icon: <HddOutlined />, label: '磁盘管理与测速' },
    {
      key: 'checker-settings',
      icon: <SafetyCertificateOutlined />,
      label: (
        <Space size={6}>
          <span>PG 核查与设置</span>
          {hasActiveCheck ? <Badge status="processing" /> : null}
        </Space>
      ),
    },
  ];

  const renderPage = () => {
    switch (activePage) {
      case 'query-workbench':
        return <QueryWorkbenchPage />;
      case 'manifests':
        return <ManifestListPage />;
      case 'downloads':
        return <DownloadsPage />;
      case 'disks':
        return <DisksPage />;
      case 'checker-settings':
        return (
          <Tabs
            activeKey={checkerTab}
            onChange={(k) => setCheckerTab(k as 'checker' | 'settings')}
            items={[
              {
                key: 'checker',
                label: (
                  <Space size={6}>
                    <SafetyCertificateOutlined />
                    <span>PG 核查中心</span>
                  </Space>
                ),
                children: <CheckerCenterPage />,
              },
              {
                key: 'settings',
                label: (
                  <Space size={6}>
                    <SettingOutlined />
                    <span>系统设置与连通性</span>
                  </Space>
                ),
                children: <SettingsPage />,
              },
            ]}
          />
        );
    }
  };

  return (
    <Layout style={{ minHeight: '100vh' }}>
      <a href="#main-content" className="skip-link">
        跳至主内容
      </a>
      <Sider width={215} theme="dark" collapsible breakpoint="lg">
        <div className="app-sider-brand">
          <CloudDownloadOutlined aria-hidden="true" style={{ fontSize: 18, color: '#38bdf8' }} />
          <span>MinIO 极速下载台</span>
        </div>
        <Menu
          theme="dark"
          mode="inline"
          selectedKeys={[activePage]}
          items={menuItems}
          onClick={(info) => setActivePage(info.key as NavPageKey)}
        />
      </Sider>

      <Layout>
        <Header className="app-header">
          <h1 className="app-header-title">跨平台多 SSD 核查与 400MB/s 防掉盘下载控制台</h1>
          <Space size={10}>
            {activeRunsCount > 0 ? (
              <Tag color="blue" className="tabular-nums">
                实时总吞吐：{totalSpeed.toFixed(1)} MB/s
              </Tag>
            ) : null}
            <span aria-live="polite">
              <Tag icon={<WifiOutlined />} color={connected ? 'success' : 'error'}>
                {connected ? '遥测流在线 (500ms)' : '遥测流重连中'}
              </Tag>
            </span>
            <Select<ThemePreference>
              size="small"
              aria-label="界面主题偏好"
              style={{ width: 132 }}
              value={themePreference}
              options={THEME_OPTIONS}
              onChange={(val) => setThemePreference(val)}
            />
          </Space>
        </Header>

        <Content id="main-content" tabIndex={-1} className="app-content-main">
          <React.Suspense
            fallback={
              <div style={{ display: 'flex', justifyContent: 'center', padding: 64 }}>
                <Spin tip="页面加载中..." />
              </div>
            }
          >
            {renderPage()}
          </React.Suspense>
        </Content>
      </Layout>
    </Layout>
  );
};
