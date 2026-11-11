import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://localhost:8081',
        changeOrigin: true,
        ws: true,
      },
    },
  },
  build: {
    // 大体积三方库独立分包：稳定依赖长效缓存，业务代码变更不失效 vendor 缓存。
    // 函数式分组：echarts 按需引入后入口为 echarts/core 等子路径，数组形式无法归组
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (!id.includes('node_modules')) return
          if (id.includes('echarts')) return 'echarts'
          if (id.includes('@xterm')) return 'xterm'
          if (id.includes('antd') || id.includes('@ant-design')) return 'antd'
          if (id.includes('/react') || id.includes('react-dom') || id.includes('react-router')) {
            return 'react'
          }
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
    coverage: {
      provider: 'v8',
      include: ['src/**/*.{ts,tsx}'],
      exclude: [
        'src/**/*.test.{ts,tsx}',
        'src/test/**',
        // 类型定义与纯常量不可执行
        'src/types/**',
      ],
      // 评测 P2-4：先落 40% 起步门禁（当前覆盖未精确盘点，待确认后逐季收紧）
      thresholds: {
        statements: 40,
        branches: 40,
        functions: 40,
        lines: 40,
      },
    },
  },
})
