import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DeploymentDetailPanel from './DeploymentDetailPanel'
import {
  abortCanary,
  getDeploymentDiagnosis,
  getDeploymentStatus,
  promoteCanary,
} from '../../api/deployments'
import { useAuthStore } from '../../stores/authStore'
import type { DeploymentStatusResult } from '../../types/deployment'

vi.mock('../../api/deployments', () => ({
  abortCanary: vi.fn(),
  cancelDeployment: vi.fn(),
  confirmDeploymentWrite: vi.fn(),
  getDeploymentApproval: vi.fn(),
  getDeploymentDiagnosis: vi.fn(),
  getDeploymentEvents: vi.fn().mockResolvedValue([]),
  getDeploymentPodLog: vi.fn().mockResolvedValue({ log: '' }),
  getDeploymentResources: vi.fn().mockResolvedValue([]),
  getDeploymentStatus: vi.fn(),
  promoteCanary: vi.fn(),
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

  it('Batch 3：展示失败根因诊断、5 分钟观察期告警徽标，并支持重新诊断', async () => {
    const user = userEvent.setup()
    vi.mocked(getDeploymentStatus).mockResolvedValue({
      ...baseResult,
      snapshot: null,
      record: {
        ...baseResult.record,
        status: 'failed',
        post_watch_status: 'alerted',
        post_watch_message: '容器在上线后 2 分钟内触发 OOMKilled',
        diagnosis: {
          category: 'oom',
          summary: '主容器因超出内存上限 512Mi 被 OOMKilled（Exit Code 137）',
          evidence: 'Last State: Terminated Reason: OOMKilled Exit Code: 137',
          suggestion: '建议将内存 limit 调整至 1Gi 并检查堆内存参数',
          diagnosed_at: '2026-12-25T10:00:00Z',
        },
      },
    })
    vi.mocked(getDeploymentDiagnosis).mockResolvedValue({
      category: 'crash',
      summary: '应用启动失败：缺少数据库环境变量',
      evidence: 'fatal: missing DB_DSN',
      suggestion: '请检查加密 Secret 配置',
      diagnosed_at: '2026-12-25T10:02:00Z',
    })

    renderPanel()

    const alert = await screen.findByTestId('deployment-diagnosis-alert')
    expect(alert).toHaveTextContent('一句话根因诊断')
    expect(screen.getByTestId('diagnosis-category-tag')).toHaveTextContent('OOM 内存溢出')
    expect(alert).toHaveTextContent('主容器因超出内存上限 512Mi 被 OOMKilled')

    // 5 分钟上线观察告警标签与横幅
    expect(screen.getByTestId('post-watch-badge')).toHaveTextContent('观察期异常告警')
    expect(screen.getByTestId('post-watch-alert')).toHaveTextContent('容器在上线后 2 分钟内触发 OOMKilled')

    // 点击重新诊断刷新结果
    await user.click(within(alert).getByRole('button', { name: /重新诊断/ }))
    await waitFor(() => expect(getDeploymentDiagnosis).toHaveBeenCalledWith('dep-1'))
    expect(await screen.findByText('进程崩溃')).toBeInTheDocument()
  })

  it('Batch 3：金丝雀验证中展示「全量放行」与「中止回退」操作横幅', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:create'])
    vi.mocked(getDeploymentStatus).mockResolvedValue({
      ...baseResult,
      snapshot: null,
      record: {
        ...baseResult.record,
        status: 'success',
        canary_enabled: true,
        canary_status: 'verifying',
        canary_workload_name: 'pay-core-canary',
        post_watch_status: 'watching',
      },
    })
    vi.mocked(promoteCanary).mockResolvedValue({
      canary_record: { ...baseResult.record, canary_status: 'promoted' },
      rollout_deployment: { ...baseResult.record, id: 'dep-rollout-2' },
    })
    vi.mocked(abortCanary).mockResolvedValue({
      canary_record: { ...baseResult.record, canary_status: 'aborted' },
    })

    renderPanel()

    const banner = await screen.findByTestId('canary-verification-banner')
    expect(banner).toHaveTextContent('pay-core-canary')
    expect(screen.getByTestId('post-watch-badge')).toHaveTextContent('观察中')

    // 全量放行
    await user.click(within(banner).getByRole('button', { name: /全量放行/ }))
    const pop1 = document.querySelector('.ant-popconfirm-buttons') as HTMLElement
    await user.click(within(pop1).getByRole('button', { name: /确认全量放行/ }))
    await waitFor(() => expect(promoteCanary).toHaveBeenCalledWith('dep-1'))

    // 中止回退
    await user.click(within(banner).getByRole('button', { name: /中止回退/ }))
    const pops = document.querySelectorAll('.ant-popconfirm-buttons')
    await user.click(within(pops[pops.length - 1] as HTMLElement).getByRole('button', { name: /确认中止/ }))
    await waitFor(() => expect(abortCanary).toHaveBeenCalledWith('dep-1'))
  })
})
