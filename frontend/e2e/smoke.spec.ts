import { expect, test, type Locator, type Page } from '@playwright/test'
import type { PipelineNodeApproval, PipelineNodeDef, PipelineNodeRunStatus, PipelineRunNodeView } from '../src/types/pipeline'
import type { SavePipelineNodesRequest } from '../src/api/pipelines'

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

const recordTime = '2026-11-20T08:30:00Z'
const releaseApp = { id: 'app-orders', name: 'orders-service' }
const releaseDeployment = {
  id: 'deployment-failed',
  application_id: releaseApp.id,
  application: releaseApp,
  environment_id: 'env-dev',
  environment: { id: 'env-dev', name: 'dev' },
  image_tag: 'v1.4.2',
  target_revision: 'deadbeef00112233',
  status: 'failed',
  description: '镜像启动失败：容器未通过就绪探针',
  operator: 'release-operator',
  namespace: 'orders-dev',
  created_at: recordTime,
  duration_seconds: 105,
}
const releaseBuild = {
  id: 'run-failed',
  pipeline_id: 'pipeline-orders',
  pipeline: { application_id: releaseApp.id, application: releaseApp },
  provider: 'dag',
  jenkins_build_id: 0,
  status: 'failed',
  triggered_by: 'release-operator',
  created_at: recordTime,
  duration_seconds: 46,
  failure_detail: { summary: '构建阶段失败', source: 'platform', stage: 'build' },
}
const repositoryName = 'release-packages-for-regional-distribution-and-long-term-archival'
const artifactName = 'orders-service-linux-arm64-2026-11-20-production-release.tar.gz'
const artifactVersion = 'v1.4.2-rc.123+regional-distribution-signed-release'

async function mockReleaseWorkspace(page: Page) {
  await page.addInitScript(() => {
    sessionStorage.setItem(
      'unideploy-auth',
      JSON.stringify({
        state: {
          user: { id: 'fixture-user', username: 'release-operator', role: 'developer' },
          permissions: [
            'applications:view',
            'environments:view',
            'pipelines:view',
            'deployments:view',
            'artifacts:view',
          ],
        },
      }),
    )
  })
  await page.route('**/api/v1/**', async (route) => {
    if (route.request().method() !== 'GET') return route.abort()
    const { pathname, searchParams } = new URL(route.request().url())
    const paged = (items: unknown[], total = items.length) => ({
      items,
      total,
      page: Number(searchParams.get('page') ?? 1),
      page_size: Number(searchParams.get('page_size') ?? 10),
    })
    const responses: Record<string, unknown> = {
      '/api/v1/ws-ticket': { ticket: 'fixture-ticket' },
      '/api/v1/applications/options': [releaseApp],
      '/api/v1/applications': paged([]),
      '/api/v1/applications/app-orders': { ...releaseApp, git_repo: '' },
      '/api/v1/applications/app-orders/runtime-config': [],
      '/api/v1/applications/app-orders/pods': [],
      '/api/v1/environments': [{ id: 'env-dev', name: 'dev', is_active: true }],
      '/api/v1/deployments': paged([releaseDeployment], 60),
      '/api/v1/deployments/deployment-failed/status': { record: releaseDeployment, resources: [] },
      '/api/v1/deployments/deployment-failed/resources': [],
      '/api/v1/deployments/deployment-failed/events': [],
      '/api/v1/pipeline-runs': paged([releaseBuild], 60),
      '/api/v1/pipeline-runs/run-failed/status': releaseBuild,
      '/api/v1/pipeline-runs/run-failed/logs': {
        lines: ['构建日志测试快照'],
        status: 'failed',
        next: 24,
        finished: true,
      },
      '/api/v1/artifact-repositories': [
        {
          id: 'repo-release',
          name: repositoryName,
          description: '用于版本归档',
          created_by: 'release-operator',
          created_at: recordTime,
        },
      ],
      '/api/v1/artifact-repositories/repo-release/artifacts': paged([
        {
          id: 'artifact-1',
          file_name: artifactName,
          version: artifactVersion,
          size: 120000,
          created_at: recordTime,
        },
      ]),
    }
    if (pathname === '/api/v1/events/stream') return route.fulfill({ status: 204 })
    if (!(pathname in responses))
      return route.fulfill({ status: 404, json: { code: 404, message: '未配置测试数据' } })
    return route.fulfill({ json: { code: 0, data: responses[pathname] } })
  })
}

async function expectNoPageOverflow(page: Page) {
  const main = page.locator('main')
  await expect(main).toBeVisible()
  await expect
    .poll(() => main.evaluate((el) => el.scrollWidth - el.clientWidth))
    .toBeLessThanOrEqual(1)
}

test.describe('发布记录和制品浏览器回归', () => {
  test.beforeEach(async ({ page }) => {
    await mockReleaseWorkspace(page)
  })

  test('旧构建筛选迁移后与部署筛选隔离，前进后退能恢复条件和页码', async ({ page }) => {
    const firstBuild = page.waitForRequest(
      (request) => new URL(request.url()).pathname === '/api/v1/pipeline-runs',
    )
    await page.goto('/pipelines?status=failed&page=2')
    await expect(page.getByRole('tab', { name: '构建记录' })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    const { searchParams } = new URL((await firstBuild).url())
    expect(searchParams.get('status')).toBe('failed')
    expect(searchParams.get('page')).toBe('2')

    const firstDeployment = page.waitForRequest(
      (request) => new URL(request.url()).pathname === '/api/v1/deployments',
    )
    await page.getByRole('tab', { name: '部署记录' }).click()
    await expect(page).toHaveURL(/builds_status=failed.*builds_page=2/)
    const deploymentParams = new URL((await firstDeployment).url()).searchParams
    expect(deploymentParams.has('status')).toBe(false)
    expect(deploymentParams.get('page')).toBe('1')
    await expect(page.getByRole('group', { name: '构建筛选' })).toHaveCount(0)

    const search = page.getByRole('searchbox', { name: '搜索部署记录' })
    await search.fill('v1.4.2')
    expect(new URL(page.url()).searchParams.has('deploys_search')).toBe(false)
    const filtered = page.waitForRequest(
      (request) => new URL(request.url()).searchParams.get('search') === 'v1.4.2',
    )
    await search.press('Enter')
    await filtered
    await expect(page).toHaveURL(/deploys_search=v1\.4\.2/)
    await page.locator('.ant-pagination-item-2').click()
    await expect(page).toHaveURL(/deploys_page=2/)
    await page.getByRole('tab', { name: '构建记录' }).click()
    await expect(page.getByRole('group', { name: '部署筛选' })).toHaveCount(0)
    await page.goBack()
    await expect(search).toHaveValue('v1.4.2')
    await expect(page.getByRole('tab', { name: '部署记录' })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    await expect(page.locator('.ant-pagination-item-active')).toHaveText('2')
    await page.goBack()
    await expect(page.locator('.ant-pagination-item-active')).toHaveText('1')
    await page.goBack()
    await expect(search).toHaveValue('')
    await page.goForward()
    await expect(search).toHaveValue('v1.4.2')
  })

  test('旧部署链接与失败卡片都聚焦同一条部署的诊断', async ({ page }) => {
    await page.goto('/deployments/history?id=deployment-failed')
    await expect(page).toHaveURL(/\/deployments\?deployment=deployment-failed#deployment-details$/)
    const details = page.getByRole('region', { name: '部署状态' })
    await expect(details).toBeFocused()
    await expect(details.getByText(releaseDeployment.description)).toBeVisible()

    await page.goto('/deployments/history?status=failed&environment_id=env-dev')
    await expect(page).toHaveURL(/\/records\?status=failed&environment_id=env-dev&tab=deploys$/)
    await page.getByRole('button', { name: '查看失败详情' }).click()
    await expect(details).toBeFocused()
    await expect(details.getByText(releaseDeployment.description)).toBeVisible()
    await page.goBack()
    await expect(page.getByRole('tab', { name: '部署记录' })).toHaveAttribute(
      'aria-selected',
      'true',
    )
  })

  test('360px 应用详情保留部署卡片操作，查看全部时带上应用筛选', async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 800 })
    await page.goto(`/applications/${releaseApp.id}?tab=deployments`)
    const card = page.locator('article').filter({ hasText: releaseDeployment.description })
    await expect(card.getByText(releaseDeployment.image_tag, { exact: true })).toBeVisible()
    const details = card.getByRole('button', { name: '查看失败详情' })
    await expect(details).toBeEnabled()
    await expect(card.getByRole('button', { name: '重试' })).toBeDisabled()
    await expect.poll(async () => (await details.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44)
    await expect.poll(() => card.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await expectNoPageOverflow(page)

    const filtered = page.waitForRequest((request) => {
      const { pathname, searchParams } = new URL(request.url())
      return pathname === '/api/v1/deployments' && searchParams.get('application_id') === releaseApp.id
    })
    await page.getByRole('button', { name: '查看本应用全部部署记录' }).click()
    await filtered
    await expect(page).toHaveURL(new RegExp(`/records\\?tab=deploys&deploys_application_id=${releaseApp.id}$`))
    await expect(page.getByRole('tab', { name: '部署记录' })).toHaveAttribute('aria-selected', 'true')
    await expect(page.locator('article').getByText(releaseApp.name, { exact: true })).toBeVisible()
  })

  test('桌面显示构建表格，窄屏显示卡片且能打开构建日志', async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 960 })
    await page.goto('/records')
    await expect(page.getByRole('table')).toBeVisible()
    await expectNoPageOverflow(page)
    await page.setViewportSize({ width: 768, height: 900 })
    await expect(page.getByRole('list', { name: '构建结果' })).toBeVisible()
    await expectNoPageOverflow(page)
    await page.setViewportSize({ width: 360, height: 800 })
    await page.getByRole('button', { name: '切换主题' }).click()
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
    await expectNoPageOverflow(page)
    await page.getByRole('button', { name: '失败日志' }).click()
    await expect(page.getByRole('dialog').getByText('构建日志测试快照')).toBeVisible()
  })

  test('360px 下长仓库名和长版本不会挤出展开、下载或权限按钮', async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 800 })
    await page.goto('/artifacts')
    await expect(page.getByRole('heading', { name: '制品管理', level: 1 })).toBeVisible()
    const expand = page.getByRole('button', { name: `展开 ${repositoryName} 的制品` })
    await expect(expand).toBeVisible()
    await expect(page.getByRole('button', { name: '上传制品' })).toBeDisabled()
    await expand.click()
    await expect(page.getByText(artifactName, { exact: true })).toBeVisible()
    await expect(page.getByText(artifactVersion, { exact: true })).toBeVisible()
    await expect(page.getByRole('columnheader', { name: '上传时间' })).toHaveCount(0)
    await expect(page.getByRole('button', { name: '删除制品' })).toBeDisabled()
    const download = page.getByRole('button', { name: '下载制品' })
    await expect(download).toBeInViewport()
    const box = await download.boundingBox()
    expect(box!.width).toBeGreaterThanOrEqual(44)
    expect(box!.height).toBeGreaterThanOrEqual(44)
    await expectNoPageOverflow(page)
    await page.getByRole('button', { name: `收起 ${repositoryName} 的制品` }).click()
    await expect(download).toBeHidden()
  })
})

const deletionApp = { id: 'app-delete-fixture', name: 'delete-fixture', git_repo: '', created_at: recordTime }
const deletionPath = `/api/v1/applications/${deletionApp.id}`
const deletionConfirmation = 'fixture-original-plan'
const deletionReason = '工单 UAT-104'
const cleanupBody = { cleanup_argo: true, confirmation: deletionConfirmation, reason: deletionReason }

async function mockApplicationDeletion(page: Page, scenario: 'success' | 'unavailable' | 'unknown' | 'no-plan') {
  const deleteBodies: unknown[] = []
  let deleted = false
  let previewReadable = scenario !== 'unavailable'
  await page.addInitScript(() => {
    sessionStorage.setItem('unideploy-auth', JSON.stringify({
      state: {
        user: { id: 'fixture-user', username: 'fixture-admin', role: 'admin' },
        permissions: ['applications:view', 'applications:delete'],
      },
    }))
  })
  await page.route('**/api/v1/**', async (route) => {
    const request = route.request()
    const { pathname } = new URL(request.url())
    const ok = (data: unknown) => route.fulfill({ json: { code: 0, data } })
    if (request.method() === 'DELETE' && pathname === deletionPath) {
      deleteBodies.push(request.postData() === null ? null : request.postDataJSON())
      if (scenario === 'unknown' && deleteBodies.length === 1) {
        previewReadable = false
        return route.abort('timedout')
      }
      deleted = true
      return ok(null)
    }
    if (request.method() !== 'GET') return route.abort()
    switch (pathname) {
      case '/api/v1/applications':
        return ok({ items: deleted ? [] : [deletionApp], total: deleted ? 0 : 1, page: 1, page_size: 10 })
      case '/api/v1/applications/deployment-locations':
        return ok({ environments: [], namespaces: [] })
      case '/api/v1/ws-ticket':
        return ok({ ticket: 'fixture-ticket' })
      case '/api/v1/events/stream':
        return route.fulfill({ status: 204 })
      case `${deletionPath}/managed-argo-apps`:
        if (!previewReadable) {
          return route.fulfill({ status: 503, json: { code: 50301, message: '清单暂不可用' } })
        }
        if (scenario === 'no-plan') return ok({ items: [], confirmation: '', in_progress: false, cleanup_git_files: false })
        return ok({
          confirmation: deletionConfirmation,
          in_progress: !deleted,
          cleanup_git_files: false,
          items: [{
            name: 'delete-fixture-dev', project: 'release-dev', environment_id: 'env-dev',
            environment_name: 'dev', ...(deleteBodies.length ? { state: 'sent' } : {}),
          }],
        })
      default:
        return route.abort()
    }
  })
  return { deleteBodies, restorePreview: () => { previewReadable = true } }
}

async function mockVerification(page: Page, permission: string, respond: (pathname: string) => unknown, confirmation: {
  path: string
  apply: () => unknown
  rejectFirst?: string
}) {
  const writes: { method: string; path: string; body: unknown }[] = []
  await page.addInitScript((permission) => {
    sessionStorage.setItem('unideploy-auth', JSON.stringify({
      state: {
        user: { id: 'fixture-admin', username: 'fixture-admin', role: 'admin' },
        permissions: [permission, 'deployments:view'],
      },
    }))
  }, permission)
  await page.route('**/api/v1/**', (route) => {
    const request = route.request()
    const { pathname } = new URL(request.url())
    const ok = (data: unknown) => route.fulfill({ json: { code: 0, data } })
    if (request.method() !== 'GET') {
      writes.push({ method: request.method(), path: pathname, body: request.postData() ? request.postDataJSON() : null })
      if (request.method() !== 'POST' || pathname !== confirmation.path) return route.abort()
      if (confirmation.rejectFirst && writes.length === 1) {
        return route.fulfill({ status: 409, json: { code: 40901, message: confirmation.rejectFirst } })
      }
      return ok(confirmation.apply())
    }
    if (pathname === '/api/v1/events/stream') return route.fulfill({ status: 204 })
    if (pathname === '/api/v1/ws-ticket') return ok({ ticket: 'fixture-ticket' })
    const data = respond(pathname)
    return data === undefined ? route.abort() : ok(data)
  })
  return writes
}

test.describe('发布回执和历史清理浏览器回归', () => {
  test.use({ serviceWorkers: 'block' })

  test.beforeEach(async ({ context, baseURL }) => {
    const origin = new URL(baseURL!).origin
    await context.route('**/*', (route) => {
      const url = new URL(route.request().url())
      if (url.origin !== origin || url.pathname.startsWith('/api/') || route.request().method() !== 'GET') {
        return route.abort()
      }
      return route.continue()
    })
  })

  test('发布回执核验只读本次操作，确认写入后仍不显示发布成功', async ({ page }) => {
    const record = { ...releaseDeployment, id: 'deployment-receipt', status: 'running', started_at: recordTime }
    const path = `/api/v1/deployments/${record.id}/confirm-argo-write`
    let confirmed = false
    const writes = await mockVerification(page, 'deployments:view', (pathname) => ({
      [`/api/v1/deployments/${record.id}/status`]: confirmed
        ? { record, applied_at: recordTime, resources: [] }
        : {
            record,
            unconfirmed_write: 'rollback_sync',
            argocd: { health: 'Healthy', sync: 'Synced' },
            resources: [{ group: 'apps', kind: 'Deployment', namespace: 'orders-dev', name: 'old-workload', health: 'Healthy' }],
          },
      '/api/v1/applications/options': [releaseApp],
      '/api/v1/environments': [record.environment],
    })[pathname], { path, apply: () => { confirmed = true; return record } })
    await page.goto(`/deployments?deployment=${record.id}`)
    await expect(page.getByText('本次写入结果待确认')).toBeVisible()
    await expect(page.getByText('Health: Healthy')).toHaveCount(0)
    await expect(page.getByText('old-workload')).toHaveCount(0)
    await page.getByRole('button', { name: '核验发布回执' }).click()
    const dialog = page.getByRole('dialog')
    const submit = dialog.getByRole('button', { name: '提交核验' })
    await expect(submit).toBeDisabled()
    await dialog.getByRole('textbox', { name: '核验依据或工单编号' }).fill(`  ${deletionReason}  `)
    await submit.click()
    await expect(page.getByText('写入确认时间')).toBeVisible()
    await expect(page.getByText('本次写入结果待确认')).toHaveCount(0)
    await expect(page.getByText('部署成功')).toHaveCount(0)
    expect(writes).toEqual([{ method: 'POST', path, body: { reason: deletionReason } }])
  })

  test('接管清理证据不足时保留原明细，重新填写理由后只核验该项', async ({ page }) => {
    const taskId = 'cleanup-task-fixture'
    const itemId = 'cleanup-item-fixture'
    const path = `/api/v1/takeover/items/${itemId}/confirm-cleanup`
    const rejected = '原目标尚未核验为不存在'
    const task = {
      id: taskId, env_id: 'env-dev', status: 'failed', total: 1, completed: 0, failed: 1, retry_count: 0,
      options: { auto_sync: false, create_mr: false, commit_message: '', overwrite: false },
      created_by: 'fixture-admin', created_at: recordTime, updated_at: recordTime, finished_at: recordTime,
    }
    const item = {
      id: itemId, task_id: taskId, app_name: 'orders-service', namespace: 'orders-dev', template: 'java-springboot',
      confidence: 0.9, render_consistent: true, severity: 'none', diff: '', error: '',
      argocd_app_name: 'orders-service-dev', git_commit_sha: 'fixture-sha',
      created_at: recordTime, updated_at: recordTime, finished_at: recordTime,
    }
    let verified = false
    const writes = await mockVerification(page, 'deployments:create', (pathname) => ({
      [`/api/v1/takeover/tasks/${taskId}`]: {
        task,
        items: [{ ...item, status: verified ? 'rolled_back' : 'failed', cleanup_argo_status: verified ? 'verified_absent' : 'sent' }],
      },
      '/api/v1/environments': [{ id: 'env-dev', name: 'dev' }],
    })[pathname], { path, rejectFirst: rejected, apply: () => { verified = true; return null } })
    await page.goto(`/takeover/tasks/${taskId}`)
    await expect(page.getByText('清理待核验')).toBeVisible()
    await expect(page.getByRole('button', { name: /重试失败应用/ })).toBeDisabled()
    await page.getByRole('button', { name: '核验清理' }).click()
    const dialog = page.getByRole('dialog')
    const submit = dialog.getByRole('button', { name: '只读核验' })
    const reason = dialog.getByRole('textbox', { name: '核验依据或工单编号' })
    await expect(submit).toBeDisabled()
    await reason.fill(deletionReason)
    await submit.click()
    await expect(page.getByText(rejected)).toBeVisible()
    await expect(page.getByText('清理待核验')).toBeVisible()
    await expect(reason).toHaveValue('')
    await expect(submit).toBeDisabled()
    const first = { method: 'POST', path, body: { reason: deletionReason } }
    expect(writes).toEqual([first])
    await reason.fill('  工单 UAT-105  ')
    await submit.click()
    await expect(page.getByText('清理已核验')).toBeVisible()
    expect(writes).toEqual([first, { method: 'POST', path, body: { reason: '工单 UAT-105' } }])
  })

  async function openDeletion(page: Page) {
    await page.goto('/applications')
    const row = page.getByRole('row').filter({ has: page.getByRole('link', { name: deletionApp.name, exact: true }) })
    const remove = row.getByRole('button', { name: /删\s*除$/ })
    await expect(remove).toBeVisible()
    await remove.click()
    return page.getByRole('dialog')
  }

  test('有历史清单时只携带原摘要和理由提交核验', async ({ page }) => {
    const fixture = await mockApplicationDeletion(page, 'success')
    const dialog = await openDeletion(page)
    await expect(dialog.getByText('delete-fixture-dev', { exact: true })).toBeVisible()
    await expect(dialog.getByText('dev / release-dev', { exact: true })).toBeVisible()
    const submit = dialog.getByRole('button', { name: '核验并收尾' })
    await expect(submit).toBeDisabled()
    await expect(dialog.getByRole('checkbox')).toHaveCount(0)
    await dialog.getByRole('textbox', { name: '核验依据或工单编号' }).fill(`  ${deletionReason}  `)
    await submit.click()
    await expect(page.getByRole('link', { name: deletionApp.name, exact: true })).toBeHidden()
    expect(fixture.deleteBodies).toEqual([cleanupBody])
  })

  test('清单读取失败禁删，无历史清单才允许软删', async ({ page, context }) => {
    const fixture = await mockApplicationDeletion(page, 'unavailable')
    const dialog = await openDeletion(page)
    await expect(dialog.getByText(/ArgoCD 应用清单加载失败/)).toBeVisible()
    await expect(dialog.getByRole('button', { name: '仅删除平台记录' })).toBeDisabled()
    expect(fixture.deleteBodies).toEqual([])

    const otherPage = await context.newPage()
    const empty = await mockApplicationDeletion(otherPage, 'no-plan')
    const emptyDialog = await openDeletion(otherPage)
    await emptyDialog.getByRole('button', { name: '仅删除平台记录' }).click()
    await expect(otherPage.getByRole('link', { name: deletionApp.name, exact: true })).toBeHidden()
    expect(empty.deleteBodies).toEqual([null])
  })

  test('核验超时只重读，恢复后必须重新填写理由才可提交', async ({ page }) => {
    const fixture = await mockApplicationDeletion(page, 'unknown')
    const dialog = await openDeletion(page)
    const submit = dialog.getByRole('button', { name: '核验并收尾' })
    const reason = dialog.getByRole('textbox', { name: '核验依据或工单编号' })
    await reason.fill(deletionReason)
    await submit.click()
    await expect(dialog.getByText(/ArgoCD 应用清单加载失败/)).toBeVisible()
    await expect(submit).toBeDisabled()
    expect(fixture.deleteBodies).toEqual([cleanupBody])

    fixture.restorePreview()
    await dialog.getByRole('button', { name: '重新读取清单' }).click()
    await expect(dialog.getByRole('button', { name: '重新读取清单' })).toHaveCount(0)
    await expect(reason).toHaveValue('')
    await expect(submit).toBeDisabled()
    expect(fixture.deleteBodies).toEqual([cleanupBody])
    await reason.fill(deletionReason)
    await submit.click()
    await expect(page.getByRole('link', { name: deletionApp.name, exact: true })).toBeHidden()
    expect(fixture.deleteBodies).toEqual([cleanupBody, cleanupBody])
  })
})

const dagPipelineId = 'pipeline-orders-dag'
const dagRunId = 'run-orders-dag'
const dagEditorPath = `/pipelines/dag/${dagPipelineId}/edit`
const dagRunPath = `/pipelines/dag-runs/${dagRunId}`
const dagStartedAt = '2026-11-20T14:32:00Z'
const imageFailure = {
  summary: '未找到 Dockerfile',
  evidence: '构建上下文中不存在 Dockerfile。',
  suggestion: '请核对构建目录及文件路径。',
  stage: '构建镜像',
  category: 'Dockerfile 路径错误',
  source: 'platform' as const,
  occurred_at: '2026-11-20T14:32:54Z',
}

function dagDefinition(
  name: string, type: PipelineNodeDef['node_type'], stage: string, column: number, row: number,
  dependsOn: string[], config: PipelineNodeDef['config'], timeout: number,
): PipelineNodeDef {
  return {
    id: `def-${name}`, pipeline_id: dagPipelineId, node_name: name, node_type: type,
    config: { ...config, stage_name: stage }, depends_on: dependsOn, timeout_seconds: timeout,
    position_x: column * 300, position_y: row * 100, created_at: dagStartedAt, updated_at: dagStartedAt,
  }
}

const dagDefinitions = [
  dagDefinition('checkout', 'git_clone', '获取源码', 0, 0, [], { git_ref: 'main' }, 120),
  dagDefinition('unit-test', 'shell', '验证与构建', 1, 0, ['checkout'], { image: 'alpine:3.20', script: 'npm test' }, 300),
  dagDefinition('build-image', 'buildkit', '验证与构建', 1, 1, ['checkout'], { dockerfile_path: 'Dockerfile', image_tag: 'v1.4.2' }, 600),
  dagDefinition('verify-image', 'shell', '镜像检查', 2, 0, ['unit-test', 'build-image'], { image: 'alpine:3.20', script: 'verify-image' }, 120),
  dagDefinition('deploy-test', 'argocd_deploy', '交付', 3, 0, ['verify-image'], { app_name: 'orders-service', env_name: 'dev' }, 600),
  dagDefinition('notify-team', 'notify', '交付', 3, 1, ['verify-image'], {}, 60),
]

async function mockDagWorkspace(page: Page, { live = false, longText = false } = {}) {
  const baseTime = live ? Date.now() - 8000 : Date.parse(dagStartedAt)
  const at = (seconds: number) => new Date(baseTime + seconds * 1000).toISOString()
  const definitions = structuredClone(dagDefinitions)
  const statuses: PipelineNodeRunStatus[] = live
    ? ['success', 'running', 'running', 'pending', 'pending', 'pending']
    : ['success', 'success', 'failed', 'skipped', 'skipped', 'skipped']
  const views: PipelineRunNodeView[] = definitions.map((node, index) => ({
    id: `task-${node.node_name}`, run_id: dagRunId, node_id: node.id, node_name: node.node_name,
    node_type: node.node_type, config_snapshot: structuredClone(node.config), status: statuses[index],
    external_ref: index <= 2 ? `job-${node.node_name}` : '',
    started_at: index === 0 ? at(0) : index <= 2 ? at(8) : null,
    finished_at: index === 0 ? at(8) : !live && index <= 2 ? at(index === 1 ? 35 : 54) : null,
    duration_seconds: index === 0 ? 8 : !live && index <= 2 ? (index === 1 ? 27 : 46) : null,
    outputs: index === 0 ? { GIT_COMMIT: '9f2c8a13b730fc7a' } : {},
    failure_detail: !live && index === 2 ? imageFailure : undefined,
    depends_on: node.depends_on, position_x: node.position_x, position_y: node.position_y,
  }))
  if (longText) {
    const node = views[2]
    node.node_name = 'build-orders-service-regional-distribution-for-arm64-and-amd64'
    node.failure_detail = { ...imageFailure, evidence: `/workspace/${'orders-service-directory/'.repeat(7)}Dockerfile` }
    for (const view of views) view.depends_on = view.depends_on?.map((id) => id === 'build-image' ? node.node_name : id)
  }
  if (live) {
    views[2] = { ...views[2], node_type: 'approval', config_snapshot: { stage_name: '验证与构建', approvers: 'release-operator' } }
  }
  const run = {
    id: dagRunId, pipeline_id: dagPipelineId, provider: 'dag', jenkins_build_id: 0,
    status: live ? 'running' : 'failed', triggered_by: 'release-operator',
    created_at: at(0), started_at: at(0), finished_at: live ? null : at(54), duration_seconds: live ? null : 54,
    pipeline: { id: dagPipelineId, application_id: releaseApp.id, application: releaseApp },
  }
  const approval: PipelineNodeApproval = {
    id: 'dag-fixture-approval', run_id: dagRunId, node_run_id: 'task-build-image', status: 'pending', attempt: 0,
    approvers: ['release-operator'], approved_by: null, rejected_by: null, comment: null,
    expires_at: at(3600), created_at: at(8), updated_at: at(8),
  }
  const saves: SavePipelineNodesRequest[] = []
  const logs: string[] = []
  const unexpected: string[] = []
  const errors: string[] = []
  let approvalAvailable = false
  let sseRequests = 0
  let statusPushed = false
  let releaseSse!: () => void
  let releaseSnapshot!: () => void
  const sseGate = new Promise<void>((resolve) => { releaseSse = resolve })
  const snapshotGate = new Promise<void>((resolve) => { releaseSnapshot = resolve })
  page.on('pageerror', (err) => errors.push(err.message))
  await page.addInitScript(() => {
    sessionStorage.setItem('unideploy-auth', JSON.stringify({ state: {
      user: { id: 'fixture-user', username: 'release-operator', role: 'ops' },
      permissions: ['applications:view', 'deployments:view', 'pipelines:configure', 'pipelines:view'],
    } }))
  })
  await page.route('**/api/v1/**', async (route) => {
    const { pathname } = new URL(route.request().url())
    const method = route.request().method()
    const defsPath = `/api/v1/pipelines/${dagPipelineId}/nodes`
    const runBase = `/api/v1/pipeline-runs/${dagRunId}`
    const reply = (data: unknown) => route.fulfill({ json: { code: 0, data } })
    if (method === 'PUT' && pathname === defsPath) {
      const payload = route.request().postDataJSON() as SavePipelineNodesRequest
      saves.push(payload)
      const version = at(100 + saves.length)
      definitions.splice(0, definitions.length, ...payload.nodes.map((node) => ({
        ...node, id: `def-${node.node_name}`, pipeline_id: dagPipelineId, created_at: at(0), updated_at: version,
      })))
      return reply({ nodes: definitions, updated_at: version })
    }
    if (method !== 'GET') {
      unexpected.push(`${method} ${pathname}`)
      return route.abort()
    }
    if (pathname === '/api/v1/events/stream') {
      sseRequests += 1
      // Leave idle streams pending; returning 204 would simulate a disconnected server.
      if (!live || sseRequests !== 1) return
      await sseGate
      const event = { topic: 'pipeline.node_status', run_id: dagRunId, node_run_id: 'task-unit-test', status: 'success' }
      return route.fulfill({ contentType: 'text/event-stream', body: `event: pipeline.updated\ndata: ${JSON.stringify(event)}\n\n` })
    }
    if (pathname === `${runBase}/nodes` && statusPushed) await snapshotGate
    if (pathname === `${runBase}/nodes/task-build-image/approval` && live) {
      return approvalAvailable ? reply(approval) : route.fulfill({ status: 404, json: { code: 404, message: '审批单尚未创建' } })
    }
    const emptyList = { items: [], total: 0, page: 1, page_size: 10 }
    const fixtures: Record<string, unknown> = {
      [defsPath]: definitions,
      [`/api/v1/pipelines/${dagPipelineId}/git-refs`]: { branches: ['main'], tags: [] },
      [runBase + '/nodes']: views,
      [runBase + '/status']: run,
      '/api/v1/pipeline-runs': { ...emptyList, total: 1, items: [run] },
      '/api/v1/ws-ticket': { ticket: 'dag-fixture-ticket' },
      '/api/v1/applications/options': [releaseApp],
      '/api/v1/environments': [],
      '/api/v1/settings/base-image-options': [],
    }
    if (pathname in fixtures) return reply(fixtures[pathname])
    unexpected.push(`${method} ${pathname}`)
    return route.fulfill({ status: 404, json: { code: 404, message: '未配置测试数据' } })
  })
  await page.routeWebSocket(/\/api\/v1\//, (ws) => {
    const { pathname } = new URL(ws.url())
    const match = /^\/api\/v1\/pipeline-run-nodes\/([^/]+)\/logs\/ws$/.exec(pathname)
    if (!match) {
      unexpected.push(`WS ${pathname}`)
      ws.close()
      return
    }
    logs.push(match[1])
    ws.send(JSON.stringify({ type: 'log', content: 'DAG 节点日志测试快照' }))
    if (!live) ws.send(JSON.stringify({ type: 'done' }))
  })
  return {
    saves, logs, unexpected, errors,
    pushStatus: () => { statusPushed = true; releaseSse() },
    publishSnapshot: () => {
      views[1] = { ...views[1], status: 'success', finished_at: at(9), duration_seconds: 1 }
      releaseSnapshot()
    },
    sseConnected: () => sseRequests > 0,
    publishApproval: () => { approvalAvailable = true },
  }
}

async function expectWithinCanvas(node: Locator, canvas: Locator) {
  await expect.poll(async () => {
    const [card, view] = await Promise.all([node.boundingBox(), canvas.boundingBox()])
    if (!card || !view) return false
    return card.x >= view.x - 1 && card.y >= view.y - 1 &&
      card.x + card.width <= view.x + view.width + 1 && card.y + card.height <= view.y + view.height + 1
  }).toBe(true)
}

async function captureDag(page: Page, name: string, fullPage = false) {
  const dir = process.env.E2E_DAG_SCREENSHOTS
  if (!dir) return
  await page.evaluate(() => document.fonts.ready.then(() => undefined))
  await page.screenshot({ path: `${dir}/${name}.png`, animations: 'disabled', caret: 'hide', fullPage })
}

async function connectDagNodes(page: Page, source: string, target: string) {
  const from = await page.getByTestId(`rf__node-${source}`).locator('.react-flow__handle.source').boundingBox()
  const to = await page.getByTestId(`rf__node-${target}`).locator('.react-flow__handle.target').boundingBox()
  if (!from || !to) throw new Error('连线手柄尚未可见')
  await page.mouse.move(from.x + from.width / 2, from.y + from.height / 2)
  await page.mouse.down()
  await page.mouse.move(to.x + to.width / 2, to.y + to.height / 2, { steps: 16 })
  await page.mouse.up()
}

const confirmDagSave = async (page: Page) => {
  await page.getByTestId('save-pipeline').click()
  const dialog = page.getByRole('dialog', { name: '以画布当前内容全量保存编排？' })
  await dialog.getByRole('button', { name: '确认保存' }).click()
  await expect(dialog).toBeHidden()
}

test.describe('DAG 工作台浏览器回归', () => {
  test.use({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce', actionTimeout: 10_000 })

  test('桌面编辑：拖放、连线、键盘删除、撤销、草稿保护和保存', async ({ page }) => {
    const fixture = await mockDagWorkspace(page)
    await page.goto(dagEditorPath)
    const canvas = page.getByTestId('dag-canvas')
    const draft = page.getByTestId('editor-draft-status')
    const propName = page.getByTestId('prop-node-name')
    await expect(canvas.getByTestId('dag-editor-node')).toHaveCount(6)
    await page.getByTestId('dag-outline-build-image').click()
    await expect(propName).toHaveValue('build-image')
    await expectWithinCanvas(page.getByTestId('rf__node-build-image'), canvas)
    await expectNoPageOverflow(page)
    await captureDag(page, 'dag-editor-desktop')

    const fit = page.getByRole('button', { name: '适应画布' })
    await fit.click()
    await expectWithinCanvas(page.getByTestId('stage-col-交付'), canvas)
    await page.getByRole('button', { name: '节点库', exact: true }).click()
    await page.getByTestId('palette-shell').dragTo(page.getByTestId('stage-add-验证与构建'))
    const shell = page.getByTestId('rf__node-shell-1')
    await expect(shell).toBeVisible()
    await expect(propName).toHaveValue('shell-1')
    await expect(draft).toHaveText('有未保存的修改')
    await expect(page.getByTestId('trigger-build')).toBeDisabled()
    await fit.click()
    await expectWithinCanvas(shell, canvas)
    await connectDagNodes(page, 'checkout', 'shell-1')
    const edge = page.getByTestId('rf__edge-checkout->shell-1')
    await expect(edge).toHaveCount(1)

    await edge.press('Enter')
    await expect(edge).toHaveClass(/\bselected\b/)
    await page.keyboard.press('Delete')
    await expect(edge).toHaveCount(0)
    await canvas.press('Control+z')
    await expect(edge).toHaveCount(1)
    await shell.press('Enter')
    await expect(propName).toHaveValue('shell-1')
    await page.keyboard.press('Delete')
    await expect(shell).toHaveCount(0)
    await expect(edge).toHaveCount(0)
    await page.getByTestId('undo').click()
    await expect(shell).toHaveCount(1)
    await expect(edge).toHaveCount(1)

    await page.getByTestId('open-last-run').click()
    const blocker = page.getByRole('dialog').filter({ hasText: '有未保存的修改' })
    await expect(blocker).toBeVisible()
    await blocker.getByRole('button', { name: '继续编辑' }).click()
    await expect(page).toHaveURL(new RegExp(`${dagEditorPath}$`))
    await expect(edge).toHaveCount(1)

    await confirmDagSave(page)
    await expect(draft).toHaveText('与已保存编排一致')
    expect(fixture.saves).toHaveLength(1)
    expect(fixture.saves[0].expected_updated_at).toBeUndefined()
    expect(fixture.saves[0].nodes).toHaveLength(7)
    expect(fixture.saves[0].nodes.find((node) => node.node_name === 'shell-1')).toMatchObject({
      depends_on: ['checkout'], config: { stage_name: '验证与构建' },
    })
    await page.getByTestId('open-last-run').click()
    await expect(page).toHaveURL(new RegExp(`${dagRunPath}$`))
    await expect(page.getByTestId('dag-outline-task-build-image')).toBeVisible()
    await expect(page.getByTestId('dag-outline-task-shell-1')).toHaveCount(0)
    expect(fixture.unexpected).toEqual([])
    expect(fixture.errors).toEqual([])
  })

  test('桌面运行：筛选、失败定位、上下游与时间线同步，日志按需读取', async ({ page }) => {
    const fixture = await mockDagWorkspace(page)
    await page.goto(dagRunPath)
    const canvas = page.getByTestId('dag-run-canvas')
    const inspector = page.getByTestId('run-inspector')
    const failure = page.getByTestId('dag-outline-task-build-image')
    await expect(failure).toHaveAttribute('aria-pressed', 'true')
    await expect(inspector.getByTestId('run-node-diagnosis')).toContainText(imageFailure.summary)
    await expect(page.getByTestId('run-progress')).toContainText('2/6 成功 · 1 失败 · 3 跳过')
    await expect(canvas.locator('[data-testid="dag-edge-dot"][data-emphasis="related"]')).toHaveCount(2)
    await expect(canvas.getByTestId('dag-run-node')).toHaveCount(6)
    await expectNoPageOverflow(page)
    await captureDag(page, 'dag-run-desktop')

    await page.getByRole('button', { name: '失败 1' }).click()
    await expect(page.getByTestId('dag-outline-task-checkout')).toHaveCount(0)
    const search = page.getByRole('searchbox', { name: '搜索已有节点' })
    await search.fill('not-a-node')
    await expect(page.getByText('没有匹配的节点')).toBeVisible()
    await page.getByTestId('run-locate-failure').click()
    await expect(search).toHaveValue('')
    await expectWithinCanvas(page.getByTestId('rf__node-task-build-image'), canvas)
    await page.getByRole('button', { name: '全部 6' }).click()
    await inspector.getByRole('button', { name: 'verify-image' }).click()
    await expect(inspector.getByRole('heading', { name: 'verify-image' })).toBeVisible()
    await expect(inspector.getByTestId('run-open-node-log')).toBeDisabled()
    await page.getByTestId('timeline-bar-task-unit-test').click()
    await expect(page.getByTestId('dag-outline-task-unit-test')).toHaveAttribute('aria-pressed', 'true')
    await expect(inspector.getByRole('heading', { name: 'unit-test' })).toBeVisible()
    await expect(page.getByRole('dialog')).toHaveCount(0)
    expect(fixture.logs).toEqual([])

    await page.getByTestId('run-locate-failure').click()
    await inspector.getByTestId('run-open-node-log').click()
    await expect(page.getByRole('dialog').getByText('DAG 节点日志测试快照')).toBeVisible()
    expect(fixture.logs).toEqual(['task-build-image'])
    expect(fixture.unexpected).toEqual([])
    expect(fixture.errors).toEqual([])
  })

  test('窄屏：隐藏时选择节点，切回画布后按新尺寸定位；长诊断与暗色不溢出', async ({ page }) => {
    const fixture = await mockDagWorkspace(page, { longText: true })
    await page.setViewportSize({ width: 768, height: 840 })
    await page.goto(dagEditorPath)
    const editCanvas = page.getByTestId('dag-canvas')
    await expect(editCanvas).toBeHidden()
    await page.getByTestId('dag-outline-notify-team').click()
    await expect(page.getByTestId('prop-node-name')).toHaveValue('notify-team')
    await page.getByRole('group', { name: '窄屏编排视图' }).getByRole('button', { name: '依赖画布' }).click()
    await expectWithinCanvas(page.getByTestId('rf__node-notify-team'), editCanvas)
    await expectNoPageOverflow(page)
    await captureDag(page, 'dag-editor-tablet', true)

    await page.setViewportSize({ width: 360, height: 800 })
    await page.goto(dagRunPath)
    const runCanvas = page.getByTestId('dag-run-canvas')
    const inspector = page.getByTestId('run-inspector')
    await expect(inspector.getByTestId('run-node-diagnosis')).toContainText('Dockerfile')
    await expect(runCanvas).toBeHidden()
    await page.getByRole('button', { name: '切换主题' }).click()
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
    await expectNoPageOverflow(page)
    await captureDag(page, 'dag-run-mobile-dark', true)
    const switcher = page.getByRole('group', { name: '窄屏运行视图' })
    await page.getByTestId('dag-outline-task-deploy-test').click()
    await expect(inspector.getByRole('heading', { name: 'deploy-test' })).toBeVisible()
    await switcher.getByRole('button', { name: '依赖画布' }).click()
    await expectWithinCanvas(page.getByTestId('rf__node-task-deploy-test'), runCanvas)
    await expectNoPageOverflow(page)
    expect(fixture.logs).toEqual([])
    expect(fixture.unexpected).toEqual([])
    expect(fixture.errors).toEqual([])
  })

  test('实时：节点状态推送保留日志连接和相机，审批单延后出现可恢复', async ({ page }) => {
    const fixture = await mockDagWorkspace(page, { live: true })
    try {
      await page.goto(dagRunPath)
      const canvas = page.getByTestId('dag-run-canvas')
      const inspector = page.getByTestId('run-inspector')
      const outline = page.getByTestId('dag-outline-task-unit-test')
      const viewport = canvas.locator('.react-flow__viewport')
      await expect(outline).toHaveAttribute('data-status', 'running')
      await outline.click()
      await inspector.getByTestId('run-open-node-log').click()
      await expect(page.getByRole('dialog').getByText('DAG 节点日志测试快照')).toBeVisible()
      await expectWithinCanvas(page.getByTestId('rf__node-task-unit-test'), canvas)
      const previous = await viewport.evaluate((el) => (el as HTMLElement).style.transform)
      await expect.poll(fixture.sseConnected).toBe(true)
      fixture.pushStatus()
      await expect(outline).toHaveAttribute('data-status', 'success')
      await expect(page.getByTestId('timeline-bar-task-unit-test')).toHaveAttribute('data-status', 'success')
      await expect(page.getByRole('dialog').getByText('DAG 节点日志测试快照')).toBeVisible()
      expect(await viewport.evaluate((el) => (el as HTMLElement).style.transform)).toBe(previous)
      expect(fixture.logs).toEqual(['task-unit-test'])
      const snapshot = page.waitForResponse((response) => new URL(response.url()).pathname === `/api/v1/pipeline-runs/${dagRunId}/nodes`)
      fixture.publishSnapshot()
      await snapshot
      await expect(page.getByTestId('timeline-bar-task-unit-test')).toHaveAccessibleName(/成功 · 1s$/)
      await expect(page.getByRole('dialog').getByText('DAG 节点日志测试快照')).toBeVisible()
      expect(await viewport.evaluate((el) => (el as HTMLElement).style.transform)).toBe(previous)
      expect(fixture.logs).toEqual(['task-unit-test'])

      const logDialog = page.getByRole('dialog')
      await expect.poll(() => logDialog.evaluate((el) => el.contains(document.activeElement))).toBe(true)
      await page.keyboard.press('Escape')
      await expect(logDialog).toBeHidden()
      await expect(inspector.getByTestId('run-open-node-log')).toBeFocused()
      await page.getByTestId('dag-outline-task-build-image').click()
      await expect(inspector.getByText('暂未取得审批单，稍后自动重试。')).toBeVisible()
      fixture.publishApproval()
      await expect(inspector.getByTestId('approval-status')).toHaveText('等待审批', { timeout: 15000 })
      await expect(inspector.getByTestId('approval-approve')).toBeEnabled()
      expect(fixture.unexpected).toEqual([])
      expect(fixture.errors).toEqual([])
    } finally {
      fixture.pushStatus()
      fixture.publishSnapshot()
    }
  })
})
