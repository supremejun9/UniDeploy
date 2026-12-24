import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { fireEvent, render, screen } from '@testing-library/react'
import DeploymentDetailPanel from './DeploymentDetailPanel'
import { getDeploymentStatus } from '../../api/deployments'
import { useAuthStore } from '../../stores/authStore'
import type { DeploymentStatusResult } from '../../types/deployment'

vi.mock('../../api/deployments', () => ({
  cancelDeployment: vi.fn(),
  confirmDeploymentWrite: vi.fn(),
  getDeploymentApproval: vi.fn(),
  getDeploymentEvents: vi.fn().mockResolvedValue([]),
  getDeploymentPodLog: vi.fn().mockResolvedValue({ log: '' }),
  getDeploymentResources: vi.fn().mockResolvedValue([]),
  getDeploymentStatus: vi.fn(),
}))

function renderPanel(id = 'dep-1') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DeploymentDetailPanel deploymentId={id} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const baseResult: DeploymentStatusResult = {
  record: {
    id: 'dep-1',
    application_id: 'app-1',
    environment_id: 'env-1',
    image_tag: 'v2.4.0',
    gitops_image: 'harbor.example.com/team/pay-core:v2.4.0',
    status: 'success',
    description: '发布支付网关优化',
    operator: 'alice',
    started_at: '2026-12-24T06:00:00Z',
    finished_at: '2026-12-24T06:01:20Z',
    duration_seconds: 80,
    argocd_application_name: 'pay-core-uat',
    namespace: 'payment',
    rollback_from: null,
    pipeline_run_id: 'run-99887766',
    created_at: '2026-12-24T06:00:00Z',
    updated_at: '2026-12-24T06:01:20Z',
    application: { id: 'app-1', name: 'pay-core' },
    environment: { id: 'env-1', name: 'uat' },
  },
  approval: {
    id: 'appr-1',
    deployment_id: 'dep-1',
    status: 'approved',
    approvers: ['ops-lead'],
    approved_by: 'ops-lead',
    rejected_by: null,
    comment: '核验变更无误，放行',
    expires_at: '2026-12-26T06:00:00Z',
    created_at: '2026-12-24T05:55:00Z',
  },
  snapshot: {
    captured_at: '2026-12-24T06:01:20Z',
    final_status: 'success',
    namespace: 'payment',
    argocd_health: 'Healthy',
    argocd_sync: 'Synced',
    sync_revision: 'abcdef1234567890',
    desired_replicas: 2,
    ready_replicas: 2,
    available_replicas: 2,
    pods: [
      {
        name: 'pay-core-7b8c9d-abcde',
        status: 'Running',
        restarts: 0,
        start_time: '2026-12-24T06:00:40Z',
        containers: [
          { name: 'pay-core', image: 'harbor.example.com/team/pay-core:v2.4.0', ready: true, restarts: 0, state: 'Running' },
        ],
      },
    ],
    events: [
      {
        first_seen: '2026-12-24T06:00:45Z',
        last_seen: '2026-12-24T06:00:45Z',
        type: 'Normal',
        reason: 'Started',
        message: 'Started container pay-core',
        count: 1,
        object_name: 'pay-core-7b8c9d-abcde',
      },
    ],
    pod_logs: [
      {
        pod: 'pay-core-7b8c9d-abcde',
        container: 'pay-core',
        previous: false,
        tail_lines: 150,
        log: '2026-12-24 06:00:46 INFO server listening on :8080\n',
      },
    ],
    resources: [
      { kind: 'Deployment', name: 'pay-core', namespace: 'payment', health: 'Healthy' },
    ],
  },
  argocd: { health: 'Healthy', sync: 'Synced' },
  resources: [{ group: 'apps', kind: 'Deployment', name: 'pay-core', namespace: 'payment', health: 'Healthy' }],
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' })
  useAuthStore.getState().setPermissions(['deployments:view'])
})

describe('DeploymentDetailPanel 发布终态快照与审批审计', () => {
  it('存在发布终态快照时默认展示当时 Pod 状态、支持切换当时容器日志并展示审批审计与来源流水线', async () => {
    vi.mocked(getDeploymentStatus).mockResolvedValue(baseResult)
    renderPanel()

    expect(await screen.findByTestId('deployment-snapshot-section')).toBeInTheDocument()
    expect(screen.getByText('pay-core-7b8c9d-abcde')).toBeInTheDocument()
    expect(screen.getByTestId('deployment-approval-audit')).toHaveTextContent('ops-lead')
    expect(screen.getByTestId('deployment-approval-audit')).toHaveTextContent('核验变更无误，放行')
    expect(screen.getByRole('link', { name: /#run-9988/ })).toHaveAttribute(
      'href',
      '/pipelines/dag-runs/run-99887766',
    )

    fireEvent.click(screen.getByRole('tab', { name: /当时容器日志/ }))
    expect(await screen.findByText(/server listening on :8080/)).toBeInTheDocument()

    // 切至实时视图后可随时看到当前集群实时状态
    fireEvent.click(screen.getByText('当前集群实时状态'))
    expect(await screen.findByText(/ArgoCD 实时资源树/)).toBeInTheDocument()
  })

  it('无快照的历史记录明确提示当前展示的是集群实时状态', async () => {
    vi.mocked(getDeploymentStatus).mockResolvedValue({ ...baseResult, snapshot: null })
    renderPanel()

    expect(await screen.findByText(/早于发布快照上线/)).toBeInTheDocument()
    expect(screen.queryByTestId('deployment-snapshot-section')).not.toBeInTheDocument()
  })
})
