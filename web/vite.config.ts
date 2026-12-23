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
          if (id.includes('@uiw/react-codemirror') || id.includes('@codemirror/')) {
            return 'vendor_editor';
          }
          if (id.includes('/antd/') || id.includes('\\antd\\') || id.includes('@ant-design/')) {
            return 'vendor_antd';
          }
          if (id.includes('/react/') || id.includes('\\react\\') || id.includes('/react-dom/') || id.includes('\\react-dom\\') || id.includes('/zustand/') || id.includes('\\zustand\\')) {
            return 'vendor_react';
          }
          return undefined;
        },
      },
    },
  },
});
