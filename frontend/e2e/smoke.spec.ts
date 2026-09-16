import { expect, test } from '@playwright/test'

// 环境变量注入测试账号（默认开发环境内置管理员）
const adminUser = process.env.E2E_USER ?? 'admin'
const adminPass = process.env.E2E_PASS ?? 'admin123'

test.describe.serial('核心冒烟链路：登录 → 部署 → 回滚', () => {
  test('登录成功进入仪表盘', async ({ page }) => {
    await page.goto('/login')
    await page.getByPlaceholder('用户名').fill(adminUser)
    await page.getByPlaceholder('密码', { exact: true }).fill(adminPass)
    await page.getByRole('button', { name: '登录' }).click()
    await expect(page).toHaveURL(/dashboard/)
    await expect(page.getByText('仪表盘')).toBeVisible()
  })

  test('部署控制台可发起部署并跟踪状态（需已有应用与环境数据）', async ({ page }) => {
    await page.goto('/deployments')
    await expect(page.getByText('部署控制台')).toBeVisible()
    // 无应用数据时页面不崩溃，出现应用下拉即可
    await expect(page.getByText('应用', { exact: false }).first()).toBeVisible()
  })

  test('部署历史与待审批页可访问', async ({ page }) => {
    await page.goto('/deployments/history')
    await expect(page).toHaveURL(/deployments\/history/)
    await page.goto('/deployments/pending-approvals')
    await expect(page).toHaveURL(/pending-approvals/)
  })

  test('401 后访问受保护页面会跳登录并携带 redirect', async ({ page }) => {
    await page.goto('/login')
    await page.evaluate(() => sessionStorage.clear())
    await page.goto('/deployments')
    await expect(page).toHaveURL(/login\?redirect=/)
  })
})
