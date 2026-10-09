import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { render, screen, fireEvent } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DeploymentHistoryPage from './DeploymentHistory'
import { listDeployments } from '../api/deployments'
import { listAllApplications } from '../api/applications'
import { listEnvironments } from '../api/environments'
import { useAuthStore } from '../stores/authStore'
import type { DeploymentRecord } from '../types/deployment'

vi.mock('../api/deployments', () => ({
  listDeployments: vi.fn(),
  rollbackDeployment: vi.fn(),
}))
vi.mock('../api/applications', () => ({ listAllApplications: vi.fn() }))
vi.mock('../api/environments', () => ({ listEnvironments: vi.fn() }))

const developer = { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' as const }

function makeSuccessRecord(): DeploymentRecord {
  return {
    id: 'd1',
    application_id: 'app-1',
    environment_id: 'env-1',
    image_tag: 'v1.2.3',
    status: 'success',
    description: '',
    operator: 'dev',
    started_at: '2026-09-11T00:00:00Z',
    finished_at: '2026-09-11T00:01:00Z',
    duration_seconds: 60,
    argocd_application_name: 'order-service-dev',
    namespace: 'order-service',
    rollback_from: null,
    created_at: '2026-09-11T00:00:00Z',
    application: { id: 'app-1', name: 'order-service' },
    environment: { id: 'env-1', name: 'dev' },
  }
}

function DetailURL() {
  const location = useLocation()
  return (
    <div>
      {location.pathname}
      {location.search}
    </div>
  )
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/deployments/history']}>
        <Routes>
          <Route path="/deployments/history" element={<DeploymentHistoryPage />} />
          <Route path="/deployments" element={<DetailURL />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listAllApplications).mockResolvedValue([])
  vi.mocked(listEnvironments).mockResolvedValue([])
  vi.mocked(listDeployments).mockResolvedValue({
    items: [makeSuccessRecord()],
    total: 1,
  } as never)
})

// F-11：部署历史「回滚」按钮消费后端 permissions（deployments:rollback）
describe('部署历史回滚按钮权限显隐', () => {
  it.each([
    'pending',
    'running',
    'pending_approval',
    'approved',
    'failed',
    'success',
    'rollback',
    'rejected',
  ] as const)('%s 状态仍可打开对应部署详情', async (status) => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view'])
    vi.mocked(listDeployments).mockResolvedValue({
      items: [{ ...makeSuccessRecord(), status }],
      total: 1,
    } as never)
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: /详\s*情/ }, { timeout: 5000 }))
    expect(await screen.findByText('/deployments?deployment=d1')).toBeInTheDocument()
  })
  it('无 deployments:rollback 权限时按钮禁用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /回滚到此版本/ }, { timeout: 5000 })
    expect(btn).toBeDisabled()
  })

  it('有 deployments:rollback 权限时按钮可用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback'])
    renderPage()
    const btn = await screen.findByRole('button', { name: /回滚到此版本/ }, { timeout: 5000 })
    expect(btn).not.toBeDisabled()
  })

  it('环境软删后显示「环境已删除」而非裸 UUID,namespace 列回退应用名', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback'])
    const record: DeploymentRecord = {
      ...makeSuccessRecord(),
      environment: null,
      namespace: '',
    }
    vi.mocked(listDeployments).mockResolvedValue({ items: [record], total: 1 } as never)
    renderPage()
    expect(await screen.findByText('环境已删除')).toBeInTheDocument()
    expect(screen.queryByText('env-1')).not.toBeInTheDocument()
    // 旧记录 namespace 空串 → 回退应用名
    expect(screen.getAllByText('order-service').length).toBeGreaterThan(0)
  })

  it('接管应用的回滚按钮禁用并提示 GitOps 管理', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback'])
    const record: DeploymentRecord = {
      ...makeSuccessRecord(),
      application: { id: 'app-1', name: 'order-service', takeover: { status: 'registered' } },
    }
    vi.mocked(listDeployments).mockResolvedValue({ items: [record], total: 1 } as never)
    renderPage()
    const btn = await screen.findByRole('button', { name: /回滚到此版本/ }, { timeout: 5000 })
    expect(btn).toBeDisabled()
    // DisabledWithReason 用 antd Tooltip 承载原因，悬停后渲染到 DOM
    fireEvent.mouseEnter(btn.closest('span')!)
    expect(await screen.findByText(/GitOps 管理/)).toBeInTheDocument()
  })
})
