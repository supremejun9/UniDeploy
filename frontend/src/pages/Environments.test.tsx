import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import EnvironmentsPage from './Environments'
import {
  createEnvironment,
  deleteEnvironment,
  listEnvironments,
  testEnvironmentConnection,
  updateEnvironment,
} from '../api/environments'
import { useAuthStore } from '../stores/authStore'
import type { Environment } from '../types/environment'

vi.mock('../api/environments', () => ({
  listEnvironments: vi.fn(),
  createEnvironment: vi.fn(),
  updateEnvironment: vi.fn(),
  deleteEnvironment: vi.fn(),
  testEnvironmentConnection: vi.fn(),
}))

const developer = { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' as const }

function makeEnv(): Environment {
  return {
    id: 'env-1',
    name: 'dev',
    k8s_cluster_url: 'https://k8s.example.com',
    argocd_url: 'https://argo.example.com',
    registry_url: 'https://reg.example.com',
    is_active: true,
    require_approval: false,
    default_approvers: [],
    approval_steps_config: null,
    is_production: false,
    rollback_require_approval: false,
    last_connection_status: 'unknown',
    last_connection_at: null,
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-01T00:00:00Z',
    counts: { applications: 2, deployments: 3, active_deployments: 1, registered_takeovers: 1 },
  }
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <EnvironmentsPage />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listEnvironments).mockResolvedValue([makeEnv()])
})

describe('环境页关联统计展示', () => {
  it('列表渲染应用/部署统计与在途 Tag', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    expect(await screen.findByText('dev')).toBeInTheDocument()
    expect(await screen.findByText('2 应用 · 3 部署')).toBeInTheDocument()
    expect(screen.getByText('1 在途')).toBeInTheDocument()
  })

  it('无统计时显示占位符', async () => {
    const env = makeEnv()
    delete env.counts
    vi.mocked(listEnvironments).mockResolvedValue([env])
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    expect(await screen.findByText('dev')).toBeInTheDocument()
    expect(screen.getByText('-')).toBeInTheDocument()
  })

  it('有关联环境删除确认提示关联明细', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /删除/ })
    await user.click(btn)
    expect(await screen.findByText(/该环境存在 2 个应用 \/ 3 条部署 \/ 1 个接管绑定/)).toBeInTheDocument()
  })
})

describe('环境页写操作按 environments:manage 禁用', () => {
  it('仅有 view 权限时新建按钮禁用且悬浮提示 manage', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /新建环境/ })
    expect(btn).toBeDisabled()
    await user.hover(btn.closest('span')!)
    expect(await screen.findByText('需要 environments:manage 权限')).toBeInTheDocument()
  })

  it('仅有 view 权限时行内编辑/删除/测试连通均禁用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view'])
    renderPage()
    expect(await screen.findByRole('button', { name: /测试连通/ })).toBeDisabled()
    expect(screen.getByRole('button', { name: /编辑/ })).toBeDisabled()
    expect(screen.getByRole('button', { name: /删除/ })).toBeDisabled()
  })

  it('有 manage 权限时新建按钮可点并弹出表单', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /新建环境/ })
    expect(btn).not.toBeDisabled()
    await user.click(btn)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    expect(createEnvironment).not.toHaveBeenCalled()
  })

  it('有 manage 权限时行内按钮可用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['environments:view', 'environments:manage'])
    renderPage()
    expect(await screen.findByRole('button', { name: /测试连通/ })).not.toBeDisabled()
    expect(screen.getByRole('button', { name: /编辑/ })).not.toBeDisabled()
    expect(screen.getByRole('button', { name: /删除/ })).not.toBeDisabled()
  })
})

// 防止未使用导入告警：这些 mock 函数通过 vi.mock 生效
void deleteEnvironment
void updateEnvironment
void testEnvironmentConnection
