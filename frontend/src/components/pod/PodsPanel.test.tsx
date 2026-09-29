import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import PodsPanel from './PodsPanel'
import { listApplicationPods } from '../../api/pods'
import { listEnvironments } from '../../api/environments'
import { useAuthStore } from '../../stores/authStore'
import type { Environment } from '../../types/environment'
import type { PodSummary } from '../../types/pod'

vi.mock('../../api/pods', () => ({
  listApplicationPods: vi.fn(),
  getPodLogs: vi.fn(),
  runNetworkTest: vi.fn(),
}))
vi.mock('../../api/environments', () => ({ listEnvironments: vi.fn() }))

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

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().logout()
  vi.mocked(listEnvironments).mockResolvedValue([makeEnv('prod', true), makeEnv('dev', false)])
  vi.mocked(listApplicationPods).mockResolvedValue([makePod('web-prod', 'prod'), makePod('web-dev', 'dev')])
})

describe('PodsPanel 操作按钮权限与环境显隐', () => {
  it('developer 无 pods 权限:网络测试禁用提示 pods:exec,prod 日志/Shell 禁用,dev 可点', async () => {
    useAuthStore.getState().setAuth(developerUser)
    useAuthStore.getState().setPermissions(['applications:view'])
    const user = userEvent.setup()
    renderPanel()
    await waitFor(() => expect(screen.getByText('web-prod')).toBeInTheDocument())

    const prodRow = rowOf('web-prod')
    const devRow = rowOf('web-dev')

    // prod 行：日志/Shell 禁用，hover 经承接 span 出现权限提示
    // antd 对两字按钮文案插空格（「日 志」），name 用正则匹配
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

    // dev 行：登录即可操作
    expect(within(devRow).getByRole('button', { name: /日\s*志/ })).not.toBeDisabled()
    expect(within(devRow).getByRole('button', { name: /Shell/ })).not.toBeDisabled()

    // 网络测试全局要求 pods:exec，与生产标记无关
    const prodNettest = within(prodRow).getByRole('button', { name: /网络测试/ })
    const devNettest = within(devRow).getByRole('button', { name: /网络测试/ })
    expect(prodNettest).toBeDisabled()
    expect(devNettest).toBeDisabled()
    await user.hover(prodNettest.parentElement as HTMLElement)
    expect(await screen.findByText(/网络测试需要 pods:exec/)).toBeInTheDocument()
  })

  it('持有 pods:logs/pods:exec 时三按钮全部可点', async () => {
    useAuthStore.getState().setAuth(developerUser)
    useAuthStore.getState().setPermissions(['applications:view', 'pods:logs', 'pods:exec'])
    renderPanel()
    await waitFor(() => expect(screen.getByText('web-prod')).toBeInTheDocument())

    for (const podName of ['web-prod', 'web-dev']) {
      const row = rowOf(podName)
      expect(within(row).getByRole('button', { name: /日\s*志/ })).not.toBeDisabled()
      expect(within(row).getByRole('button', { name: /Shell/ })).not.toBeDisabled()
      expect(within(row).getByRole('button', { name: /网络测试/ })).not.toBeDisabled()
    }
  })
})
