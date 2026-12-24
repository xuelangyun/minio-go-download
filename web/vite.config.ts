import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// Vite 构建与开发期代理配置
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (!id.includes('node_modules')) return undefined;
          const norm = id.replace(/\\/g, '/');
          // 仅固定拆分极少变动的 React 核心依赖用于浏览器长效缓存；
          // Antd 子组件与 CodeMirror 6 交由 Rollup 按 React.lazy 依赖图自动分包，
          // 避免非首屏的 Form/Tabs/Drawer/Editor 被强行拉回首屏或引发循环依赖。
          if (
            norm.includes('/react/') ||
            norm.includes('/react-dom/') ||
            norm.includes('/zustand/')
          ) {
            return 'vendor_react';
          }
          return undefined;
        },
      },
    },
  },
});
