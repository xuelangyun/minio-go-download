import React from 'react';
import { Alert, Badge, Button, Layout, Menu, Modal, Radio, Select, Space, Spin, Tag, message } from 'antd';
import {
  CloudDownloadOutlined,
  ConsoleSqlOutlined,
  DatabaseOutlined,
  HddOutlined,
  PoweroffOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  SwapOutlined,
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
const ConsolidatePage = React.lazy(() =>
  import('./pages/consolidate/ConsolidatePage').then((m) => ({
    default: m.ConsolidatePage,
  })),
);
const DisksPage = React.lazy(() =>
  import('./pages/disks/DisksPage').then((m) => ({
    default: m.DisksPage,
  })),
);
const CheckerSettingsPage = React.lazy(() =>
  import('./pages/checker-settings/CheckerSettingsPage').then((m) => ({
    default: m.CheckerSettingsPage,
  })),
);

const { Sider, Header, Content } = Layout;

const THEME_OPTIONS: { label: string; value: ThemePreference }[] = [
  { label: '主题：跟随系统', value: 'system' },
  { label: '主题：浅色', value: 'light' },
  { label: '主题：深色', value: 'dark' },
];

/** 切到后台标签页后延迟断开 SSE 的宽限时间（毫秒），短切标签不反复重建 */
const SSE_BG_PAUSE_DELAY_MS = 4000;
/** 前台处于连接态时超过该时长未收到任何 telemetry 帧则判定僵尸连接并强制重建（毫秒） */
const SSE_STALE_FRAME_TIMEOUT_MS = 10000;
/** 前台看门狗巡检周期（毫秒） */
const SSE_WATCHDOG_INTERVAL_MS = 3000;

/** 独立的顶部实时总吞吐标签：量化到 0.1 MB/s，速率稳定时零重渲染且不穿透 App */
const HeaderThroughputTag: React.FC = React.memo(() => {
  const activeRunsCount = useTelemetryStore((s) => s.activeRuns.length);
  const totalSpeedRounded = useTelemetryStore((s) => {
    const sum = s.activeRuns.reduce((acc, r) => acc + r.total_speed_mbps, 0);
    return Math.round(sum * 10) / 10;
  });
  if (activeRunsCount === 0) return null;
  return (
    <Tag color="blue" className="tabular-nums">
      实时总吞吐：{totalSpeedRounded.toFixed(1)} MB/s
    </Tag>
  );
});

/** 安全退出收尾期间的独立实时进度横幅：仅在 stopping 时订阅 SSE shutdown 字段，零影响正常下载性能 */
const ShutdownProgressBanner: React.FC<{
  fallbackMode: 'drain' | 'immediate';
  aborting: boolean;
  onForceAbort: () => void;
}> = React.memo(({ fallbackMode, aborting, onForceAbort }) => {
  const shut = useTelemetryStore((s) => s.shutdown);
  const mode = shut?.mode || fallbackMode;
  const isDrain = mode !== 'immediate';
  const inFlight = shut?.in_flight_items ?? 0;
  const activeFiles = shut?.active_files ?? 0;
  const elapsed = shut?.elapsed_sec ?? 0;
  const timeout = shut?.timeout_sec ?? 180;

  if (isDrain) {
    return (
      <Alert
        type="warning"
        showIcon
        style={{ marginBottom: 12 }}
        message={
          <span className="tabular-nums">
            正在等待在途下载落盘后安全退出（已等待 {elapsed}s{timeout > 0 ? ` / 上限 ${timeout}s` : ''}）
          </span>
        }
        description={
          inFlight > 0 || activeFiles > 0
            ? `已停止派发新任务，当前剩余 ${inFlight} 条在途 Episode（${activeFiles} 路文件）正在落盘，完成后将自动导出清单、刷新 SQLite 并退出，请勿强制杀进程或拔盘。`
            : '在途下载已收拢，正在导出随盘清单、刷新 SQLite WAL 并关闭服务进程，请稍候...'
        }
        action={
          <Button size="small" danger loading={aborting} onClick={onForceAbort}>
            不再等待，立即中止
          </Button>
        }
      />
    );
  }

  return (
    <Alert
      type="warning"
      showIcon
      style={{ marginBottom: 12 }}
      message="正在中止在途下载并安全退出服务，请勿强制杀进程或拔出磁盘"
      description="系统正在终止剩余在途传输、清理 .staging 暂存残片并刷新 SQLite WAL，完成后将自动提示。"
    />
  );
});

/** 顶层应用骨架：维护单一 500ms SSE 连接（后台自动暂停、前台看门狗自愈与指数退避重连）与五大核心业务页面导航 */
export const App: React.FC = () => {
  const activePage = useAppStore((s) => s.activePage);
  const setActivePage = useAppStore((s) => s.setActivePage);
  const themePreference = useAppStore((s) => s.themePreference);
  const setThemePreference = useAppStore((s) => s.setThemePreference);

  const connected = useTelemetryStore((s) => s.connected);
  const activeRunsCount = useTelemetryStore((s) => s.activeRuns.length);
  const hasActiveCheck = useTelemetryStore((s) => Boolean(s.activeCheck));
  const hasActiveConsolidation = useTelemetryStore(
    (s) => s.activeConsolidation?.status === 'RUNNING' || s.activeConsolidation?.status === 'PAUSED',
  );
  const serverShuttingDown = useTelemetryStore((s) => Boolean(s.shutdown?.active));

  const [shutdownPhase, setShutdownPhase] = React.useState<'idle' | 'stopping' | 'exited'>('idle');
  const [exitModalOpen, setExitModalOpen] = React.useState(false);
  const [exitMode, setExitMode] = React.useState<'drain' | 'immediate'>('drain');
  const [exitSubmitting, setExitSubmitting] = React.useState(false);
  const [abortingExit, setAbortingExit] = React.useState(false);
  const shutdownPhaseRef = React.useRef<'idle' | 'stopping' | 'exited'>('idle');
  const esRef = React.useRef<EventSource | null>(null);
  const retryTimerRef = React.useRef<number | null>(null);

  React.useEffect(() => {
    shutdownPhaseRef.current = shutdownPhase;
  }, [shutdownPhase]);

  // 若其他标签页或系统信号触发了服务端安全退出，当前页自动切入收尾提示态
  React.useEffect(() => {
    if (serverShuttingDown && shutdownPhase === 'idle') {
      shutdownPhaseRef.current = 'stopping';
      setShutdownPhase('stopping');
    }
  }, [serverShuttingDown, shutdownPhase]);

  // 单一全局 SSE 通道：后台标签页自动暂停防止事件堆积与休眠卡死，切回前台秒级重建，前台 10s 无帧看门狗自愈
  React.useEffect(() => {
    let closed = false;
    let pausedInBg = false;
    let retryIdx = 0;
    let lastActivityAt = Date.now();
    let bgPauseTimer: number | null = null;
    const delays = [1000, 2000, 5000];

    const clearRetryTimer = () => {
      if (retryTimerRef.current !== null) {
        window.clearTimeout(retryTimerRef.current);
        retryTimerRef.current = null;
      }
    };

    const clearBgPauseTimer = () => {
      if (bgPauseTimer !== null) {
        window.clearTimeout(bgPauseTimer);
        bgPauseTimer = null;
      }
    };

    const closeCurrentES = () => {
      const cur = esRef.current;
      esRef.current = null;
      if (cur) {
        cur.close();
      }
    };

    const scheduleReconnect = () => {
      if (closed || pausedInBg || document.hidden || shutdownPhaseRef.current !== 'idle') {
        return;
      }
      clearRetryTimer();
      const wait = delays[Math.min(retryIdx, delays.length - 1)];
      retryIdx++;
      retryTimerRef.current = window.setTimeout(connect, wait);
    };

    const connect = () => {
      if (closed || document.hidden || shutdownPhaseRef.current !== 'idle') return;
      clearRetryTimer();
      closeCurrentES();
      pausedInBg = false;
      lastActivityAt = Date.now();

      const es = new EventSource('/api/v1/telemetry/stream');
      esRef.current = es;

      es.onopen = () => {
        if (esRef.current !== es || closed) return;
        retryIdx = 0;
        lastActivityAt = Date.now();
        useTelemetryStore.getState().setConnected(true);
      };

      es.addEventListener('telemetry', (evt) => {
        if (esRef.current !== es || closed || document.hidden) return;
        lastActivityAt = Date.now();
        try {
          const frame = JSON.parse((evt as MessageEvent<string>).data) as TelemetryFrame;
          const store = useTelemetryStore.getState();
          if (!store.connected) {
            store.setConnected(true);
          }
          store.applyFrame(frame);
        } catch {
          // 忽略异常帧
        }
      });

      es.onerror = () => {
        if (esRef.current !== es) return;
        useTelemetryStore.getState().setConnected(false);
        closeCurrentES();
        scheduleReconnect();
      };
    };

    const handleVisibilityChange = () => {
      if (closed || shutdownPhaseRef.current !== 'idle') return;
      if (document.hidden) {
        clearRetryTimer();
        if (bgPauseTimer === null) {
          bgPauseTimer = window.setTimeout(() => {
            bgPauseTimer = null;
            if (!closed && document.hidden) {
              pausedInBg = true;
              clearRetryTimer();
              closeCurrentES();
              useTelemetryStore.getState().setConnected(false);
            }
          }, SSE_BG_PAUSE_DELAY_MS);
        }
        return;
      }

      // 切回前台：取消后台断开计时，若已断开或连接已超时僵死则立即重建（Hub 会首帧立即推送最新状态）
      clearBgPauseTimer();
      const cur = esRef.current;
      const stale = Date.now() - lastActivityAt > SSE_BG_PAUSE_DELAY_MS;
      if (pausedInBg || !cur || cur.readyState === EventSource.CLOSED || stale) {
        retryIdx = 0;
        connect();
      }
    };

    const handleOnline = () => {
      if (closed || document.hidden || shutdownPhaseRef.current !== 'idle') return;
      if (!esRef.current || esRef.current.readyState === EventSource.CLOSED) {
        retryIdx = 0;
        connect();
      }
    };

    const watchdogTimer = window.setInterval(() => {
      if (closed || pausedInBg || document.hidden || shutdownPhaseRef.current !== 'idle') return;
      if (esRef.current && Date.now() - lastActivityAt > SSE_STALE_FRAME_TIMEOUT_MS) {
        useTelemetryStore.getState().setConnected(false);
        retryIdx = 0;
        connect();
      }
    }, SSE_WATCHDOG_INTERVAL_MS);

    document.addEventListener('visibilitychange', handleVisibilityChange);
    window.addEventListener('online', handleOnline);

    if (!document.hidden) {
      connect();
    } else {
      pausedInBg = true;
    }

    return () => {
      closed = true;
      window.clearInterval(watchdogTimer);
      clearBgPauseTimer();
      clearRetryTimer();
      document.removeEventListener('visibilitychange', handleVisibilityChange);
      window.removeEventListener('online', handleOnline);
      closeCurrentES();
    };
  }, []);

  // 安全退出触发后轮询探活，确认后端进程已彻底关闭并更新页面提示；同时保持 SSE 在线以显示在途收尾进度
  React.useEffect(() => {
    if (shutdownPhase !== 'stopping') return;
    let cancelled = false;
    const checkStopped = async () => {
      try {
        const resp = await fetch('/api/v1/settings', { cache: 'no-store' });
        if (!resp.ok && !cancelled) {
          esRef.current?.close();
          esRef.current = null;
          useTelemetryStore.getState().setConnected(false);
          setShutdownPhase('exited');
        }
      } catch {
        if (!cancelled) {
          esRef.current?.close();
          esRef.current = null;
          useTelemetryStore.getState().setConnected(false);
          setShutdownPhase('exited');
        }
      }
    };
    const timer = window.setInterval(() => {
      void checkStopped();
    }, 800);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [shutdownPhase]);

  const handleSafeExitClick = () => {
    if (shutdownPhase !== 'idle') return;
    setExitMode('drain');
    setExitModalOpen(true);
  };

  const handleConfirmSafeExit = async () => {
    setExitSubmitting(true);
    try {
      const res = await requestSafeShutdown({
        drain_in_flight: exitMode === 'drain',
        drain_timeout_sec: 180,
      });
      setExitModalOpen(false);
      shutdownPhaseRef.current = 'stopping';
      setShutdownPhase('stopping');
      if (retryTimerRef.current !== null) {
        window.clearTimeout(retryTimerRef.current);
        retryTimerRef.current = null;
      }
      // Drain 模式下保持 SSE 连接，实时观察剩余在途条数清零；立即模式也可由探活自动感知退出
      if (!res.drain_in_flight) {
        esRef.current?.close();
        esRef.current = null;
        useTelemetryStore.getState().setConnected(false);
      }
      message.info(res.message || '已触发服务安全退出');
    } catch (err) {
      message.error(err instanceof Error ? err.message : '触发安全退出失败');
    } finally {
      setExitSubmitting(false);
    }
  };

  const handleForceAbortShutdown = React.useCallback(async () => {
    setAbortingExit(true);
    try {
      const res = await requestSafeShutdown({ force_abort_now: true });
      setExitMode('immediate');
      message.warning(res.message || '已转为立即中止退出');
    } catch (err) {
      message.error(err instanceof Error ? err.message : '发送立即中止指令失败');
    } finally {
      setAbortingExit(false);
    }
  }, []);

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
    {
      key: 'consolidate',
      icon: <SwapOutlined />,
      label: (
        <Space size={6}>
          <span>盘间任务归类</span>
          {hasActiveConsolidation ? <Badge status="processing" /> : null}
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
      case 'consolidate':
        return <ConsolidatePage />;
      case 'disks':
        return <DisksPage />;
      case 'checker-settings':
        return <CheckerSettingsPage />;
    }
  };

  return (
    <Layout style={{ height: '100vh', overflow: 'hidden' }}>
      <a href="#main-content" className="skip-link">
        跳至主内容
      </a>
      <Sider
        width={215}
        theme="dark"
        collapsible
        breakpoint="lg"
        style={{ height: '100vh', overflowY: 'auto' }}
      >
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

      <Layout style={{ minWidth: 0, height: '100vh', overflow: 'hidden' }}>
        <Header className="app-header" style={{ flexShrink: 0 }}>
          <h1 className="app-header-title">跨平台多 SSD 核查与 400MB/s 防掉盘下载控制台</h1>
          <Space size={10}>
            <HeaderThroughputTag />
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
            <ShutdownProgressBanner
              fallbackMode={exitMode}
              aborting={abortingExit}
              onForceAbort={() => void handleForceAbortShutdown()}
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

      <Modal
        title="确认安全退出服务？"
        open={exitModalOpen}
        onCancel={() => !exitSubmitting && setExitModalOpen(false)}
        okText={exitMode === 'drain' ? '等待在途下完并退出' : '立即中止并退出'}
        cancelText="取消"
        okButtonProps={{ danger: exitMode === 'immediate', loading: exitSubmitting }}
        onOk={() => void handleConfirmSafeExit()}
        width={540}
        destroyOnClose
      >
        <Space direction="vertical" size={12} style={{ width: '100%', marginTop: 6 }}>
          {activeRunsCount > 0 || hasActiveCheck || hasActiveConsolidation ? (
            <Alert
              type="warning"
              showIcon
              message={[
                activeRunsCount > 0 ? `当前有 ${activeRunsCount} 个正在运行的下载批次` : '',
                hasActiveConsolidation ? '当前有正在执行或暂停的盘间任务归类作业' : '',
                hasActiveCheck ? '当前有正在运行的 PG 核查任务' : '',
              ]
                .filter(Boolean)
                .join('，')}
            />
          ) : null}

          <Radio.Group
            value={exitMode}
            onChange={(e) => setExitMode(e.target.value as 'drain' | 'immediate')}
            style={{ width: '100%' }}
          >
            <Space direction="vertical" size={10} style={{ width: '100%' }}>
              <Radio value="drain" style={{ alignItems: 'flex-start' }}>
                <div>
                  <div style={{ fontWeight: 600 }}>等待正在下载的条目落盘后退出（推荐，不浪费已下载流量）</div>
                  <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginTop: 2 }}>
                    立即停止派发新任务，等待当前在途 Episode 写完提交并导出随盘清单后再关机（最长等待 180 秒；收尾期间随时可点「立即中止」）。
                  </div>
                </div>
              </Radio>
              <Radio value="immediate" style={{ alignItems: 'flex-start' }}>
                <div>
                  <div style={{ fontWeight: 600 }}>立即中止在途下载并快速退出</div>
                  <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginTop: 2 }}>
                    立刻中断当前在途传输并清理 .staging 残片，未完成条目下次重启后重新拉取（已完成的 Episode 完整保留）。
                  </div>
                </div>
              </Radio>
            </Space>
          </Radio.Group>
        </Space>
      </Modal>
    </Layout>
  );
};
