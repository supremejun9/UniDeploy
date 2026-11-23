import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen } from '@testing-library/react'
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

function renderList(records: DeploymentRecord[]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DeploymentReleaseList records={records} loading={false} />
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
  it('成功记录展示耗时并提供部署详情与回滚入口', () => {
    renderList([makeRecord({})])
    expect(screen.getByText('v1.2.3')).toBeInTheDocument()
    expect(screen.getByText('耗时：1m')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /查看部署详情/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /回滚到此版本/ })).toBeInTheDocument()
  })

  it('失败记录展示原因并提供重试入口', () => {
    renderList([makeRecord({ status: 'failed', description: 'ImagePullBackOff', duration_seconds: 45 })])
    expect(screen.getByText(/原因：ImagePullBackOff/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /重试/ })).toBeInTheDocument()
  })

  it('回滚确认弹窗提交原因后调用 rollbackDeployment', async () => {
    const user = (await import('@testing-library/user-event')).default
    renderList([makeRecord({})])
    await user.setup().click(screen.getByRole('button', { name: /回滚到此版本/ }))
    await user.setup().type(await screen.findByLabelText('回滚原因'), '内存泄漏回退')
    await user.setup().click(screen.getByRole('button', { name: '确认回滚' }))
    await vi.waitFor(() =>
      expect(rollbackDeployment).toHaveBeenCalledWith('d1', '内存泄漏回退'),
    )
  })
})
