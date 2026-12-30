import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import PodsPanel from './PodsPanel'
import { deleteApplicationPod, listApplicationPods } from '../../api/pods'
import { listEnvironments } from '../../api/environments'
import { useAuthStore } from '../../stores/authStore'
import type { Environment } from '../../types/environment'
import type { PodSummary } from '../../types/pod'

vi.mock('../../api/pods', () => ({
  listApplicationPods: vi.fn(),
  deleteApplicationPod: vi.fn(),
  getPodLogs: vi.fn(),
  runNetworkTest: vi.fn(),
  runApplicationNetworkTest: vi.fn(),
}))
vi.mock('../../api/environments', () => ({ listEnvironments: vi.fn() }))
vi.mock('./PodLogsModal', () => ({ default: ({ applicationId, pod }: { applicationId: string; pod: PodSummary | null }) => (
  pod ? <div>日志目标 {applicationId}/{pod.namespace}/{pod.name}/{pod.environment}</div> : null
) }))
vi.mock('./PodTerminalModal', () => ({ default: () => null }))
vi.mock('./NetworkTestModal', () => ({ default: ({ applicationId, pod }: { applicationId?: string; pod: PodSummary | null }) => (
  pod ? <div>网络测试目标 {applicationId}/{pod.namespace}/{pod.name}/{pod.environment}</div> : null
) }))

const developerUser = { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' as const }

function makeEnv(name: string, is_production: boolean): Environment {
  return {
    id: `env-${name}`,
    name,
    k8s_cluster_url: 'https://k8s.example.com',
    argocd_url: 'https://argocd.example.com',
    registry_url: 'registry.example.com',
    is_active: true,
    require_approval: false,
    default_approvers: [],
    is_production,
    rollback_require_approval: false,
    last_connection_status: 'healthy',
    last_connection_at: null,
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-01T00:00:00Z',
  }
}

function makePod(name: string, environment: string): PodSummary {
  return {
    name,
    namespace: environment,
    environment,
    status: 'Running',
    node: 'node-1',
    restarts: 0,
    created_at: '2026-09-28T00:00:00Z',
    containers: [],
  }
}

function renderPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <PodsPanel applicationId="a1" />
    </QueryClientProvider>,
  )
}

function rowOf(podName: string): HTMLElement {
  const row = screen.getByText(podName).closest('tr')
  if (!row) throw new Error(`未找到 Pod 行：${podName}`)
  return row
}

describe('PodsPanel 操作按钮权限与环境显隐', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    useAuthStore.getState().logout()
    vi.mocked(listEnvironments).mockResolvedValue([makeEnv('prod', true), makeEnv('dev', false)])
    vi.mocked(listApplicationPods).mockResolvedValue([makePod('web-prod', 'prod'), makePod('web-dev', 'dev')])
  })

  it('developer 无 pods 权限:非生产环境网络测试与 Shell 同口径放行，生产环境三操作按 pods:logs/exec 门控', async () => {
    useAuthStore.getState().setAuth(developerUser)
    useAuthStore.getState().setPermissions(['applications:view'])
    const user = userEvent.setup()
    renderPanel()
    await waitFor(() => expect(screen.getByText('web-prod')).toBeInTheDocument())

    const prodRow = rowOf('web-prod')
    const devRow = rowOf('web-dev')

    // prod 行：日志/Shell 禁用，··· 菜单内网络测试禁用并附带权限原因
    const prodLogs = within(prodRow).getByRole('button', { name: /日\s*志/ })
    const prodShell = within(prodRow).getByRole('button', { name: /Shell/ })
    expect(prodLogs).toBeDisabled()
    expect(prodShell).toBeDisabled()
    await user.hover(prodLogs.parentElement as HTMLElement)
    expect(await screen.findByText(/pods:logs/)).toBeInTheDocument()
    await user.unhover(prodLogs.parentElement as HTMLElement)
    await user.hover(prodShell.parentElement as HTMLElement)
    expect(await screen.findByText(/pods:exec/)).toBeInTheDocument()
    await user.unhover(prodShell.parentElement as HTMLElement)
    await user.click(within(prodRow).getByRole('button', { name: /更多 Pod 操作 web-prod/ }))
    expect(await screen.findByText(/生产环境 Pod 网络测试需要 pods:exec/)).toBeInTheDocument()
    await user.keyboard('{Escape}')

    // dev 非生产行：应用成员全部可点，··· 菜单打开网络测试弹窗透传 applicationId
    expect(within(devRow).getByRole('button', { name: /日\s*志/ })).not.toBeDisabled()
    expect(within(devRow).getByRole('button', { name: /Shell/ })).not.toBeDisabled()
    await user.click(within(devRow).getByRole('button', { name: /更多 Pod 操作 web-dev/ }))
    const nettestItems = await screen.findAllByText('网络测试')
    await user.click(nettestItems[nettestItems.length - 1])
    expect(await screen.findByText('网络测试目标 a1/dev/web-dev/dev')).toBeInTheDocument()
  })

  it('持有 pods:logs/pods:exec 时日志、Shell 与网络测试全部可用', async () => {
    useAuthStore.getState().setAuth(developerUser)
    useAuthStore.getState().setPermissions(['applications:view', 'pods:logs', 'pods:exec'])
    const user = userEvent.setup()
    renderPanel()
    await waitFor(() => expect(screen.getByText('web-prod')).toBeInTheDocument())

    for (const podName of ['web-prod', 'web-dev']) {
      const row = rowOf(podName)
      expect(within(row).getByRole('button', { name: /日\s*志/ })).not.toBeDisabled()
      expect(within(row).getByRole('button', { name: /Shell/ })).not.toBeDisabled()
    }
    await user.click(within(rowOf('web-prod')).getByRole('button', { name: /更多 Pod 操作 web-prod/ }))
    const nettestItem = (await screen.findByText('网络测试')).closest('li')
    expect(nettestItem).not.toHaveClass('ant-dropdown-menu-item-disabled')
  })
})

describe('PodsPanel 接管应用命名空间与环境筛选', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    useAuthStore.getState().setAuth(developerUser)
    useAuthStore.getState().setPermissions(['applications:view', 'pods:logs', 'pods:exec'])
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'bound-env', name: 'zh' } as Environment, { id: 'other-env', name: 'other' } as Environment,
    ])
    vi.mocked(listApplicationPods).mockResolvedValue([{
      name: 'office-bpm-pod', namespace: 'kr-local', environment: 'zh', status: 'Running', node: 'node-1',
      restarts: 0, created_at: '', containers: [{ name: 'main', image: 'harbor.example/office:v1', ready: true, restarts: 0, state: 'Running', state_reason: '' }],
    }])
  })

  function show(environmentId?: string) {
    render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <PodsPanel applicationId="app-1" environmentId={environmentId} />
    </QueryClientProvider>)
  }

  it('显示接管应用的实际命名空间与 Pod，并将运行位置传给日志入口', async () => {
    show('bound-env')
    expect(await screen.findByText('office-bpm-pod')).toBeInTheDocument()
    // 环境选项卡传入 environmentId 时锁定该环境：按环境名查询，不再用 all 聚合
    expect(listApplicationPods).toHaveBeenCalledWith('app-1', { environment: 'zh', status: undefined })
    await userEvent.click(screen.getByRole('button', { name: /日志/ }))
    expect(screen.getByText('日志目标 app-1/kr-local/office-bpm-pod/zh')).toBeInTheDocument()
    // 锁定态环境只读展示环境名（无环境下拉，仅剩状态筛选一个下拉）
    expect(screen.getAllByRole('combobox')).toHaveLength(1)
    expect(screen.getAllByText('zh').length).toBeGreaterThan(0)
    expect(screen.queryByText('other', { exact: true })).not.toBeInTheDocument()
  })

  it('普通应用保留全部环境筛选', async () => {
    show()
    await screen.findByText('ns: kr-local')
    await userEvent.click(screen.getAllByRole('combobox')[0])
    expect(await screen.findByText('other', { exact: true })).toBeInTheDocument()
  })

  it('环境名解析失败时展示原因并可重试', async () => {
    vi.mocked(listEnvironments).mockRejectedValueOnce(new Error('offline'))
    show('bound-env')
    // 环境名未知时按环境名查询无法发起，明确提示失败原因并提供重试
    expect(await screen.findByText('环境信息加载失败')).toBeInTheDocument()
    expect(listApplicationPods).not.toHaveBeenCalled()
    vi.mocked(listEnvironments).mockResolvedValue([{ id: 'bound-env', name: 'zh' } as Environment])
    await userEvent.click(screen.getByRole('button', { name: /重试/ }))
    await waitFor(() =>
      expect(listApplicationPods).toHaveBeenCalledWith('app-1', { environment: 'zh', status: undefined }),
    )
  })

  it('锁定环境不在活跃列表中时提示环境不存在或已停用', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([{ id: 'other-env', name: 'other' } as Environment])
    show('bound-env')
    expect(await screen.findByText('环境不存在或已停用')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /重试/ })).not.toBeInTheDocument()
  })

  it('空态不给列设置固定像素宽和粘性定位，避免撑出横向滚动条', async () => {
    vi.mocked(listApplicationPods).mockResolvedValue([])
    show('bound-env')
    expect(await screen.findByText('当前筛选条件下没有 Pod')).toBeInTheDocument()
    expect(document.querySelector('.ant-table-cell-fix-right')).not.toBeInTheDocument()
    const colsWithWidth = Array.from(document.querySelectorAll('colgroup col')).filter(
      (col) => (col as HTMLElement).style.width !== '',
    )
    expect(colsWithWidth).toHaveLength(0)
  })

  it('单 Pod 重建：在「···」菜单点击「重建 Pod」弹出二次确认并调用 deleteApplicationPod 驱逐重建', async () => {
    vi.mocked(deleteApplicationPod).mockResolvedValue(undefined)
    show('bound-env')
    expect(await screen.findByText('office-bpm-pod')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: /更多 Pod 操作 office-bpm-pod/ }))
    await userEvent.click(await screen.findByText('重建 Pod'))
    expect(
      await screen.findByText('将安全驱逐该异常实例，由 Deployment 自动拉起新 Pod'),
    ).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /确认重建/ }))

    await waitFor(() =>
      expect(deleteApplicationPod).toHaveBeenCalledWith('app-1', 'kr-local', 'office-bpm-pod', 'zh'),
    )
  })

  it('无 metrics-server 指标时自动优雅隐藏「实时资源水位」列', async () => {
    show('bound-env')
    expect(await screen.findByText('office-bpm-pod')).toBeInTheDocument()
    expect(screen.queryByRole('columnheader', { name: '实时资源水位' })).not.toBeInTheDocument()
    expect(screen.queryByTestId('pod-live-metrics')).not.toBeInTheDocument()
  })

  it('有 metrics-server 指标时展示实时 CPU/内存水位文本与进度条，并按环境权限门控重建按钮', async () => {
    vi.mocked(listApplicationPods).mockResolvedValue([
      {
        name: 'office-bpm-pod',
        namespace: 'kr-local',
        environment: 'zh',
        status: 'Running',
        node: 'node-1',
        restarts: 0,
        created_at: '',
        containers: [],
        cpu_usage_milli: 120,
        cpu_limit_milli: 500,
        cpu_usage_percent: 24,
        memory_usage_bytes: 340 * 1024 * 1024,
        memory_limit_bytes: 1024 * 1024 * 1024,
        memory_usage_percent: 85,
      },
    ])
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <PodsPanel
          applicationId="app-1"
          environmentId="bound-env"
          envPermissions={{
            recreate_pod: { allowed: false, reason: '当前环境已封网，暂不允许重建 Pod' },
          }}
        />
      </QueryClientProvider>,
    )

    expect(await screen.findByRole('columnheader', { name: '实时资源水位' })).toBeInTheDocument()
    const metricsCell = screen.getByTestId('pod-live-metrics')
    expect(metricsCell).toHaveTextContent('120m / 500m')
    expect(metricsCell).toHaveTextContent('340Mi / 1Gi')

    await user.click(screen.getByRole('button', { name: /更多 Pod 操作 office-bpm-pod/ }))
    expect(await screen.findByText(/当前环境已封网，暂不允许重建 Pod/)).toBeInTheDocument()
    const recreateItem = (await screen.findByText('重建 Pod')).closest('li')
    expect(recreateItem).toHaveClass('ant-dropdown-menu-item-disabled')
  })

  it('超过 5 个 Pod 时自动启用表内纵向限高滚动，不超过时不拆表限高', async () => {
    vi.mocked(listApplicationPods).mockResolvedValue(
      Array.from({ length: 7 }, (_, i) => ({
        name: `office-bpm-pod-${i + 1}`,
        namespace: 'kr-local',
        environment: 'zh',
        status: 'Running',
        node: 'node-1',
        restarts: 0,
        created_at: '',
        containers: [],
      })),
    )
    show('bound-env')
    expect(await screen.findByText('office-bpm-pod-1')).toBeInTheDocument()
    const scrollBody = document.querySelector('.ant-table-body') as HTMLElement | null
    expect(scrollBody).not.toBeNull()
    expect(scrollBody?.style.maxHeight).toBe('268px')
  })
})
