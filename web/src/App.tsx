import React from 'react';
import { Alert, Badge, Button, Layout, Menu, Modal, Select, Space, Spin, Tabs, Tag, message } from 'antd';
import {
  CloudDownloadOutlined,
  ConsoleSqlOutlined,
  DatabaseOutlined,
  HddOutlined,
  PoweroffOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  SettingOutlined,
  WifiOutlined,
} from '@ant-design/icons';
import type { MenuProps } from 'antd';
import { requestSafeShutdown } from './api/settingsApi';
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

  const [shutdownPhase, setShutdownPhase] = React.useState<'idle' | 'stopping' | 'exited'>('idle');
  const shutdownPhaseRef = React.useRef<'idle' | 'stopping' | 'exited'>('idle');
  const esRef = React.useRef<EventSource | null>(null);
  const retryTimerRef = React.useRef<number | null>(null);

  React.useEffect(() => {
    shutdownPhaseRef.current = shutdownPhase;
  }, [shutdownPhase]);

  // 单一全局 SSE 通道，断线按 1s -> 2s -> 5s 指数退避重连（安全退出后停止自动重连）
  React.useEffect(() => {
    let closed = false;
    let retryIdx = 0;
    const delays = [1000, 2000, 5000];

    const connect = () => {
      if (closed || shutdownPhaseRef.current !== 'idle') return;
      const es = new EventSource('/api/v1/telemetry/stream');
      esRef.current = es;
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
        es.close();
        if (esRef.current === es) {
          esRef.current = null;
        }
        if (shutdownPhaseRef.current !== 'idle') {
          return;
        }
        if (!closed) {
          const wait = delays[Math.min(retryIdx, delays.length - 1)];
          retryIdx++;
          retryTimerRef.current = window.setTimeout(connect, wait);
        }
      };
    };

    connect();
    return () => {
      closed = true;
      if (retryTimerRef.current !== null) {
        window.clearTimeout(retryTimerRef.current);
        retryTimerRef.current = null;
      }
      esRef.current?.close();
      esRef.current = null;
    };
  }, []);

  // 安全退出触发后轮询探活，确认后端进程已彻底关闭并更新页面提示
  React.useEffect(() => {
    if (shutdownPhase !== 'stopping') return;
    let cancelled = false;
    const checkStopped = async () => {
      try {
        const resp = await fetch('/api/v1/settings', { cache: 'no-store' });
        if (!resp.ok && !cancelled) {
          setShutdownPhase('exited');
        }
      } catch {
        if (!cancelled) {
          setShutdownPhase('exited');
        }
      }
    };
    const timer = window.setInterval(() => {
      void checkStopped();
    }, 600);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [shutdownPhase]);

  const handleSafeExitClick = () => {
    if (shutdownPhase !== 'idle') return;
    const statusHints: string[] = [];
    if (activeRunsCount > 0) {
      statusHints.push(`当前有 ${activeRunsCount} 个正在运行的下载批次`);
    }
    if (hasActiveCheck) {
      statusHints.push('当前有正在运行的 PG 核查任务');
    }

    Modal.confirm({
      title: '确认安全退出服务？',
      okText: '确认安全退出',
      cancelText: '取消',
      okButtonProps: { danger: true },
      content: (
        <Space direction="vertical" size={6} style={{ marginTop: 6 }}>
          {statusHints.length > 0 ? (
            <Alert type="warning" showIcon message={statusHints.join('，')} />
          ) : null}
          <div>执行安全退出将按顺序完成以下保护动作：</div>
          <div>1. 暂停所有在途下载并清理 .staging 暂存残片，已完成的 Episode 完整保留；</div>
          <div>2. 优雅停止 PG 核查任务并刷新统计到 SQLite；</div>
          <div>3. 执行 SQLite WAL 刷盘并安全关闭服务进程（重启后可一键无缝续传）。</div>
        </Space>
      ),
      onOk: async () => {
        try {
          const res = await requestSafeShutdown();
          shutdownPhaseRef.current = 'stopping';
          setShutdownPhase('stopping');
          if (retryTimerRef.current !== null) {
            window.clearTimeout(retryTimerRef.current);
            retryTimerRef.current = null;
          }
          esRef.current?.close();
          esRef.current = null;
          useTelemetryStore.getState().setConnected(false);
          message.info(res.message || '已触发服务安全退出');
        } catch (err) {
          message.error(err instanceof Error ? err.message : '触发安全退出失败');
        }
      },
    });
  };

  const menuItems: MenuProps['items'] = [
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
    { key: 'manifests', icon: <DatabaseOutlined />, label: 'SQLite 数据集清单库' },
    { key: 'query-workbench', icon: <ConsoleSqlOutlined />, label: 'SQL 查询工作台' },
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
          <img
            src="/favicon.svg"
            alt=""
            width={24}
            height={24}
            aria-hidden="true"
            className="app-sider-logo"
          />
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
              {shutdownPhase === 'stopping' ? (
                <Tag color="warning">正在安全退出...</Tag>
              ) : shutdownPhase === 'exited' ? (
                <Tag color="default">服务已安全退出</Tag>
              ) : (
                <Tag icon={<WifiOutlined />} color={connected ? 'success' : 'error'}>
                  {connected ? '遥测流在线 (500ms)' : '遥测流重连中'}
                </Tag>
              )}
            </span>
            <Select<ThemePreference>
              size="small"
              aria-label="界面主题偏好"
              style={{ width: 132 }}
              value={themePreference}
              options={THEME_OPTIONS}
              onChange={(val) => setThemePreference(val)}
            />
            <Button
              size="small"
              danger
              icon={<PoweroffOutlined />}
              loading={shutdownPhase === 'stopping'}
              disabled={shutdownPhase === 'exited'}
              onClick={handleSafeExitClick}
            >
              安全退出
            </Button>
          </Space>
        </Header>

        <Content id="main-content" tabIndex={-1} className="app-content-main">
          {shutdownPhase === 'stopping' ? (
            <Alert
              type="warning"
              showIcon
              style={{ marginBottom: 12 }}
              message="正在安全退出服务，请勿强制杀进程或拔出磁盘"
              description="系统正在暂停在途下载、清理 .staging 暂存残片并刷新 SQLite WAL，完成后将自动提示。"
            />
          ) : null}
          {shutdownPhase === 'exited' ? (
            <Alert
              type="success"
              showIcon
              style={{ marginBottom: 12 }}
              message="服务已安全退出，所有进度与配置已持久化至 SQLite"
              description="现在可以安全关闭窗口、替换新版程序或拔出磁盘；重新启动服务后点击右侧按钮即可重新连接并无缝恢复下载。"
              action={
                <Button size="small" type="primary" icon={<ReloadOutlined />} onClick={() => window.location.reload()}>
                  重新连接
                </Button>
              }
            />
          ) : null}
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
