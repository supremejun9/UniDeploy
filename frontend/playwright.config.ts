import { defineConfig, devices } from '@playwright/test'

// 冒烟链路：登录 → 部署 → 审批 → 回滚。
// 运行前置：
//   1. 后端已启动（http://localhost:8080），前端 dev server 或 CI webServer 已就绪
//   2. 首次执行浏览器安装：npx playwright install chromium
// 运行：npx playwright test
export default defineConfig({
  testDir: './e2e',
  timeout: 120_000,
  expect: { timeout: 10_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: 'list',
  use: {
    // 默认本地 vite dev server；CI/复用已部署栈时经 E2E_BASE_URL 覆盖
    // （如对 compose nginx:80 直接跑，需同时设 E2E_NO_WEBSERVER=1）
    baseURL: process.env.E2E_BASE_URL ?? 'http://localhost:5173',
    trace: 'retain-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: process.env.E2E_NO_WEBSERVER
    ? undefined
    : {
        command: 'npm run dev',
        url: 'http://localhost:5173',
        reuseExistingServer: true,
        timeout: 60_000,
      },
})
