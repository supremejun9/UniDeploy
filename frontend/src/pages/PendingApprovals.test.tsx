import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import PendingApprovalsPage from './PendingApprovals'
import { getDeploymentApproval, listDeployments } from '../api/deployments'
import { approveNodeApproval, listPipelineApprovals, rejectNodeApproval } from '../api/pipelines'
import { useAuthStore } from '../stores/authStore'
import type { DeploymentApproval, DeploymentRecord } from '../types/deployment'
import type { PipelineApprovalItem } from '../types/pipeline'

vi.mock('../api/deployments', () => ({
  approveDeployment: vi.fn(),
  getDeploymentApproval: vi.fn(),
  listDeployments: vi.fn(),
  rejectDeployment: vi.fn(),
}))

vi.mock('../api/pipelines', () => ({
  listPipelineApprovals: vi.fn(),
  approveNodeApproval: vi.fn(),
  rejectNodeApproval: vi.fn(),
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
    operator: 'alice',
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
  vi.mocked(listPipelineApprovals).mockResolvedValue({
    items: [],
    total: 0,
    page: 1,
    page_size: 50,
  })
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

  it('职责分离（SoD）：申请人本人不能批准自己发起的部署，但可拒绝', async () => {
    vi.mocked(listDeployments).mockResolvedValue({
      items: [{ ...makePendingRecord(), operator: 'dev' }],
      total: 1,
    } as never)
    useAuthStore.getState().setAuth(developer)
    useAuthStore
      .getState()
      .setPermissions(['deployments:view', 'approvals:view', 'approvals:approve', 'approvals:reject'])
    await openApprovalDrawer()
    expect(drawer().getByRole('button', { name: /批\s*准/ })).toBeDisabled()
    expect(drawer().getByRole('button', { name: /拒\s*绝|拒绝/ })).not.toBeDisabled()
  })
})

// 已处理（拒绝/通过）的审批不再显示剩余时间倒计时
describe('已处理审批不显示倒计时', () => {
  it('已拒绝的审批详情显示处理时间而非剩余时间', async () => {
    const record = { ...makePendingRecord(), status: 'rejected' as const }
    vi.mocked(listDeployments).mockResolvedValue({ items: [record], total: 1 } as never)
    const approval: DeploymentApproval = {
      id: 'a1',
      deployment_id: 'd9',
      status: 'rejected',
      approvers: ['admin'],
      approved_by: null,
      rejected_by: 'admin',
      comment: '不符合发布窗口',
      expires_at: new Date(Date.now() + 3600_000).toISOString(),
      created_at: '2026-09-11T00:00:00Z',
    }
    vi.mocked(getDeploymentApproval).mockResolvedValue(approval)
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'approvals:view'])
    await openApprovalDrawer()
    await waitFor(() => expect(drawer().getByText('处理时间')).toBeInTheDocument())
    expect(drawer().getByText(/2026-09-11 0[08]:00/)).toBeInTheDocument()
    expect(drawer().queryByText('剩余时间')).not.toBeInTheDocument()
    expect(drawer().queryByText('内需处理')).not.toBeInTheDocument()
  })
})

describe('审批列表加载失败错误态', () => {
  it('接口失败展示错误告警与重试入口，不误显示无审批空态；重试成功后恢复列表', async () => {
    vi.mocked(listDeployments).mockRejectedValueOnce(new Error('network down'))
    renderPage()
    expect(await screen.findByText('审批列表加载失败')).toBeInTheDocument()
    expect(screen.queryByText(/暂无.*的审批记录/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }))
    expect(await screen.findByText('order-service')).toBeInTheDocument()
  })
})

describe('已通过 Tab 查询与抽屉状态展示', () => {
  it('切到「已通过」Tab 使用 approval_status=approved，且部署已流转 success 时抽屉仍显示已通过', async () => {
    const approvedAndSucceeded = { ...makePendingRecord(), status: 'success' as const }
    vi.mocked(listDeployments).mockImplementation(async (params) => {
      if (params.approval_status === 'approved') {
        return { items: [approvedAndSucceeded], total: 1 } as never
      }
      return { items: [], total: 0 } as never
    })
    const approval: DeploymentApproval = {
      id: 'a2',
      deployment_id: 'd9',
      status: 'approved',
      approvers: ['admin'],
      approved_by: 'admin',
      rejected_by: null,
      comment: '核对无误',
      expires_at: new Date(Date.now() + 3600_000).toISOString(),
      created_at: '2026-09-11T00:00:00Z',
    }
    vi.mocked(getDeploymentApproval).mockResolvedValue(approval)
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'approvals:view', 'approvals:approve', 'approvals:reject'])

    renderPage()
    fireEvent.click(screen.getByRole('tab', { name: '已通过' }))
    await waitFor(() =>
      expect(listDeployments).toHaveBeenCalledWith({ approval_status: 'approved', page: 1, page_size: 50 }),
    )
    fireEvent.click(await screen.findByText('order-service'))
    await screen.findByRole('dialog')
    await waitFor(() => expect(drawer().getByText('已通过')).toBeInTheDocument())
    expect(drawer().queryByText('已拒绝')).not.toBeInTheDocument()
    expect(drawer().queryByRole('button', { name: /批\s*准/ })).not.toBeInTheDocument()
  })
})

describe('S4：统一审批中心纳入 DAG 流水线审批节点', () => {
  it('展示流水线审批单并支持在待审批中心直接批准', async () => {
    const pipelineItem: PipelineApprovalItem = {
      id: 'pa-1',
      run_id: 'run-9',
      node_run_id: 'nr-3',
      attempt: 2,
      status: 'pending',
      approvers: ['admin', 'ops'],
      approved_by: null,
      rejected_by: null,
      comment: null,
      expires_at: new Date(Date.now() + 7200_000).toISOString(),
      created_at: '2026-12-17T01:00:00Z',
      updated_at: '2026-12-17T01:00:00Z',
      application_id: 'app-2',
      application_name: 'payment-api',
      node_name: 'prod-gate',
      triggered_by: 'alice',
      run_status: 'running',
    }
    vi.mocked(listDeployments).mockResolvedValue({ items: [], total: 0 } as never)
    vi.mocked(listPipelineApprovals).mockResolvedValue({
      items: [pipelineItem],
      total: 1,
      page: 1,
      page_size: 50,
    })
    vi.mocked(approveNodeApproval).mockResolvedValue({ ...pipelineItem, status: 'approved' })
    useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
    useAuthStore.getState().setPermissions(['deployments:view', 'approvals:view', 'approvals:approve', 'approvals:reject'])

    renderPage()
    expect(await screen.findByText('payment-api')).toBeInTheDocument()
    expect(screen.getByText('prod-gate')).toBeInTheDocument()
    expect(screen.getByText('流水线审批')).toBeInTheDocument()

    // 行内直接点击批准 → 弹窗确认 → 调用 approveNodeApproval
    fireEvent.click(screen.getByRole('button', { name: /批\s*准/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: /确认批准/ }))
    await waitFor(() =>
      expect(approveNodeApproval).toHaveBeenCalledWith('run-9', 'nr-3', 2, undefined),
    )
    expect(rejectNodeApproval).not.toHaveBeenCalled()
  })

  it('部署审批接口失败且流水线审批有数据时仍展示部署错误横幅，且取消审批弹窗不关闭详情抽屉', async () => {
    const pipelineItem = {
      id: 'pa-2',
      run_id: 'run-10',
      node_run_id: 'nr-4',
      attempt: 1,
      status: 'pending' as const,
      approvers: ['admin'],
      approved_by: null,
      rejected_by: null,
      comment: null,
      expires_at: new Date(Date.now() + 3600_000).toISOString(),
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
      application_id: 'app-2',
      application_name: 'billing-api',
      node_name: 'prod-gate',
      triggered_by: 'alice',
      run_status: 'running' as const,
    }
    vi.mocked(listDeployments).mockRejectedValue(new Error('deploy api down'))
    vi.mocked(listPipelineApprovals).mockResolvedValue({
      items: [pipelineItem],
      total: 1,
      page: 1,
      page_size: 50,
    })
    useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
    useAuthStore.getState().setPermissions(['deployments:view', 'approvals:view', 'approvals:approve', 'approvals:reject'])

    renderPage()
    expect(await screen.findByText('billing-api')).toBeInTheDocument()
    expect(await screen.findByText(/部署审批列表加载失败/)).toBeInTheDocument()

    // 打开流水线审批详情抽屉 → 点拒绝 → 取消弹窗，抽屉应保持打开
    fireEvent.click(screen.getByText('billing-api'))
    const drawerTitle = await screen.findByText(/流水线审批 · billing-api/)
    expect(drawerTitle).toBeInTheDocument()
    const drawer = drawerTitle.closest('.ant-drawer-content') as HTMLElement
    fireEvent.click(within(drawer).getByRole('button', { name: /拒\s*绝/ }))
    const modalTitle = await screen.findByText('拒绝流水线节点')
    const modal = modalTitle.closest('.ant-modal-content') as HTMLElement
    fireEvent.click(within(modal).getByRole('button', { name: /取\s*消/ }))
    expect(screen.getByText(/流水线审批 · billing-api/)).toBeInTheDocument()
  })

  it('S13：列表倒计时对齐真实 approval.expires_at 并区分 4h SLA 预警；无部署权限隐藏空态控制台 CTA', async () => {
    const oldCreatedAt = new Date(Date.now() - 6 * 3600_000).toISOString()
    const expiresIn42h = new Date(Date.now() + 42 * 3600_000).toISOString()
    vi.mocked(listDeployments).mockResolvedValue({
      items: [{ ...makePendingRecord(), created_at: oldCreatedAt }],
      total: 1,
    } as never)
    vi.mocked(getDeploymentApproval).mockResolvedValue({
      id: 'a-real',
      deployment_id: 'd9',
      status: 'pending',
      approvers: ['admin'],
      approved_by: null,
      rejected_by: null,
      comment: null,
      expires_at: expiresIn42h,
      created_at: oldCreatedAt,
    })
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['approvals:view'])
    const { unmount } = renderPage()
    // 超过 4h 但距真实过期仍有 42h：显示 SLA 预警标签 + 真实过期剩余，不再误标「已超时」
    expect(await screen.findByText('已超 4h 响应 SLA')).toBeInTheDocument()
    expect((await screen.findAllByText(/距过期 1天/)).length).toBeGreaterThanOrEqual(1)
    expect(screen.queryByText('已超时')).not.toBeInTheDocument()
    unmount()

    // 空态且无 deployments:create 权限时，隐藏「前往部署控制台」按钮
    vi.mocked(listDeployments).mockResolvedValue({ items: [], total: 0 } as never)
    renderPage()
    expect(await screen.findByText('当前没有待审批的部署或流水线申请')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '前往部署控制台' })).not.toBeInTheDocument()
  })

  it('v2.0：识别配置变更单 change_type 徽章并在审批详情抽屉内嵌渲染 rendered_diff YAML Unified Diff', async () => {
    const configChangeRecord: DeploymentRecord = {
      ...makePendingRecord(),
      id: 'd-cfg-1',
      change_type: 'config',
      base_commit_sha: 'a1b2c3d4e5f6',
      pending_files: [{ path: 'envs/prod/order-service/kustomization.yaml' }],
      rendered_diff:
        '--- a/envs/prod/order-service/rendered.yaml\n+++ b/envs/prod/order-service/rendered.yaml\n@@ -10,3 +10,3 @@\n-  replicas: 2\n+  replicas: 4\n',
      description: '大促扩容至 4 副本',
    }
    vi.mocked(listDeployments).mockResolvedValue({
      items: [configChangeRecord],
      total: 1,
    } as never)
    useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
    useAuthStore.getState().setPermissions([
      'deployments:view',
      'approvals:view',
      'approvals:approve',
      'approvals:reject',
    ])

    await openApprovalDrawer()
    expect(screen.getAllByText('运行配额与配置').length).toBeGreaterThanOrEqual(2)
    const diffContainer = drawer().getByTestId('approval-rendered-diff')
    expect(diffContainer).toHaveTextContent('- replicas: 2')
    expect(diffContainer).toHaveTextContent('+ replicas: 4')
  })
})
