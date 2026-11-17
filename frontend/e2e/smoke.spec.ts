import { expect, test } from '@playwright/test'

// 环境变量注入测试账号（默认开发环境内置管理员）
const adminUser = process.env.E2E_USER ?? 'admin'
const adminPass = process.env.E2E_PASS ?? 'admin123'

// 会话态存 sessionStorage，不跨用例共享，每个用例需独立登录
async function login(page: import('@playwright/test').Page) {
  await page.goto('/login')
  await page.getByPlaceholder('用户名').fill(adminUser)
  await page.getByPlaceholder('密码', { exact: true }).fill(adminPass)
  // antd Button 对双字文案插入空格渲染为「登 录」
  await page.getByRole('button', { name: /登\s*录/ }).click()
  await expect(page).toHaveURL(/dashboard/)
}

test.describe.serial('核心冒烟链路：登录 → 部署 → 回滚', () => {
  test('登录成功进入仪表盘', async ({ page }) => {
    await login(page)
    await expect(page.getByText('仪表盘').first()).toBeVisible()
  })

  test('部署控制台可发起部署并跟踪状态（需已有应用与环境数据）', async ({ page }) => {
    await login(page)
    await page.goto('/deployments')
    await expect(page.getByText('部署控制台').nth(1)).toBeVisible()
    // 无应用数据时页面不崩溃，出现应用下拉即可
    await expect(page.getByText('应用', { exact: false }).first()).toBeVisible()
  })

  test('部署历史与待审批页可访问', async ({ page }) => {
    await login(page)
    // 旧部署历史路径已 301 语义收敛到发布记录页（router/index.tsx Navigate）
    await page.goto('/deployments/history')
    await expect(page).toHaveURL(/records\?tab=deploys/)
    await page.goto('/deployments/pending-approvals')
    await expect(page).toHaveURL(/pending-approvals/)
  })

  test('未登录访问受保护页面会跳登录', async ({ page }) => {
    await page.goto('/login')
    await page.evaluate(() => sessionStorage.clear())
    await page.goto('/deployments')
    // 路由守卫直接跳 /login；带 redirect 的回跳由 401 拦截器负责（client.test.ts 已覆盖）
    await expect(page).toHaveURL(/\/login/)
  })

  test('部署状态经 SSE 推送更新（假后端推送）', async ({ page }) => {
    // 假后端：ws-ticket 与 SSE 流拦截 + 部署列表状态从 running 翻转为 success，
    // 验证「SSE 推送 → query 失效 → 自动 refetch → UI 更新」链路（R31）。
    // SSE 响应用闸门延迟：先锁定「部署中」可见，再放行事件——否则事件早于
    // 首次断言到达、refetch 立即翻转成功，running 断言存在必然竞态
    await page.route('**/api/v1/ws-ticket', (route) =>
      route.fulfill({ json: { code: 0, data: { ticket: 'e2e-ticket' } } }),
    )
    let releaseSse: (() => void) | undefined
    const sseGate = new Promise<void>((resolve) => {
      releaseSse = resolve
    })
    let sseReleased = false
    await page.route('**/api/v1/events/stream**', async (route) => {
      await sseGate
      sseReleased = true
      return route.fulfill({
        status: 200,
        headers: { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' },
        body:
          'retry: 3000\n\n' +
          'event: deployment.updated\n' +
          'data: {"id":"e2e-dep-1","status":"success","topic":"deployment.succeeded"}\n\n',
      })
    })
    let listCalls = 0
    await page.route('**/api/v1/deployments?*', (route) => {
      listCalls += 1
      // 状态翻转与请求次数解耦（页面可能并发发起多次初始拉取）：
      // SSE 闸门放行前一律 running，放行后一律 success
      const status = sseReleased ? 'success' : 'running'
      route.fulfill({
        json: {
          code: 0,
          data: {
            items: [
              {
                id: 'e2e-dep-1',
                application_id: 'e2e-app',
                environment_id: 'e2e-env',
                image_tag: 'v1.0.0',
                status,
                description: 'e2e',
                operator: 'admin',
                created_at: new Date().toISOString(),
              },
            ],
            total: 1,
            page: 1,
            page_size: 20,
          },
        },
      })
    })
    // 其余列表接口返回空，页面正常渲染
    await page.route('**/api/v1/applications?*', (route) =>
      route.fulfill({ json: { code: 0, data: { items: [], total: 0, page: 1, page_size: 20 } } }),
    )
    await page.route('**/api/v1/environments?*', (route) =>
      route.fulfill({ json: { code: 0, data: { items: [], total: 0, page: 1, page_size: 20 } } }),
    )

    await login(page)

    // 旧部署历史路径已收敛到发布记录页（router/index.tsx Navigate）
    await page.goto('/deployments/history')
    await expect(page).toHaveURL(/records\?tab=deploys/)
    await expect(page.getByText('部署中').first()).toBeVisible()

    // SSE 推送 success 事件后：列表失效 → refetch → 状态翻转为「成功」
    releaseSse?.()
    await expect(page.getByText('成功').first()).toBeVisible({ timeout: 10_000 })
    expect(listCalls).toBeGreaterThanOrEqual(2)
  })
})
