import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import PendingApprovalsPage from './PendingApprovals'
import { listDeployments } from '../api/deployments'
import { useAuthStore } from '../stores/authStore'
import type { DeploymentRecord } from '../types/deployment'

vi.mock('../api/deployments', () => ({
  approveDeployment: vi.fn(),
  getDeploymentApproval: vi.fn(),
  listDeployments: vi.fn(),
  rejectDeployment: vi.fn(),
}))

const developer = { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' as const }

function makePendingRecord(): DeploymentRecord {
  return {
    id: 'd9',
    application_id: 'app-1',
    environment_id: 'env-1',
    image_tag: 'v2.0.0',
    status: 'pending_approval',
    description: '发版申请',
    operator: 'dev',
    started_at: null,
    finished_at: null,
    duration_seconds: null,
    argocd_application_name: 'order-service-prod',
    namespace: 'order-service',
    rollback_from: null,
    created_at: '2026-09-11T00:00:00Z',
    updated_at: '2026-09-11T00:00:00Z',
    application: { id: 'app-1', name: 'order-service' },
    environment: { id: 'env-1', name: 'prod' },
  }
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <PendingApprovalsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listDeployments).mockResolvedValue({
    items: [makePendingRecord()],
    total: 1,
  } as never)
})

async function openApprovalDrawer() {
  renderPage()
  // 点击审批行打开审批抽屉
  fireEvent.click(await screen.findByText('order-service'))
  await screen.findByRole('dialog')
}

function drawer() {
  return within(screen.getByRole('dialog'))
}

// F-11：审批「批准/拒绝」按钮消费后端 permissions（approvals:approve / approvals:reject）
describe('审批写操作按钮权限显隐', () => {
  it('无 approvals 权限时批准与拒绝按钮禁用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'approvals:view'])
    await openApprovalDrawer()
    const approve = drawer().getByRole('button', { name: /批\s*准/ })
    expect(approve).toBeDisabled()
    await waitFor(() => expect(drawer().getByRole('button', { name: /拒\s*绝|拒绝/ })).toBeDisabled())
  })

  it('有 approvals 权限时批准与拒绝按钮可用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore
      .getState()
      .setPermissions(['deployments:view', 'approvals:view', 'approvals:approve', 'approvals:reject'])
    await openApprovalDrawer()
    const approve = drawer().getByRole('button', { name: /批\s*准/ })
    await waitFor(() => expect(approve).not.toBeDisabled())
    await waitFor(() =>
      expect(drawer().getByRole('button', { name: /拒\s*绝|拒绝/ })).not.toBeDisabled(),
    )
  })
})
