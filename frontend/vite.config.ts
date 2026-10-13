import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://localhost:8080',
        changeOrigin: true,
        ws: true,
      },
    },
  },
  build: {
    // 大体积三方库独立分包：稳定依赖长效缓存，业务代码变更不失效 vendor 缓存
    rollupOptions: {
      output: {
        manualChunks: {
          react: ['react', 'react-dom', 'react-router-dom'],
          antd: ['antd', '@ant-design/icons'],
          echarts: ['echarts'],
          xterm: ['@xterm/xterm', '@xterm/addon-fit'],
        },
      },
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    include: ['src/**/*.test.{ts,tsx}'],
    setupFiles: ['./src/test/setup.ts'],
    // AntD 交互测试为 CPU 密集型：并发过高时单用例被拉慢 3-5 倍，全量跑超时抖动。
    // Worker 数压半 + 放宽单用例超时，用少量总时长换全量跑稳定
    maxWorkers: '50%',
    testTimeout: 30000,
  },
})
