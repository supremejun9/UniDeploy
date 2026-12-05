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
    // antd 主包与 echarts 属单库大包，再做内部拆分会产生循环 chunk；
    // 阈值放到 650KB，仅用于压掉这条已知告警，其余依赖仍按 500KB 默认心态治理
    chunkSizeWarningLimit: 650,
    // 大体积三方库独立分包：稳定依赖长效缓存，业务代码变更不失效 vendor 缓存。
    // 函数式分组：echarts 按需引入后入口为 echarts/core 等子路径，数组形式无法归组
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (!id.includes('node_modules')) return
          if (id.includes('echarts')) return 'echarts'
          if (id.includes('@xterm')) return 'xterm'
          // antd 再分层：图标留在 antd；rc-* 与 cssinjs 归 antd-rc。
          // 依赖方向 antd → antd-rc → react，避免出现循环 chunk。
          // 图标及其配色工具放进独立 chunk：rc-* 也会引用 icons，
          // 若把 @ant-design/colors 留在 antd-rc 会形成 antd-icons ⇄ antd-rc 循环
          if (id.includes('@ant-design/icons') || id.includes('@ant-design/colors')) return 'antd-icons'
          if (id.includes('@ant-design')) return 'antd-rc'
          if (id.includes('/rc-') || id.includes('@rc-component')) return 'antd-rc'
          if (id.includes('antd')) return 'antd'
          // scheduler 是 react-dom 的运行时依赖，必须与 react 同包，避免 react ⇄ vendor 循环
          // 精确匹配包目录：避免 @tanstack/react-query 等含 react 的库被误并入 react 包，
          // 否则它们对 vendor 的依赖会形成 react ⇄ vendor 循环
          if (
            id.includes('/node_modules/react/') ||
            id.includes('/node_modules/react-dom/') ||
            id.includes('/node_modules/react-router/') ||
            id.includes('/node_modules/react-router-dom/') ||
            id.includes('/node_modules/@remix-run/') ||
            id.includes('/node_modules/scheduler/')
          ) {
            return 'react'
          }
          // 其余三方依赖（dayjs / axios / zustand 等）统一进 vendor：
          // antd 与 rc-* 共享的 dayjs 若落进 antd，会造成 antd ⇄ antd-rc 循环
          return 'vendor'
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
    // Worker 数压半 + 放宽单用例超时，用少量总时长换全量跑稳定。
    // 实测最重的高交互用例单跑约 11s，CI 争用下可超过 60s，故留足 90s 余量。
    maxWorkers: '50%',
    testTimeout: 90000,
    coverage: {
      provider: 'v8',
      include: ['src/**/*.{ts,tsx}'],
      exclude: [
        'src/**/*.test.{ts,tsx}',
        'src/test/**',
        // 类型定义与纯常量不可执行
        'src/types/**',
      ],
      // 覆盖率门禁：基于全量实测（语句/行 74.7%、分支 82.7%、函数 60.5%）收紧，
      // 各维度保留约 4–7 个百分点缓冲，防止覆盖率无声下滑
      thresholds: {
        statements: 70,
        branches: 75,
        functions: 55,
        lines: 70,
      },
    },
  },
})
