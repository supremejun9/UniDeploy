import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DeploymentReleaseList from './DeploymentReleaseList'
import { rollbackDeployment } from '../../api/deployments'
import { useAuthStore } from '../../stores/authStore'
import type { DeploymentRecord } from '../../types/deployment'

vi.mock('../../api/deployments', () => ({
  rollbackDeployment: vi.fn(async () => ({ id: 'd-new' })),
  createDeployment: vi.fn(),
  extractWorkloadChangeDetail: vi.fn(() => null),
}))

const admin = { id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' as const }

function makeRecord(patch: Partial<DeploymentRecord>): DeploymentRecord {
  return {
    id: 'd1',
    application_id: 'app-1',
    environment_id: 'env-1',
    image_tag: 'v1.2.3',
    status: 'success',
    description: '',
    operator: 'admin',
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
    ...patch,
  }
}

function renderList(
  records: DeploymentRecord[],
  extra: Partial<{
    total: number
    error: boolean
    onRetry: () => void
    stale: boolean
  }> = {},
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DeploymentReleaseList records={records} loading={false} {...extra} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth(admin)
  useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback', 'deployments:create'])
})

describe('应用详情部署历史 Tab', () => {
  it('成功记录展示耗时，操作收进更多菜单（详情与回滚）', async () => {
    const user = userEvent.setup()
    renderList([makeRecord({})])
    expect(screen.getByText('v1.2.3')).toBeInTheDocument()
    expect(screen.getByText('· 1m')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    expect(await screen.findByRole('menuitem', { name: /查看部署详情/ })).toBeInTheDocument()
    expect(screen.getByRole('menuitem', { name: /回滚到此版本/ })).toBeInTheDocument()
  })

  it('失败记录直接显示详情入口，展开后展示原因并提供重试入口', async () => {
    const user = userEvent.setup()
    renderList([makeRecord({ status: 'failed', description: 'ImagePullBackOff', duration_seconds: 45 })])
    expect(screen.getByRole('button', { name: '详情' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '展开失败详情' }))
    expect(screen.getByText(/原因：ImagePullBackOff/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /重试/ })).toBeInTheDocument()
  })

  it('服务端总数大于当前页时提示只展示最近 N 条', () => {
    renderList([makeRecord({}), makeRecord({ id: 'd2' })], { total: 12 })
    expect(screen.getByText('共 12 条，展示最近 2 条')).toBeInTheDocument()
  })

  it('总数未超过当前页时展示完整计数', () => {
    renderList([makeRecord({}), makeRecord({ id: 'd2' })], { total: 2 })
    expect(screen.getByText('共 2 条')).toBeInTheDocument()
  })

  it('加载失败展示错误与重试，不伪装成空记录', async () => {
    const user = (await import('@testing-library/user-event')).default
    const onRetry = vi.fn()
    renderList([], { error: true, onRetry })
    expect(screen.getByText('部署记录加载失败')).toBeInTheDocument()
    expect(screen.queryByText('该应用还没有部署记录')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /重\s?试/ }))
    expect(onRetry).toHaveBeenCalled()
  })

  it('占位数据标注上一环境', () => {
    renderList([makeRecord({})], { stale: true })
    expect(screen.getByText(/切换环境中，以下为上一环境数据/)).toBeInTheDocument()
  })

  it('回滚确认弹窗提交原因后调用 rollbackDeployment', async () => {
    const user = userEvent.setup()
    renderList([makeRecord({})])
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    await user.click(await screen.findByRole('menuitem', { name: /回滚到此版本/ }))
    await user.type(await screen.findByLabelText('回滚原因'), '内存泄漏回退')
    await user.click(screen.getByRole('button', { name: '确认回滚' }))
    await vi.waitFor(() =>
      expect(rollbackDeployment).toHaveBeenCalledWith('d1', '内存泄漏回退'),
    )
  })
})
