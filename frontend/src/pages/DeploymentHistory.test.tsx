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
  localStorage.removeItem('unideploy-records-view')
  vi.mocked(listApplicationOptions).mockResolvedValue([])
  vi.mocked(listEnvironments).mockResolvedValue([])
  vi.mocked(listDeployments).mockResolvedValue({
    items: [makeSuccessRecord()],
    total: 1,
  } as never)
})

/** 卡片视图用例：读写偏好键强制进入卡片形态（桌面端默认为表格视图） */
function useCardsView() {
  localStorage.setItem('unideploy-records-view', 'cards')
}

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
    useCardsView()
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
      // 直接点击「详情」按钮进入部署详情
      await user.click(await screen.findByRole('button', { name: '详情' }, { timeout: 5000 }))
    }
    expect(await screen.findByText('/deployments/d1')).toBeInTheDocument()
  })
  it('无 deployments:rollback 权限时回滚按钮禁用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view'])
    useCardsView()
    renderPage()
    const btn = await screen.findByRole('button', { name: /回\s*滚/ }, { timeout: 5000 })
    expect(btn).toBeDisabled()
  })

  it('有 deployments:rollback 权限时回滚按钮可用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback'])
    useCardsView()
    renderPage()
    const btn = await screen.findByRole('button', { name: /回\s*滚/ }, { timeout: 5000 })
    expect(btn).toBeEnabled()
  })

  it('反向时间范围提示校验错误且不发送列表请求', async () => {
    useAuthStore.getState().setAuth(developer, ['deployments:view'])
    renderPage('/deployments/history?start_time=2026-11-20T08:00:00Z&end_time=2026-11-19T08:00:00Z')
    expect(await screen.findByRole('alert')).toHaveTextContent('结束时间不能早于开始时间')
    expect(screen.getByLabelText('开始时间')).toBeVisible()
    expect(listDeployments).not.toHaveBeenCalled()
  })

  it('表格视图：记录没有应用名称时优先从应用选项补齐，再回退「已删除应用」+ 短 ID', async () => {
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
    // 应用名缺失：展示「已删除应用 + 8 位短 ID」，完整 ID 收进 title（不裸露 UUID）
    expect(await screen.findByText('已删除应用 11111111')).toHaveAttribute('title', missingId)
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

  it('有回滚权限时表格视图 success 记录直接展示可用回滚按钮', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback'])
    const record: DeploymentRecord = {
      ...makeSuccessRecord(),
      application: { id: 'app-1', name: 'order-service' },
    }
    vi.mocked(listDeployments).mockResolvedValue({ items: [record], total: 1 } as never)
    renderPage()
    const button = await screen.findByRole('button', { name: /回滚/ }, { timeout: 5000 })
    expect(button).toBeEnabled()
  })

  it('无回滚权限时表格视图 success 记录不展示回滚按钮', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view'])
    renderPage()
    expect(await screen.findByRole('button', { name: '详情' }, { timeout: 5000 })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /回滚/ })).not.toBeInTheDocument()
  })

  it('表格视图详情入口跳转部署详情页', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view'])
    renderPage()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: '详情' }, { timeout: 5000 }))
    expect(await screen.findByText('/deployments/d1')).toBeInTheDocument()
  })

  it('表格视图渲染观察期状态与金丝雀标签，且观察中记录触发自动刷新指示', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view'])
    vi.mocked(listDeployments).mockResolvedValue({
      items: [
        {
          ...makeSuccessRecord(),
          post_watch_status: 'watching',
          canary_enabled: true,
        },
      ],
      total: 1,
    } as never)
    renderPage()
    expect(await screen.findByTestId('post-watch-badge')).toHaveTextContent('观察中')
    expect(screen.getByText('金丝雀')).toBeInTheDocument()
    expect(screen.getByText('自动刷新')).toBeInTheDocument()
  })
})

// 卡片/表格视图切换（与构建记录共用偏好键）
describe('部署记录视图切换', () => {
  it('默认表格视图，切换卡片后持久化偏好', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view'])
    renderPage()
    const user = userEvent.setup()
    // 桌面端默认表格：antd Table 渲染列头与行内详情按钮
    expect(await screen.findByRole('columnheader', { name: '应用 / 版本' }, { timeout: 5000 })).toBeInTheDocument()
    expect(localStorage.getItem('unideploy-records-view')).toBeNull()
    await user.click(screen.getByText('卡片'))
    expect(await screen.findByRole('button', { name: /回\s*滚/ }, { timeout: 5000 })).toBeInTheDocument()
    expect(document.querySelector('.ud-deploy-trow')).not.toBeNull()
    expect(document.querySelector('.ud-deploy-card')).not.toBeNull()
    expect(screen.queryByRole('columnheader', { name: '应用 / 版本' })).toBeNull()
    expect(localStorage.getItem('unideploy-records-view')).toBe('cards')
  })
})
