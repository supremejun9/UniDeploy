import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import TakeoverPage from './TakeoverPage'
import { listEnvironments } from '../../api/environments'
import { executeTakeover, listTakeoverTasks, scanTakeoverDeployments } from '../../api/takeover'
import { resourceStatus } from './workbench'
import { useAuthStore } from '../../stores/authStore'
import type { Environment } from '../../types/environment'
import type { ScannedDeployment } from '../../types/takeover'

vi.mock('../../api/environments', () => ({ listEnvironments: vi.fn() }))
vi.mock('../../api/takeover', () => ({
  executeTakeover: vi.fn(),
  listTakeoverTasks: vi.fn(),
  scanTakeoverDeployments: vi.fn(),
}))

const env: Environment = {
  id: 'env-1',
  name: 'kr-local',
  k8s_cluster_url: 'https://k8s.example.com',
  argocd_url: 'https://argocd.example.com',
  registry_url: 'registry.example.com',
  is_active: true,
  require_approval: false,
  default_approvers: [],
  is_production: false,
  rollback_require_approval: false,
  last_connection_status: 'healthy',
  last_connection_at: null,
  created_at: '2026-09-01T00:00:00Z',
  updated_at: '2026-09-01T00:00:00Z',
}

const rows: ScannedDeployment[] = [
  {
    name: 'office-bpm',
    namespace: 'kr-local',
    image: 'harbor.example.com/dist/office-bpm:1.0',
    replicas: 2,
    status: 'running',
    already_managed: false,
    owner_referenced: false,
    matched_template: 'java-springboot',
    confidence: 0.9,
  },
  {
    name: 'already-managed-app',
    namespace: 'kr-local',
    image: 'harbor.example.com/dist/managed:1.0',
    replicas: 1,
    status: 'running',
    already_managed: true,
    owner_referenced: false,
    matched_template: 'java-springboot',
    confidence: 0.9,
  },
  {
    name: 'owned-app',
    namespace: 'kr-local',
    image: 'harbor.example.com/dist/owned:1.0',
    replicas: 1,
    status: 'running',
    already_managed: false,
    owner_referenced: true,
    matched_template: 'generic',
    confidence: 0.6,
  },
]

function renderPage(initialPath = '/takeover') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initialPath]}>
        <Routes>
          <Route path="/takeover" element={<TakeoverPage />} />
          <Route path="/takeover/preview" element={<div>PREVIEW-ROUTE</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  localStorage.clear()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' })
  useAuthStore
    .getState()
    .setPermissions(['deployments:create', 'deployments:view', 'environments:view'])
  vi.mocked(listEnvironments).mockResolvedValue([env])
})

describe('接管页', () => {
  it('单一环境自动扫描，管理标记和控制器资源不可选', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    renderPage()

    // 表格出现且状态列正确
    expect(await screen.findByText('office-bpm')).toBeInTheDocument()
    expect(await screen.findByText('已有管理标记')).toBeInTheDocument()
    expect(screen.getByText('被管理')).toBeInTheDocument()
    // 可接管行有 2 个（office-bpm 与 already-managed-app 行中仅前者勾选可用）
    await waitFor(() => {
      const checkboxes = within(screen.getByRole('table')).getAllByRole('checkbox')
      // 第一项是表头全选框
      expect(checkboxes[0]).not.toBeDisabled()
      expect(checkboxes[1]).not.toBeDisabled() // office-bpm
      expect(checkboxes[2]).toBeDisabled() // already-managed-app（已纳管）
      expect(checkboxes[3]).toBeDisabled() // owned-app（被管理）
    })
  })

  it('扫描失败时显示错误信息', async () => {
    vi.mocked(scanTakeoverDeployments).mockRejectedValue(new Error('集群连接失败'))
    renderPage()
    // Alert 描述 + message.error toast 均透出本地 Error 消息
    const hints = await screen.findAllByText(/集群连接失败/)
    expect(hints.length).toBeGreaterThan(0)
  })

  it('勾选后点击预览原生清单跳转预览页', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    renderPage()

    await screen.findByText('office-bpm', {}, { timeout: 5000 })
    const previewBtn = screen.getByRole('button', { name: /预览原生清单/ })
    expect(previewBtn).toBeDisabled() // 未勾选时禁用

    const checkboxes = within(await screen.findByRole('table')).getAllByRole('checkbox')
    await userEvent.click(checkboxes[1]) // office-bpm
    expect(previewBtn).not.toBeDisabled()
    await userEvent.click(previewBtn)

    expect(await screen.findByText('PREVIEW-ROUTE')).toBeInTheDocument()
  })

  it('空环境展示空状态引导', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: [] })
    renderPage()
    expect(await screen.findByText(/当前环境没有可接管的 Deployment/)).toBeInTheDocument()
  })

  it('无 deployments:create 权限时动作按钮不可见', async () => {
    useAuthStore.getState().setPermissions(['deployments:view'])
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    renderPage()
    await screen.findByText('office-bpm')
    await waitFor(() => {
      expect(screen.queryByRole('button', { name: /预览原生清单/ })).toBeNull()
      expect(screen.queryByRole('button', { name: /批量接管/ })).toBeNull()
    })
  })

  it('勾选后批量接管弹出确认框', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: rows.slice(0, 1),
    })
    renderPage()

    const checkboxes = within(await screen.findByRole('table')).getAllByRole('checkbox')
    await userEvent.click(checkboxes[1])
    await userEvent.click(screen.getByRole('button', { name: /批量接管/ }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/确认接管（1 个应用）/)).toBeInTheDocument()
    expect(within(dialog).queryByRole('checkbox', { name: /自动同步/ })).not.toBeInTheDocument()
    expect(within(dialog).getByText(/不会自动同步/)).toBeInTheDocument()
  })
  it('恢复环境和搜索条件，并允许清除搜索', async () => {
    localStorage.setItem('takeover-workbench:v1:u1', JSON.stringify({ env: 'env-1', q: 'office' }))
    vi.mocked(listEnvironments).mockResolvedValue([env, { ...env, id: 'env-2', name: 'another' }])
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    renderPage()
    await screen.findByText('office-bpm')
    expect(scanTakeoverDeployments).toHaveBeenCalledWith('env-1')
    expect(screen.queryByText('owned-app')).not.toBeInTheDocument()
    await userEvent.clear(screen.getByRole('searchbox', { name: '搜索资源' }))
    expect(await screen.findByText('owned-app')).toBeInTheDocument()
  })

  it('刷新失败保留已有结果', async () => {
    vi.mocked(scanTakeoverDeployments)
      .mockResolvedValueOnce({ env_id: 'env-1', deployments: rows })
      .mockRejectedValue(new Error('offline'))
    renderPage()
    await screen.findByText('office-bpm')
    await userEvent.click(screen.getByRole('button', { name: /刷新扫描/ }))
    await screen.findByText('扫描失败')
    expect(screen.getByText('office-bpm')).toBeInTheDocument()
  })

  it('同名资源按命名空间区分，修改搜索保留已勾选资源且可一键清空', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: [rows[0], { ...rows[0], namespace: 'other' }],
    })
    renderPage()
    const table = within(await screen.findByRole('table'))
    await userEvent.click(table.getAllByRole('checkbox')[1])
    expect(table.getAllByRole('checkbox')[2]).not.toBeChecked()
    await userEvent.click(screen.getByRole('button', { name: /批量接管/ }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('kr-local/office-bpm')).toBeInTheDocument()
    await userEvent.click(within(dialog).getByRole('button', { name: /取.*消/ }))
    await userEvent.type(screen.getByRole('searchbox', { name: '搜索资源' }), 'other')
    // 跨筛选保留已勾选的 kr-local/office-bpm
    expect(screen.getByRole('button', { name: /批量接管/ })).not.toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: '清空选择' }))
    expect(screen.getByRole('button', { name: /批量接管/ })).toBeDisabled()
  })

  const platformRow: ScannedDeployment = {
    name: 'platform-app',
    namespace: 'kr-local',
    image: 'harbor.example.com/dist/p:1.0',
    replicas: 1,
    status: 'running',
    already_managed: false,
    owner_referenced: false,
    matched_template: 'generic',
    confidence: 0.7,
    platform_managed: true,
    platform_managed_env: 'prod',
    platform_binding_status: 'registered',
  }

  it('接管中的应用显示占用标签且不可选择', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: [platformRow] })
    renderPage()
    expect(await screen.findByText('本平台已接管')).toBeInTheDocument()
    const row = screen.getByText('platform-app').closest('tr')
    expect(row?.querySelector('input[type=checkbox]')).toBeDisabled()
    // Tooltip 悬停后提示纳管所在环境
    fireEvent.mouseEnter(screen.getByText('本平台已接管'))
    expect(await screen.findByText(/已被本平台纳管（环境 prod）/)).toBeInTheDocument()
  })

  it('已回滚的历史接管记录提示先删除应用且不可选择', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: [{ ...platformRow, name: 'rolled-app', platform_managed_env: undefined, platform_binding_status: 'rolled_back' }],
    })
    renderPage()
    expect(await screen.findByText('历史接管已回滚')).toBeInTheDocument()
    const row = screen.getByText('rolled-app').closest('tr')
    expect(row?.querySelector('input[type=checkbox]')).toBeDisabled()
    fireEvent.mouseEnter(screen.getByText('历史接管已回滚'))
    expect(await screen.findByText(/存在本环境历史接管记录（已回滚）/)).toBeInTheDocument()
  })

  it('被普通应用占用的名称提示处理同名应用且不可选择', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: [{ ...platformRow, name: 'plain-app', platform_managed_env: undefined, platform_binding_status: undefined }],
    })
    renderPage()
    expect(await screen.findByText('平台应用占用')).toBeInTheDocument()
    const row = screen.getByText('plain-app').closest('tr')
    expect(row?.querySelector('input[type=checkbox]')).toBeDisabled()
    fireEvent.mouseEnter(screen.getByText('平台应用占用'))
    expect(await screen.findByText(/已被本平台普通应用占用/)).toBeInTheDocument()
  })

  it('本环境已毕业的应用显示应用管理占用文案', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: [{ ...platformRow, name: 'managed-app', platform_binding_status: undefined }],
    })
    renderPage()
    expect(await screen.findByText('平台应用占用')).toBeInTheDocument()
    fireEvent.mouseEnter(screen.getByText('平台应用占用'))
    expect(await screen.findByText(/已被本平台应用管理（环境 prod）/)).toBeInTheDocument()
  })

  it('他环境接管中的应用显示暂锁标签且不可选择', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: [{ ...platformRow, name: 'locked-app', platform_cross_env_locked: true }],
    })
    renderPage()
    expect(await screen.findByText('他环境已接管')).toBeInTheDocument()
    const row = screen.getByText('locked-app').closest('tr')
    expect(row?.querySelector('input[type=checkbox]')).toBeDisabled()
    fireEvent.mouseEnter(screen.getByText('他环境已接管'))
    expect(
      await screen.findByText(/已在其他环境导入（环境 prod），请先处理或删除应用释放应用名后再导入本环境/),
    ).toBeInTheDocument()
  })

  it('他环境已纳管的同名应用可跨环境挂靠且可选择', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: [{
        ...platformRow,
        name: 'graduated-app',
        platform_managed: false,
        platform_binding_status: undefined,
        platform_cross_env_available: true,
      }],
    })
    renderPage()
    expect(await screen.findByText('可跨环境挂靠')).toBeInTheDocument()
    const row = screen.getByText('graduated-app').closest('tr')
    expect(row?.querySelector('input[type=checkbox]')).not.toBeDisabled()
    fireEvent.mouseEnter(screen.getByText('可跨环境挂靠'))
    expect(
      await screen.findByText(/同名应用已在环境 prod 纳管，本次导入将挂靠该应用为新增环境/),
    ).toBeInTheDocument()
  })

  it('v2.0 护栏：HPA 负载以副本免管态安全兼容可选，明文敏感 env 标红阻断不可选', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: [
        {
          ...rows[0],
          name: 'hpa-safe-app',
          has_hpa: true,
        },
        {
          ...rows[0],
          name: 'secret-leak-app',
          plaintext_sensitive_env: ['main/DB_PASSWORD'],
        },
      ],
    })
    renderPage()
    expect(await screen.findByText('HPA 副本免管')).toBeInTheDocument()
    expect(screen.getByText('明文敏感 env')).toBeInTheDocument()
    expect(screen.getByText('护栏阻断')).toBeInTheDocument()
    const hpaRow = screen.getByText('hpa-safe-app').closest('tr')
    const leakRow = screen.getByText('secret-leak-app').closest('tr')
    expect(hpaRow?.querySelector('input[type=checkbox]')).not.toBeDisabled()
    expect(leakRow?.querySelector('input[type=checkbox]')).toBeDisabled()
    fireEvent.mouseEnter(screen.getByText('明文敏感 env'))
    expect(await screen.findByText(/存在明文敏感环境变量（main\/DB_PASSWORD）/)).toBeInTheDocument()
  })

  it('护栏阻断资源的状态归类为 blocked 且重开执行弹窗时重置勾选与报错', async () => {
    const blockedRow: ScannedDeployment = {
      ...rows[0],
      name: 'blocked-app',
      plaintext_sensitive_env: ['DB_PASSWORD'],
    }
    const hpaReadyRow: ScannedDeployment = { ...rows[0], name: 'hpa-app', has_hpa: true }
    expect(resourceStatus(blockedRow)).toBe('blocked')
    expect(resourceStatus(hpaReadyRow)).toBe('ready')
    expect(resourceStatus(rows[0])).toBe('ready')

    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: [rows[0]] })
    vi.mocked(executeTakeover).mockRejectedValueOnce(new Error('boom'))
    renderPage()

    const checkboxes = within(await screen.findByRole('table')).getAllByRole('checkbox')
    await userEvent.click(checkboxes[1])
    await userEvent.click(screen.getByRole('button', { name: /批量接管/ }))

    const dialog1 = await screen.findByRole('dialog')
    const overwriteCb1 = within(dialog1).getByRole('checkbox', { name: /GitOps 清单文件已存在时允许覆盖/ })
    await userEvent.click(overwriteCb1)
    expect(overwriteCb1).toBeChecked()
    await userEvent.click(within(dialog1).getByRole('button', { name: /开始接管/ }))
    expect(await within(dialog1).findByRole('alert')).toBeInTheDocument()
    await userEvent.click(within(dialog1).getByRole('button', { name: /取.*消/ }))

    await userEvent.click(screen.getByRole('button', { name: /批量接管/ }))
    const dialog2 = await screen.findByRole('dialog')
    const overwriteCb2 = within(dialog2).getByRole('checkbox', { name: /GitOps 清单文件已存在时允许覆盖/ })
    expect(overwriteCb2).not.toBeChecked()
    expect(within(dialog2).queryByRole('alert')).not.toBeInTheDocument()
  })

  it('护栏：伴生负载黄色告警、sidecar 信息提示且不阻断选择', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({
      env_id: 'env-1',
      deployments: [{
        ...rows[0],
        name: 'advisory-app',
        companion_workloads: ['CronJob/order-cleanup', 'StatefulSet/order-api'],
        sidecars: ['mesh-proxy'],
      }],
    })
    renderPage()
    expect(await screen.findByText('伴生负载')).toBeInTheDocument()
    expect(screen.getByText('sidecar')).toBeInTheDocument()
    const row = screen.getByText('advisory-app').closest('tr')
    expect(row?.querySelector('input[type=checkbox]')).not.toBeDisabled()
    fireEvent.mouseEnter(screen.getByText('伴生负载'))
    expect(
      await screen.findByText(/CronJob\/order-cleanup、StatefulSet\/order-api/),
    ).toBeInTheDocument()
  })

  it('任务页签展示历史任务入口', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    vi.mocked(listTakeoverTasks).mockResolvedValue({
      items: [{
        id: 'task-1', env_id: 'env-1', status: 'failed', sync_status: 'unknown',
        total: 2, completed: 1, failed: 1, retry_count: 0, created_by: 'admin',
        created_at: '2026-11-20T00:00:00Z', updated_at: '2026-11-20T00:00:00Z', finished_at: null,
        options: { auto_sync: false, create_mr: false, commit_message: '', overwrite: false },
      }],
      total: 1, page: 1, page_size: 20,
    })
    renderPage()
    await userEvent.click(screen.getByRole('tab', { name: '接管任务' }))
    expect(await screen.findByText('全部环境的接管任务')).toBeInTheDocument()
    await waitFor(() => expect(listTakeoverTasks).toHaveBeenCalledWith({ page: 1, pageSize: 20 }))
    const taskRow = (await screen.findByRole('button', { name: '查看任务' })).closest('tr')
    expect(taskRow).toHaveTextContent('失败')
    expect(taskRow).toHaveTextContent('同步结果待确认')
  })

  it('支持经 ?env=&q= 跳转自动预选目标环境并过滤同名存量负载', async () => {
    const devEnv: Environment = { ...env, id: 'env-dev', name: 'dev' }
    vi.mocked(listEnvironments).mockResolvedValue([env, devEnv])
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-dev', deployments: rows })
    renderPage('/takeover?env=env-dev&q=office-bpm')

    await waitFor(() => expect(scanTakeoverDeployments).toHaveBeenCalledWith('env-dev'))
    expect(await screen.findByText('office-bpm')).toBeInTheDocument()
    expect(screen.queryByText('already-managed-app')).not.toBeInTheDocument()
  })

  it('K8s 存量纳管环境选择器自动过滤掉 Docker 主机环境（env_type=host）', async () => {
    const hostEnv: Environment = { ...env, id: 'env-host', name: 'docker-vm-1', env_type: 'host' }
    vi.mocked(listEnvironments).mockResolvedValue([env, hostEnv])
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: rows })
    renderPage()

    // 过滤后仅剩 1 个 K8s 环境 env-1，应自动选中并扫描 env-1 而非 env-host
    await waitFor(() => expect(scanTakeoverDeployments).toHaveBeenCalledWith('env-1'))
    expect(scanTakeoverDeployments).not.toHaveBeenCalledWith('env-host')
  })
})
