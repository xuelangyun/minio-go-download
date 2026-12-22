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
        manualChunks: {
          vendor_react: ['react', 'react-dom', 'zustand'],
          vendor_antd: ['antd', '@ant-design/icons'],
          vendor_editor: ['@uiw/react-codemirror', '@codemirror/lang-sql'],
          vendor_charts: ['echarts'],
        },
      },
    },
  },
});
