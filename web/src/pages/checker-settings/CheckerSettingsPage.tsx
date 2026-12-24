import React from 'react';
import { Space, Spin, Tabs } from 'antd';
import { SafetyCertificateOutlined, SettingOutlined } from '@ant-design/icons';
import { useAppStore } from '../../stores/appStore';

const CheckerCenterPage = React.lazy(() =>
  import('./CheckerCenterPage').then((m) => ({
    default: m.CheckerCenterPage,
  })),
);
const SettingsPage = React.lazy(() =>
  import('./SettingsPage').then((m) => ({
    default: m.SettingsPage,
  })),
);

/** 页面 5：PG 核查与系统设置容器页（独立懒加载 Tabs，避免首屏引入 rc-tabs） */
export const CheckerSettingsPage: React.FC = () => {
  const checkerTab = useAppStore((s) => s.checkerSettingsTab);
  const setCheckerTab = useAppStore((s) => s.setCheckerSettingsTab);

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
          children: (
            <React.Suspense
              fallback={
                <div style={{ padding: 48, textAlign: 'center' }}>
                  <Spin />
                </div>
              }
            >
              <CheckerCenterPage />
            </React.Suspense>
          ),
        },
        {
          key: 'settings',
          label: (
            <Space size={6}>
              <SettingOutlined />
              <span>系统设置与连通性</span>
            </Space>
          ),
          children: (
            <React.Suspense
              fallback={
                <div style={{ padding: 48, textAlign: 'center' }}>
                  <Spin />
                </div>
              }
            >
              <SettingsPage />
            </React.Suspense>
          ),
        },
      ]}
    />
  );
};
