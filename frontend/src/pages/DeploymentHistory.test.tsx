import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DeploymentHistoryPage from './DeploymentHistory'
import { listDeployments } from '../api/deployments'
import { listApplicationOptions } from '../api/applications'
import { listEnvironments } from '../api/environments'
import { useAuthStore } from '../stores/authStore'
import type { DeploymentRecord } from '../types/deployment'

vi.mock('../api/deployments', () => ({
  listDeployments: vi.fn(),
  rollbackDeployment: vi.fn(),
  createDeployment: vi.fn(),
  extractWorkloadChangeDetail: vi.fn(() => null),
}))
vi.mock('../api/applications', () => ({ listApplicationOptions: vi.fn() }))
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
    updated_at: '2026-09-11T00:00:00Z',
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
      {location.hash}
    </div>
  )
}

function renderPage(initial = '/deployments/history') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initial]}>
        <Routes>
          <Route path="/deployments/history" element={<DeploymentHistoryPage />} />
          <Route path="/deployments" element={<DetailURL />} />
          <Route path="/deployments/:id" element={<DetailURL />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listApplicationOptions).mockResolvedValue([])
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
    const user = userEvent.setup()
    if (status === 'failed') {
      // 失败原因默认折叠，先展开再进入失败详情
      await user.click(await screen.findByRole('button', { name: /展开失败详情/ }, { timeout: 5000 }))
      await user.click(await screen.findByRole('button', { name: /查看失败详情/ }, { timeout: 5000 }))
    } else {
      // 常态记录操作收进「更多操作」下拉
      await user.click(await screen.findByRole('button', { name: '更多操作' }, { timeout: 5000 }))
      await user.click(await screen.findByRole('menuitem', { name: /查看部署详情/ }))
    }
    expect(await screen.findByText('/deployments/d1')).toBeInTheDocument()
  })
  it('无 deployments:rollback 权限时菜单项禁用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view'])
    renderPage()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: '更多操作' }, { timeout: 5000 }))
    const item = await screen.findByRole('menuitem', { name: /回滚到此版本/ })
    expect(item).toHaveAttribute('aria-disabled', 'true')
  })

  it('有 deployments:rollback 权限时菜单项可用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback'])
    renderPage()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: '更多操作' }, { timeout: 5000 }))
    const item = await screen.findByRole('menuitem', { name: /回滚到此版本/ })
    expect(item).not.toHaveAttribute('aria-disabled', 'true')
  })

  it('反向时间范围提示校验错误且不发送列表请求', async () => {
    useAuthStore.getState().setAuth(developer, ['deployments:view'])
    renderPage('/deployments/history?start_time=2026-11-20T08:00:00Z&end_time=2026-11-19T08:00:00Z')
    expect(await screen.findByRole('alert')).toHaveTextContent('结束时间不能早于开始时间')
    expect(screen.getByLabelText('开始时间')).toBeVisible()
    expect(listDeployments).not.toHaveBeenCalled()
  })

  it('记录没有应用名称时优先从应用选项补齐，再回退「已删除应用」+ 短 ID', async () => {
    useAuthStore.getState().setAuth(developer, ['deployments:view'])
    vi.mocked(listApplicationOptions).mockResolvedValue([{ id: 'app-1', name: '仍可读的应用名称' }])
    const missingId = '11111111-2222-3333-4444-555555555555'
    vi.mocked(listDeployments).mockResolvedValue({
      items: [
        { ...makeSuccessRecord(), application: null },
        { ...makeSuccessRecord(), id: 'd2', application_id: missingId, application: null },
      ],
      total: 2,
      page: 1,
      page_size: 10,
    })
    renderPage()
    expect(await screen.findByText(/已删除应用/)).toBeInTheDocument()
    expect(screen.getByText('11111111')).toHaveAttribute('title', missingId)
    expect(screen.getByText('仍可读的应用名称')).toBeInTheDocument()
    expect(screen.queryByText(missingId)).not.toBeInTheDocument()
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
    expect(await screen.findByText(/环境已删除/)).toBeInTheDocument()
    expect(screen.queryByText('env-1')).not.toBeInTheDocument()
    // 旧记录 namespace 空串 → 回退应用名
    expect(screen.getAllByText('order-service').length).toBeGreaterThan(0)
  })

  it('有回滚权限时回滚按钮可用（GitOps 改写 values 回滚）', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback'])
    const record: DeploymentRecord = {
      ...makeSuccessRecord(),
      application: { id: 'app-1', name: 'order-service' },
    }
    vi.mocked(listDeployments).mockResolvedValue({ items: [record], total: 1 } as never)
    renderPage()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: '更多操作' }, { timeout: 5000 }))
    const item = await screen.findByRole('menuitem', { name: /回滚到此版本/ })
    expect(item).not.toHaveAttribute('aria-disabled', 'true')
  })
})
