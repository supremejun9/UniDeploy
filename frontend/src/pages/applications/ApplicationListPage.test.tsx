import { describe, expect, it, vi, beforeEach, beforeAll, afterEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { act, render, screen, waitFor, fireEvent, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import ApplicationListPage from './ApplicationListPage'
import {
  listApplications,
  listDeploymentLocationOptions,
  deleteApplication,
  listManagedArgoApps,
  listLiveCleanupTargets,
} from '../../api/applications'
import { useAuthStore } from '../../stores/authStore'
import type { Application, DeploymentLocationOptions } from '../../types/application'

vi.mock('../../api/applications', () => ({
  deleteApplication: vi.fn(),
  listApplications: vi.fn(),
  listDeploymentLocationOptions: vi.fn(),
  listManagedArgoApps: vi.fn(),
  listLiveCleanupTargets: vi.fn(),
}))
vi.mock('./CreateApplicationModal', () => ({ default: () => <div /> }))

const admin = { id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' as const }

const locations: DeploymentLocationOptions = {
  environments: [
    { id: 'env-1', name: 'dev', is_production: false },
    { id: 'env-2', name: 'prod', is_production: true },
  ],
  namespaces: ['app-multi', 'ns-takeover'],
}

function app(overrides: Partial<Application>): Application {
  return {
    id: 'a1',
    name: 'app-a',
    git_repo: 'https://git.example.com/team/app-a.git',
    dockerfile_path: '/Dockerfile',
    default_replicas: 1,
    cpu_limit: '500m',
    memory_limit: '1Gi',
    registry_type: '',
    registry_url: '',
    registry_project: '',
    registry_credential_id: '',
    created_by: 'admin',
    created_at: '2026-09-24T00:00:00Z',
    updated_at: '2026-09-24T00:00:00Z',
    ...overrides,
  }
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return {
    ...render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <ApplicationListPage />
        </MemoryRouter>
      </QueryClientProvider>,
    ),
    client,
  }
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(listDeploymentLocationOptions).mockResolvedValue(locations)
  vi.mocked(listLiveCleanupTargets).mockResolvedValue({ targets: [], blocked: '' })
  useAuthStore.getState().setAuth(admin)
  useAuthStore.getState().setPermissions(['applications:view', 'applications:delete'])
})

// antd v5 响应式断点只使用 min-width（xs 用 max-width）；按视口宽度真值模拟，
// 保证 md/lg 列在桌面宽度下正常渲染
function installMatchMedia(width: number) {
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    value: (query: string) => {
      const min = query.match(/min-width:\s*(\d+(?:\.\d+)?)px/)
      const max = query.match(/max-width:\s*(\d+(?:\.\d+)?)px/)
      const matches = (!min || width >= Number(min[1])) && (!max || width <= Number(max[1]))
      return {
        matches,
        media: query,
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => false,
      }
    },
  })
}

beforeAll(() => installMatchMedia(1440))

// 同名应用可部署在多个环境：方案 A 以等高紧凑环境胶囊展示，超过 3 个自动折叠为 +N
describe('应用列表部署环境胶囊与多环境折叠', () => {
  it('多环境胶囊单行展示并区分生产语义，点击直达对应环境，未部署应用显示占位', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [
        app({
          id: 'a-multi',
          name: 'app-multi',
          deployment_locations: [
            { environment_id: 'env-1', environment_name: 'dev', namespace: 'app-multi', is_production: false },
            { environment_id: 'env-2', environment_name: 'test', namespace: 'app-multi', is_production: false },
            { environment_id: 'env-3', environment_name: 'uat', namespace: 'app-multi', is_production: false },
            { environment_id: 'env-4', environment_name: 'prod', namespace: 'app-multi', is_production: true },
          ],
        }),
        app({
          id: 'a-prod',
          name: 'app-prod',
          deployment_locations: [
            { environment_id: 'env-4', environment_name: 'prod', namespace: 'app-prod', is_production: true },
          ],
        }),
        app({ id: 'a-nd', name: 'app-none' }),
      ],
      total: 3,
      page: 1,
      page_size: 10,
    })
    renderPage()
    const multiRow = (await screen.findByRole('link', { name: 'app-multi' })).closest('tr') as HTMLElement
    // 超过 3 个环境：前 3 个直接展示，其余折叠为 +1
    expect(within(multiRow).getByRole('link', { name: 'dev' })).toHaveAttribute('href', '/applications/a-multi?env=env-1')
    expect(within(multiRow).getByRole('link', { name: 'test' })).toBeInTheDocument()
    expect(within(multiRow).getByRole('link', { name: 'uat' })).toBeInTheDocument()
    expect(within(multiRow).getByRole('button', { name: '查看全部 4 个环境' })).toHaveTextContent('+1')
    // 生产环境胶囊保留红色生产标记（.is-prod）
    const prodRow = screen.getByRole('link', { name: 'app-prod' }).closest('tr') as HTMLElement
    const prodLink = within(prodRow).getByRole('link', { name: 'prod' })
    expect(prodLink).toHaveClass('ud-env-pill', 'is-prod')
    expect(prodLink).toHaveAttribute('href', '/applications/a-prod?env=env-4')
    // 未部署应用显示占位
    const noneRow = screen.getByText('app-none').closest('tr') as HTMLElement
    expect(within(noneRow).getAllByText('未部署').length).toBeGreaterThanOrEqual(1)
  })

  it('环境筛选下拉选择后请求携带筛选参数，命名空间选项按环境级联', async () => {
    vi.mocked(listApplications).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    renderPage()
    const user = userEvent.setup()
    // antd Select 以 mousedown 打开下拉，选项渲染在 body 顶层；
    // 必须点击真实下拉选项的 content 节点（a11y 镜像节点无点击处理器）
    const pick = async (combobox: HTMLElement, optionText: string) => {
      fireEvent.mouseDown(combobox)
      const candidates = await screen.findAllByText(optionText)
      const target =
        candidates.find((el) => el.className.includes('ant-select-item-option-content')) ??
        candidates[0]
      await user.click(target)
    }
    // 旧首页环境下划线选项卡已移除，环境筛选收敛进工具栏下拉
    expect(screen.queryByRole('tab', { name: /全部环境/ })).not.toBeInTheDocument()
    await pick(screen.getByRole('combobox', { name: '按环境筛选' }), 'prod')
    await waitFor(() =>
      expect(listApplications).toHaveBeenCalledWith(
        expect.objectContaining({ environment_id: 'env-2', page: 1 }),
      ),
    )
    // 命名空间选项按选定环境级联请求
    await waitFor(() =>
      expect(listDeploymentLocationOptions).toHaveBeenLastCalledWith('env-2'),
    )
    await pick(screen.getByRole('combobox', { name: '按命名空间筛选' }), 'ns-takeover')
    await waitFor(() =>
      expect(listApplications).toHaveBeenLastCalledWith(
        expect.objectContaining({ namespace: 'ns-takeover', page: 1 }),
      ),
    )
  })

  it('选中环境后环境下拉仍保留其他环境选项（仅命名空间级联）', async () => {
    vi.mocked(listApplications).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    renderPage()
    const user = userEvent.setup()
    const envCombobox = screen.getByRole('combobox', { name: '按环境筛选' })
    fireEvent.mouseDown(envCombobox)
    const prod = (await screen.findAllByText('prod')).find((el) =>
      el.className.includes('ant-select-item-option-content'),
    )
    await user.click(prod!)
    await waitFor(() => expect(listDeploymentLocationOptions).toHaveBeenLastCalledWith('env-2'))
    // 重新展开：选项源应为后端返回的全量环境，不能塌缩成只剩当前选中项
    fireEvent.mouseDown(envCombobox)
    await waitFor(() => {
      const labels = [...document.querySelectorAll('.ant-select-item-option-content')].map(
        (el) => el.textContent,
      )
      expect(labels).toEqual(expect.arrayContaining(['dev', 'prod']))
    })
  })
})

describe('应用删除和历史清单核验', () => {
  const preview = {
    items: [{ name: 'app-a-dev', project: 'dev', environment_id: 'env-1', environment_name: 'dev', state: 'sent' as const }],
    confirmation: 'original-plan',
    in_progress: true,
    cleanup_git_files: false,
  }
  const empty = { items: [], confirmation: '', in_progress: false, cleanup_git_files: false }
  const reasonLabel = '核验依据或工单编号'
  const open = async () => {
    // 删除已收进行内「更多操作」菜单（危险操作分组）
    await userEvent.click(await screen.findByRole('button', { name: '更多操作' }, { timeout: 5000 }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /删除应用/ }))
    return within(await screen.findByRole('dialog'))
  }

  beforeEach(() => {
    vi.mocked(listApplications).mockResolvedValue({ items: [app({})], total: 1, page: 1, page_size: 10 })
    vi.mocked(listManagedArgoApps).mockResolvedValue(preview)
    vi.mocked(deleteApplication).mockResolvedValue(undefined)
  })

  it('明确没有历史清单时才允许仅删除平台记录', async () => {
    vi.mocked(listManagedArgoApps).mockResolvedValue(empty)
    renderPage()
    const dialog = await open()
    const remove = dialog.getByRole('button', { name: '仅删除平台记录' })
    await waitFor(() => expect(remove).toBeEnabled())
    expect(dialog.queryByRole('checkbox')).not.toBeInTheDocument()
    await userEvent.click(remove)
    await waitFor(() => expect(deleteApplication).toHaveBeenCalledExactlyOnceWith('a1', undefined, undefined))
  })

  it('实时清理：分列勾选 ArgoCD 与 GitOps，需应用名与理由确认，按新参数提交', async () => {
    vi.mocked(listManagedArgoApps).mockResolvedValue(empty)
    vi.mocked(listLiveCleanupTargets).mockResolvedValue({
      targets: [{ environment_id: 'env-1', environment_name: 'dev', argo_app: 'app-a-dev',
        project: 'dev', namespace: 'app-a', repo_url: 'https://git.example.com/team/config.git',
        values_dir: 'apps/dev/app-a', values_path: 'apps/dev/app-a/values.yaml', revision: 'main' }],
    })
    renderPage()
    const dialog = await open()
    expect(await dialog.findByText('app-a-dev')).toBeInTheDocument()
    // 未勾选时保持「仅删除平台记录」
    const plain = dialog.getByRole('button', { name: '仅删除平台记录' })
    await waitFor(() => expect(plain).toBeEnabled())
    // 勾选清理 GitOps 目录时自动联动勾选并锁定摘除 ArgoCD 应用（防级联误删 Pod 安全红线）
    await userEvent.click(dialog.getByRole('checkbox', { name: '删GitOps-dev' }))
    const argoBox = dialog.getByRole('checkbox', { name: '删ArgoCD-dev' })
    expect(argoBox).toBeChecked()
    expect(argoBox).toBeDisabled()
    expect(dialog.getByText(/清理 Git 目录前必须先摘除 ArgoCD 应用，防止触发集群级联误删业务 Pod/)).toBeInTheDocument()
    const submit = dialog.getByRole('button', { name: '清理并删除记录' })
    expect(submit).toBeDisabled()
    fireEvent.change(dialog.getByRole('textbox', { name: '输入应用名确认清理' }), { target: { value: 'wrong' } })
    fireEvent.change(dialog.getByRole('textbox', { name: '清理依据或工单编号' }), { target: { value: '工单 UAT-9' } })
    expect(submit).toBeDisabled()
    fireEvent.change(dialog.getByRole('textbox', { name: '输入应用名确认清理' }), { target: { value: 'app-a' } })
    await userEvent.click(submit)
    await waitFor(() => expect(deleteApplication).toHaveBeenCalledExactlyOnceWith('a1', undefined,
      { argoEnvIds: ['env-1'], gitEnvIds: ['env-1'], confirmed: 'app-a', reason: '工单 UAT-9' }))
  })

  it('实时清理：两列都勾选时提交完整清理参数', async () => {
    vi.mocked(listManagedArgoApps).mockResolvedValue(empty)
    vi.mocked(listLiveCleanupTargets).mockResolvedValue({
      targets: [{ environment_id: 'env-1', environment_name: 'dev', argo_app: 'app-a-dev',
        project: 'dev', namespace: 'app-a', repo_url: 'https://git.example.com/team/config.git',
        values_dir: 'apps/dev/app-a', values_path: 'apps/dev/app-a/values.yaml', revision: 'main' }],
    })
    renderPage()
    const dialog = await open()
    await userEvent.click(await dialog.findByRole('checkbox', { name: '删ArgoCD-dev' }))
    await userEvent.click(dialog.getByRole('checkbox', { name: '删GitOps-dev' }))
    const submit = dialog.getByRole('button', { name: '清理并删除记录' })
    fireEvent.change(dialog.getByRole('textbox', { name: '输入应用名确认清理' }), { target: { value: 'app-a' } })
    fireEvent.change(dialog.getByRole('textbox', { name: '清理依据或工单编号' }), { target: { value: '工单 UAT-10' } })
    await userEvent.click(submit)
    await waitFor(() => expect(deleteApplication).toHaveBeenCalledExactlyOnceWith('a1', undefined,
      { argoEnvIds: ['env-1'], gitEnvIds: ['env-1'], confirmed: 'app-a', reason: '工单 UAT-10' }))
  })

  it('实时清理：运维角色可勾选删除 ArgoCD 与 GitOps 目录并提交', async () => {
    useAuthStore.getState().setAuth({ ...admin, role: 'ops', is_admin: false }, ['applications:view', 'applications:delete'])
    vi.mocked(listManagedArgoApps).mockResolvedValue(empty)
    vi.mocked(listLiveCleanupTargets).mockResolvedValue({
      targets: [{ environment_id: 'env-1', environment_name: 'dev', argo_app: 'app-a-dev',
        project: 'dev', namespace: 'app-a', repo_url: 'https://git.example.com/team/config.git',
        values_dir: 'apps/dev/app-a', values_path: 'apps/dev/app-a/values.yaml', revision: 'main' }],
    })
    renderPage()
    const dialog = await open()
    await userEvent.click(await dialog.findByRole('checkbox', { name: '删ArgoCD-dev' }))
    await userEvent.click(dialog.getByRole('checkbox', { name: '删GitOps-dev' }))
    fireEvent.change(dialog.getByRole('textbox', { name: '输入应用名确认清理' }), { target: { value: 'app-a' } })
    fireEvent.change(dialog.getByRole('textbox', { name: '清理依据或工单编号' }), { target: { value: '运维下线工单 OPS-1' } })
    await userEvent.click(dialog.getByRole('button', { name: '清理并删除记录' }))
    await waitFor(() => expect(deleteApplication).toHaveBeenCalledExactlyOnceWith('a1', undefined,
      { argoEnvIds: ['env-1'], gitEnvIds: ['env-1'], confirmed: 'app-a', reason: '运维下线工单 OPS-1' }))
  })

  it('实时清理目标仅管理员或运维可见控制项，开发角色不可操作', async () => {
    useAuthStore.getState().setAuth({ ...admin, role: 'developer', is_admin: false }, ['applications:view', 'applications:delete'])
    vi.mocked(listManagedArgoApps).mockResolvedValue(empty)
    vi.mocked(listLiveCleanupTargets).mockResolvedValue({
      targets: [{ environment_id: 'env-1', environment_name: 'dev', argo_app: 'app-a-dev',
        project: 'dev', namespace: 'app-a', repo_url: '', values_dir: 'apps/dev/app-a', values_path: '', revision: 'main' }],
    })
    renderPage()
    const dialog = await open()
    expect(await dialog.findByText(/实时清理仅管理员或运维可用/)).toBeInTheDocument()
    expect(dialog.queryByRole('checkbox')).not.toBeInTheDocument()
    expect(deleteApplication).not.toHaveBeenCalled()
  })

  it('首次读取清单失败时不能删除', async () => {
    vi.mocked(listManagedArgoApps).mockRejectedValue(new Error('offline'))
    renderPage()
    const dialog = await open()
    expect(await dialog.findByRole('alert')).toHaveTextContent('ArgoCD 应用清单加载失败')
    const remove = dialog.getByRole('button', { name: '仅删除平台记录' })
    expect(remove).toBeDisabled()
    await userEvent.click(remove)
    expect(deleteApplication).not.toHaveBeenCalled()
  })

  it('历史清单只提交原摘要和非空、至多 1000 字节的理由', async () => {
    renderPage()
    const dialog = await open()
    expect(await dialog.findByText('回执未知')).toBeInTheDocument()
    const submit = dialog.getByRole('button', { name: '核验并收尾' })
    const reason = dialog.getByRole('textbox', { name: reasonLabel })
    expect(submit).toBeDisabled()
    fireEvent.change(reason, { target: { value: '核'.repeat(334) } })
    expect(submit).toBeDisabled()
    fireEvent.change(reason, { target: { value: '  工单 UAT-101  ' } })
    await userEvent.click(submit)
    await waitFor(() => expect(deleteApplication).toHaveBeenCalledExactlyOnceWith('a1', {
      confirmation: 'original-plan', reason: '工单 UAT-101',
    }, undefined))
  })

  it('核验失败后只重读，清单恢复也不会自动重发', async () => {
    vi.mocked(listManagedArgoApps).mockResolvedValueOnce(preview).mockRejectedValueOnce(new Error('offline')).mockResolvedValue(preview)
    vi.mocked(deleteApplication).mockRejectedValueOnce(new Error('timeout'))
    renderPage()
    const dialog = await open()
    fireEvent.change(await dialog.findByRole('textbox', { name: reasonLabel }), { target: { value: '工单 UAT-102' } })
    const submit = dialog.getByRole('button', { name: '核验并收尾' })
    await userEvent.click(submit)
    const reload = await dialog.findByRole('button', { name: '重新读取清单' })
    expect(submit).toBeDisabled()
    await waitFor(() => expect(reload).toBeEnabled())
    await userEvent.click(reload)
    await waitFor(() => expect(dialog.queryByRole('button', { name: '重新读取清单' })).not.toBeInTheDocument())
    expect(dialog.getByRole('textbox', { name: reasonLabel })).toHaveValue('')
    expect(submit).toBeDisabled()
    expect(deleteApplication).toHaveBeenCalledExactlyOnceWith('a1', { confirmation: 'original-plan', reason: '工单 UAT-102' }, undefined)
  })

  it.each([true, false])('清单换摘要=%s 时不继承理由或降级删除', async (changed) => {
    vi.mocked(listManagedArgoApps).mockResolvedValueOnce(preview).mockResolvedValue(changed
      ? { ...preview, confirmation: 'updated-plan', items: [{ ...preview.items[0], name: 'app-a-prod' }] }
      : empty)
    const { client } = renderPage()
    const dialog = await open()
    fireEvent.change(await dialog.findByRole('textbox', { name: reasonLabel }), { target: { value: '仅针对原清单' } })
    await act(() => client.invalidateQueries({ queryKey: ['managed-argo-apps', 'a1'] }))
    expect(await dialog.findByText(changed ? 'app-a-prod' : '原清单状态已变化')).toBeInTheDocument()
    if (changed) expect(dialog.getByRole('textbox', { name: reasonLabel })).toHaveValue('')
    expect(dialog.getByRole('button', { name: '核验并收尾' })).toBeDisabled()
    expect(dialog.queryByRole('button', { name: '仅删除平台记录' })).not.toBeInTheDocument()
    expect(deleteApplication).not.toHaveBeenCalled()
  })

  it('非管理员可查看清单但不能核验', async () => {
    useAuthStore.getState().setAuth({ ...admin, role: 'developer' }, ['applications:view', 'applications:delete'])
    renderPage()
    const dialog = await open()
    expect(await dialog.findByText('请联系管理员核验历史清理。')).toBeInTheDocument()
    expect(dialog.getByRole('button', { name: '核验并收尾' })).toBeDisabled()
    expect(deleteApplication).not.toHaveBeenCalled()
  })
})

describe('状态 Tab 与运行状态', () => {
  it('Tab 计数来自 status_counts，点击后请求携带 status 参数', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [app({})],
      total: 4,
      page: 1,
      page_size: 10,
      status_counts: { total: 4, healthy: 3, unhealthy: 1 },
    })
    renderPage()
    const user = userEvent.setup()
    expect(await screen.findByText('全部应用 (4)')).toBeInTheDocument()
    expect(screen.getByText('运行正常 (3)')).toBeInTheDocument()
    expect(screen.getByText('异常告警 (1)')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /异常告警/ }))
    await waitFor(() =>
      expect(listApplications).toHaveBeenLastCalledWith(
        expect.objectContaining({ status: 'unhealthy', page: 1, with_runtime: true }),
      ),
    )
  })

  it('未提供 status_counts 时 Tab 不显示计数', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [app({})],
      total: 1,
      page: 1,
      page_size: 10,
    })
    renderPage()
    expect(await screen.findByText(/全部应用/)).toBeInTheDocument()
    expect(screen.queryByText(/全部应用 \(/)).not.toBeInTheDocument()
  })

  it('运行副本列已移除，异常行仍带告警背景与状态灯', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [
        app({
          id: 'a-bad',
          name: 'unideploy',
          runtime_status: {
            desired_replicas: 1,
            ready_replicas: 0,
            status: 'unhealthy',
            locations: [
              {
                environment_name: 'dev',
                namespace: 'default',
                desired_replicas: 1,
                ready_replicas: 0,
                not_found: false,
              },
            ],
          },
        }),
        app({
          id: 'a-ok',
          name: 'office-bpm',
          runtime_status: {
            desired_replicas: 1,
            ready_replicas: 1,
            status: 'healthy',
            locations: [
              {
                environment_name: 'dev',
                namespace: 'kr-local',
                desired_replicas: 1,
                ready_replicas: 1,
                not_found: false,
              },
            ],
          },
        }),
      ],
      total: 2,
      page: 1,
      page_size: 10,
    })
    renderPage()
    expect(await screen.findByText('unideploy')).toBeInTheDocument()
    // 运行副本列已删除：不再出现 ready/desired 文本与表头
    expect(screen.queryByText('0 / 1')).not.toBeInTheDocument()
    expect(screen.queryByText('1 / 1')).not.toBeInTheDocument()
    const headers = screen.getAllByRole('columnheader')
    expect(headers.some((h) => h.textContent?.includes('运行副本'))).toBe(false)
    // 应用级告警保留：异常行背景 + 图标语义色（健康绿 / 异常红）
    const badRow = screen.getByText('unideploy').closest('tr')
    expect(badRow).toHaveClass('ud-row-bad')
    expect(badRow!.querySelector('.ud-applist-avatar.is-unhealthy')).not.toBeNull()
    expect(screen.getByText('office-bpm').closest('tr')!.querySelector('.ud-applist-avatar.is-healthy')).not.toBeNull()
    // 请求默认携带运行状态装配参数
    expect(listApplications).toHaveBeenCalledWith(expect.objectContaining({ with_runtime: true }))
  })
})

describe('资源限制列已移除，残缺快照不崩溃', () => {
  // 库内快照可能残缺（如空对象 `{}`，Go 序列化后 containers=null）：
  // 列已删除，但列表页仍不得因此崩溃（ErrorBoundary 兜底是回归）
  it('deployment_config.containers 为 null 时不崩溃，且不再出现资源限制列', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [
        app({ deployment_config: { replicas: 1, containers: null as unknown as [] } }),
        app({ id: 'a2', name: 'app-b' }),
      ],
      total: 2,
      page: 1,
      page_size: 10,
    })
    renderPage()
    expect(await screen.findByText('app-a')).toBeInTheDocument()
    expect(screen.getByText('app-b')).toBeInTheDocument()
    expect(screen.queryByText('未同步')).not.toBeInTheDocument()
    const headers = screen.getAllByRole('columnheader')
    expect(headers.some((h) => h.textContent?.includes('资源限制'))).toBe(false)
  })

  it('快照缺失（undefined）时正常渲染', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [app({})],
      total: 1,
      page: 1,
      page_size: 10,
    })
    renderPage()
    expect(await screen.findByText('app-a')).toBeInTheDocument()
    expect(screen.queryByText('未同步')).not.toBeInTheDocument()
  })
})

describe('应用主列单行展示与冗余列收敛', () => {
  it('应用名称位于首列并单行展示，移除重复的 Dockerfile 与源码仓库副标题，保留克制的命名空间文字展示', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [
        app({
          id: 'a-repo',
          name: 'order-service',
          git_repo: 'https://git.example.com/commerce/order-service.git',
          deployment_locations: [
            { environment_id: 'env-1', environment_name: 'dev', namespace: 'commerce-dev', is_production: false },
          ],
        }),
        app({
          id: 'a-empty-repo',
          name: 'no-repo-app',
          git_repo: '',
        }),
      ],
      total: 2,
      page: 1,
      page_size: 10,
    })
    renderPage()
    expect(await screen.findByText('order-service')).toBeInTheDocument()
    const headers = screen.getAllByRole('columnheader')
    expect(headers[0]).toHaveTextContent('应用')
    expect(headers.some((h) => h.textContent?.includes('Dockerfile'))).toBe(false)
    expect(screen.getByText('commerce-dev')).toBeInTheDocument()
    expect(screen.queryByText('commerce/order-service')).not.toBeInTheDocument()
    expect(screen.queryByText('未配置源码仓库')).not.toBeInTheDocument()
  })

  it('展示当前版本与最近发布摘要，主机应用标记「主机」且隐藏命名空间', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [
        app({
          id: 'a-k8s',
          name: 'order-api',
          deployment_locations: [
            { environment_id: 'env-1', environment_name: 'dev', namespace: 'commerce', is_production: false },
          ],
          latest_deployment: {
            id: 'dep-1',
            image_tag: 'v2.4.1',
            environment_id: 'env-1',
            environment_name: 'dev',
            deployed_by: 'alice',
            deployed_at: '2026-12-23T02:00:00Z',
            source: 'deployment',
          },
        }),
        app({
          id: 'a-host',
          name: 'demo-host-web',
          deployment_locations: [
            { environment_id: 'env-host', environment_name: 'docker-demo', namespace: 'demo-host-web', is_production: false, env_type: 'host' },
          ],
          latest_deployment: {
            id: 'run-1',
            image_tag: '1.27-alpine',
            environment_id: 'env-host',
            environment_name: 'docker-demo',
            deployed_by: 'admin',
            deployed_at: '2026-12-23T01:00:00Z',
            source: 'pipeline',
          },
        }),
        app({
          id: 'a-never',
          name: 'brand-new',
        }),
      ],
      total: 3,
      page: 1,
      page_size: 20,
    })
    renderPage()
    const k8sRow = (await screen.findByRole('link', { name: 'order-api' })).closest('tr') as HTMLElement
    expect(within(k8sRow).getByText('K8s')).toBeInTheDocument()
    const verLink = within(k8sRow).getByRole('link', { name: /v2\.4\.1/ })
    expect(verLink).toHaveAttribute('href', '/deployments/dep-1')
    expect(within(k8sRow).getByText('dev · alice')).toBeInTheDocument()

    const hostRow = screen.getByRole('link', { name: 'demo-host-web' }).closest('tr') as HTMLElement
    expect(within(hostRow).getByText('主机')).toBeInTheDocument()
    expect(within(hostRow).getByRole('link', { name: /1\.27-alpine/ })).toHaveAttribute('href', '/pipelines/dag-runs/run-1')

    const newRow = screen.getByRole('link', { name: 'brand-new' }).closest('tr') as HTMLElement
    expect(within(newRow).getByText('暂未发布')).toBeInTheDocument()
  })
})

describe('列表接口失败错误态', () => {
  it('加载失败显示错误与重试入口，不渲染无数据空态', async () => {
    vi.mocked(listApplications)
      .mockRejectedValueOnce(new Error('backend offline'))
      .mockResolvedValue({ items: [app({})], total: 1, page: 1, page_size: 10 })
    renderPage()
    const alert = await screen.findByTestId('applications-error')
    expect(alert).toHaveTextContent('应用列表加载失败')
    expect(screen.queryByText('还没有应用，从新建第一个应用开始')).not.toBeInTheDocument()
    expect(screen.getByText('应用列表暂时无法加载，请点击上方重新加载')).toBeInTheDocument()
    await userEvent.click(within(alert).getByRole('button', { name: /重新加载/ }))
    expect(await screen.findByText('app-a')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByTestId('applications-error')).not.toBeInTheDocument())
  })
})

describe('接管 registered 应用的删除弹窗', () => {
  beforeEach(() => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [
        app({
          takeover: {
            status: 'registered',
            environment_id: 'env-1',
            namespace: 'ns',
            argocd_application: 'app-a-dev',
            project: 'dev',
            repo_url: 'https://git.example.com/devops/gitops-configs.git',
            revision: 'master',
            chart_path: 'templates/java-springboot',
            values_path: 'apps/dev/app-a/values.yaml',
          },
        }),
      ],
      total: 1,
      page: 1,
      page_size: 10,
    })
    vi.mocked(listManagedArgoApps).mockResolvedValue({
      items: [{ name: 'app-a-dev', project: 'dev', environment_id: 'env-1', environment_name: 'dev' }],
      confirmation: 'registered-plan',
      in_progress: true,
      cleanup_git_files: true,
    })
    vi.mocked(deleteApplication).mockResolvedValue(undefined)
  })

  it('原清单涉及 Git 三件套时必须先到接管明细核验', async () => {
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: '更多操作' }, { timeout: 5000 }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /删除应用/ }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(await dialog.findByText('请先在原接管任务明细核验 ArgoCD 和 Git 清理结果。')).toBeInTheDocument()
    const submit = dialog.getByRole('button', { name: '核验并收尾' })
    fireEvent.change(dialog.getByRole('textbox', { name: '核验依据或工单编号' }), { target: { value: '工单 UAT-103' } })
    expect(submit).toBeDisabled()
    expect(dialog.queryByRole('button', { name: '仅删除平台记录' })).not.toBeInTheDocument()
    await userEvent.click(submit)
    expect(deleteApplication).not.toHaveBeenCalled()
  })
})

describe('新建应用权限门控', () => {
  it('无 applications:create 权限时不展示新建入口与空态动作', async () => {
    vi.mocked(listApplications).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    renderPage()
    expect(await screen.findByText('应用管理')).toBeInTheDocument()
    // 纯图标按钮必须有可访问名称
    expect(screen.getByRole('button', { name: '刷新应用列表' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /新建应用/ })).not.toBeInTheDocument()
    expect(screen.queryByText('新建应用')).not.toBeInTheDocument()
  })

  it('有 applications:create 权限时展示新建入口', async () => {
    useAuthStore.getState().setAuth(admin, ['applications:view', 'applications:create'])
    vi.mocked(listApplications).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    renderPage()
    expect((await screen.findAllByText('新建应用')).length).toBeGreaterThanOrEqual(1)
  })
})

// P2-8 回归：桌面三档宽度下操作列常驻可见（fixed right），低优列按断点渲染
describe.each([1280, 1440, 1680])('应用列表响应式 %ipx', (width) => {
  afterEach(() => installMatchMedia(1440))

  it('操作列固定右侧，次要列按断点折叠', async () => {
    installMatchMedia(width)
    vi.mocked(listApplications).mockResolvedValue({
      items: [app({ id: 'a1', name: 'app-a' })],
      total: 1,
      page: 1,
      page_size: 20,
    })
    renderPage()
    expect(await screen.findByText('app-a')).toBeInTheDocument()
    const headers = screen.getAllByRole('columnheader')
    const action = headers.find((h) => h.textContent?.includes('操作'))
    expect(action).toBeTruthy()
    expect(action!.className).toContain('ant-table-cell-fix-right')
    // A2 层2：创建人/创建时间为 xxl 折叠列，仅 ≥1600 视口显示
    const creatorVisible = headers.some((h) => h.textContent?.includes('创建人'))
    if (width >= 1600) expect(creatorVisible).toBe(true)
    else expect(creatorVisible).toBe(false)
    expect(headers.some((h) => h.textContent?.includes('资源限制'))).toBe(false)
  })
})

describe('S13：删除弹窗动态文案、非删权详情可见与成员隔离空态', () => {
  it('无删除权限时操作列仍展示「详情」入口，但隐藏删除菜单', async () => {
    useAuthStore.getState().setAuth(
      { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' },
      ['applications:view'],
    )
    vi.mocked(listApplications).mockResolvedValue({
      items: [app({ id: 'a1', name: 'app-a' })],
      total: 1,
      page: 1,
      page_size: 20,
    })
    renderPage()
    expect(await screen.findByRole('button', { name: /详\s*情/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '更多操作' })).not.toBeInTheDocument()
  })

  it('非管理员无筛选且列表为空时展示成员权限隔离提示卡片', async () => {
    useAuthStore.getState().setAuth(
      { id: 'u2', username: 'newcomer', email: 'n@a.b', role: 'developer' },
      ['applications:view', 'applications:create'],
    )
    vi.mocked(listApplications).mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 20,
    })
    renderPage()
    const card = await screen.findByTestId('member-isolation-empty')
    expect(card).toHaveTextContent('平台已启用应用成员权限隔离')
    expect(card).toHaveTextContent('应用负责人（owner）')
  })

  it('删除弹窗说明文案随实时清理勾选状态动态切换，不再自相矛盾', async () => {
    vi.mocked(listApplications).mockResolvedValue({
      items: [app({ id: 'a1', name: 'app-a' })],
      total: 1,
      page: 1,
      page_size: 20,
    })
    vi.mocked(listManagedArgoApps).mockResolvedValue({
      items: [],
      confirmation: '',
      in_progress: false,
      cleanup_git_files: false,
    })
    vi.mocked(listLiveCleanupTargets).mockResolvedValue({
      targets: [
        {
          environment_id: 'env-1',
          environment_name: 'dev',
          argo_app: 'app-a-dev',
          project: 'dev',
          namespace: 'app-a',
          repo_url: 'https://git.example.com/team/config.git',
          values_dir: 'apps/dev/app-a',
          values_path: 'apps/dev/app-a/values.yaml',
          revision: 'main',
        },
      ],
    })
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: '更多操作' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /删除应用/ }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/仅删除平台应用记录，不会删除 ArgoCD 应用/)).toBeInTheDocument()
    await userEvent.click(await dialog.findByRole('checkbox', { name: '删ArgoCD-dev' }))
    expect(dialog.getByText(/当前已勾选实时清理项，确认后将同步清理/)).toBeInTheDocument()
    expect(dialog.queryByText(/仅删除平台应用记录，不会删除 ArgoCD 应用/)).not.toBeInTheDocument()
  })
})
