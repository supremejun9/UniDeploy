import { test, expect } from '@playwright/test'

// 仪表盘合并方案走查（一次性脚本，非长期用例）：
// 登录 → /dashboard → 断言新信息架构 8 面板与控制面侧栏 → 截图
const adminUser = process.env.E2E_USER ?? 'admin'
const adminPass = process.env.E2E_PASS ?? 'admin123'

test('dashboard merged layout walkthrough', async ({ page }) => {
  await page.goto('/login')
  await page.getByPlaceholder('用户名').fill(adminUser)
  await page.getByPlaceholder('密码', { exact: true }).fill(adminPass)
  await page.getByRole('button', { name: /登\s*录/ }).click()
  await page.waitForURL(/dashboard|\/$/, { timeout: 15000 })
  await page.goto('/dashboard')

  const titles = ['交付健康度', '交付趋势', '需要你处理', '环境状态', '失败原因分布', '发布时段', '交付效能', '最近部署']
  for (const t of titles) {
    await expect(page.getByText(t).first()).toBeVisible({ timeout: 15000 })
  }
  // 侧边栏控制面状态
  const cp = page.getByTestId('sider-control-plane')
  if (await cp.isVisible()) {
    console.log('CONTROL_PLANE:', (await cp.textContent())?.trim())
  }
  // 健康分环形仪表有值或无样本
  const health = page.locator('.ud-health')
  await expect(health).toBeVisible()
  console.log('HEALTH_CARD:', (await health.textContent())?.slice(0, 200))
  // 待办队列或空态
  const queue = page.locator('.ud-queue')
  await expect(queue).toBeVisible()
  console.log('QUEUE:', (await queue.textContent())?.slice(0, 200))
  // 环境矩阵行
  const matrix = page.locator('.ud-envmat')
  if (await matrix.isVisible()) console.log('ENVMAT:', (await matrix.textContent())?.slice(0, 200))
  // 热力图与图例
  await expect(page.locator('.ud-heat')).toBeVisible()
  await expect(page.locator('.ud-heat-scale')).toBeVisible()
  // 交付效能 4 盒
  await expect(page.locator('.ud-doragrid-cell')).toHaveCount(4)
  // 最近部署表
  const recent = page.locator('.ud-recent')
  await expect(recent).toBeVisible()

  // 逐屏滚动触发 Reveal 入场后回到顶部，再截全页
  await page.evaluate(async () => {
    for (let y = 0; y < document.body.scrollHeight; y += 400) {
      window.scrollTo(0, y)
      await new Promise((r) => setTimeout(r, 80))
    }
    window.scrollTo(0, 0)
  })
  await page.waitForTimeout(800)

  await page.screenshot({ path: '../test-results/dashboard-merged-top.png', fullPage: false })
  await page.screenshot({ path: '../test-results/dashboard-merged-full.png', fullPage: true })

  // 暗色主题切换走查
  await page.getByTestId('theme-toggle').click()
  await page.getByText('暗色', { exact: true }).click()
  await page.waitForTimeout(600)
  await page.screenshot({ path: '../test-results/dashboard-merged-dark.png', fullPage: true })
  await page.getByTestId('theme-toggle').click()
  await page.getByText('浅色', { exact: true }).click()
})
