import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import BatchApplyTemplateModal from './BatchApplyTemplateModal'
import { listEnvironments } from '../../api/environments'
import { batchApplyPipelineTemplate, getPipelineTemplateBatchTargets } from '../../api/settings'
import type { Environment } from '../../types/environment'
import type { PipelineTemplate } from '../../types/setting'

vi.mock('../../api/environments', () => ({ listEnvironments: vi.fn() }))
vi.mock('../../api/settings', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api/settings')>()
  return {
    ...actual,
    getPipelineTemplateBatchTargets: vi.fn(),
    batchApplyPipelineTemplate: vi.fn(),
  }
})

const k8sTemplate: PipelineTemplate = {
  id: 'tmpl-k8s-1',
  name: 'K8s 标准发布',
  scene: 'standard_k8s',
  target_env_type: 'gitops',
  description: '源码克隆 → BuildKit → ArgoCD 部署',
  version: 2,
  is_builtin: true,
  is_active: true,
  nodes: [
    { node_name: 'clone-1', node_type: 'git_clone', depends_on: [], config: {} },
    { node_name: 'buildkit-1', node_type: 'buildkit', depends_on: ['clone-1'], config: {} },
    { node_name: 'argocd-deploy-1', node_type: 'argocd_deploy', depends_on: ['buildkit-1'], config: {} },
  ],
  created_at: '2026-12-01T00:00:00Z',
  updated_at: '2026-12-01T00:00:00Z',
}

const envs: Environment[] = [
  {
    id: 'env-host',
    name: 'docker-host',
    env_type: 'host',
    k8s_cluster_url: '',
    argocd_url: '',
    registry_url: '',
    is_active: true,
    require_approval: false,
    default_approvers: [],
    is_production: false,
    rollback_require_approval: false,
    last_connection_status: 'healthy',
    last_connection_at: null,
    created_at: '',
    updated_at: '',
  },
  {
    id: 'env-uat',
    name: 'uat',
    env_type: 'gitops',
    k8s_cluster_url: 'https://k8s.local',
    argocd_url: 'https://argo.local',
    registry_url: 'harbor.local',
    is_active: true,
    require_approval: false,
    default_approvers: [],
    is_production: false,
    rollback_require_approval: false,
    last_connection_status: 'healthy',
    last_connection_at: null,
    created_at: '',
    updated_at: '',
  },
]

function renderModal() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <BatchApplyTemplateModal template={k8sTemplate} onClose={vi.fn()} />
    </QueryClientProvider>,
  )
}

describe('BatchApplyTemplateModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(listEnvironments).mockResolvedValue(envs)
    vi.mocked(getPipelineTemplateBatchTargets).mockResolvedValue({
      template_id: 'tmpl-k8s-1',
      template_name: 'K8s 标准发布',
      template_version: 2,
      env_id: 'env-uat',
      env_name: 'uat',
      env_type: 'gitops',
      items: [
        {
          application_id: 'app-1',
          application_name: 'bitex-kyc-gateway',
          status: 'unconfigured',
          node_count: 0,
          recommended: true,
        },
        {
          application_id: 'app-2',
          application_name: 'bitex-mc-service',
          pipeline_id: 'pipe-2',
          status: 'upgradeable',
          node_count: 3,
          current_template_id: 'tmpl-k8s-1',
          current_template_version: 1,
          recommended: true,
        },
        {
          application_id: 'app-3',
          application_name: 'office-bpm',
          pipeline_id: 'pipe-3',
          status: 'custom',
          node_count: 4,
          recommended: false,
        },
      ],
    })
    vi.mocked(batchApplyPipelineTemplate).mockResolvedValue({
      applied: 2,
      created: 1,
      skipped: [],
      failures: [],
    })
  })

  it('自动匹配兼容环境、默认保护已手工自定义应用，并支持一键选中推荐项下发', async () => {
    renderModal()

    // 自动跳过 host 环境，选中 uat 并请求预览清单
    await waitFor(() =>
      expect(getPipelineTemplateBatchTargets).toHaveBeenCalledWith('tmpl-k8s-1', 'env-uat'),
    )
    expect(await screen.findByText('bitex-kyc-gateway')).toBeInTheDocument()
    expect(screen.getByText('office-bpm')).toBeInTheDocument()

    // 默认未开启「允许覆盖」时，已手工自定义行复选框禁用
    const customRow = screen.getByText('office-bpm').closest('tr') as HTMLElement
    expect(within(customRow).getByRole('checkbox')).toBeDisabled()

    // 点击「选中全部推荐项（2）」并提交下发
    fireEvent.click(screen.getByRole('button', { name: '选中全部推荐项（2）' }))
    fireEvent.click(screen.getByRole('button', { name: /确认下发（已选 2 个）/ }))

    await waitFor(() =>
      expect(batchApplyPipelineTemplate).toHaveBeenCalledWith('tmpl-k8s-1', {
        env_id: 'env-uat',
        application_ids: ['app-1', 'app-2'],
        overwrite_customized: false,
        preserve_app_config: true,
      }),
    )
    expect(await screen.findByText(/成功下发 2 个应用（含新建 1 条流水线）/)).toBeInTheDocument()
  })
})
