import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DetailHeader from './DetailHeader'
import { restartApplication } from '../../api/applications'
import { useAuthStore } from '../../stores/authStore'
import type { Application, ManifestSummary } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'
import type { Environment } from '../../types/environment'

vi.mock('../../api/applications', () => ({
  restartApplication: vi.fn(),
}))
vi.mock('./ApplicationEditor', () => ({ default: () => <div /> }))

function app(overrides: Partial<Application>): Application {
  return {
    id: 'a1',
    name: 'app-a',
    git_repo: 'https://git.example.com/team/app-a.git',
    dockerfile_path: '/Dockerfile',
    default_replicas: 1,
    cpu_limit: '500m',
    memory_limit: '1Gi',
    registry_type: '',
    registry_url: '',
    registry_project: '',
    registry_credential_id: '',
    created_by: 'admin',
    created_at: '2026-09-24T00:00:00Z',
    updated_at: '2026-09-24T00:00:00Z',
    ...overrides,
  }
}

function renderHeader(
  appObj: Application,
  latestDeployment?: DeploymentRecord | null,
  extraProps?: {
    environmentId?: string
    environments?: Environment[]
    manifestSummary?: ManifestSummary | null
    onOpenRuntimeConfig?: () => void
  },
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DetailHeader
          app={appObj}
          latestDeployment={latestDeployment}
          onSync={() => {}}
          syncing={false}
          syncDisabled
          onOpenLogs={() => {}}
          {...extraProps}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const deployment: DeploymentRecord = {
  id: 'd1',
  application_id: 'a1',
  environment_id: 'env-1',
  image_tag: 'v1.0.0',
  status: 'success',
  description: '',
  operator: 'admin',
  started_at: null,
  finished_at: null,
  duration_seconds: null,
  argocd_application_name: 'app-a-dev',
  namespace: 'ns',
  rollback_from: null,
  created_at: '2026-09-24T00:00:00Z',
  updated_at: '2026-09-24T00:00:00Z',
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' })
  useAuthStore.getState().setPermissions(['applications:edit', 'applications:view', 'deployments:create'])
})

describe('DetailHeader v2.0 头部交互、滚动重启与访问入口', () => {
  it('registered 历史导入应用展示「存量纳管」胶囊，且已移除旧毕业菜单', async () => {
    const user = userEvent.setup()
    renderHeader(
      app({
        takeover: {
          status: 'registered',
          environment_id: 'env-1',
          namespace: 'ns',
          argocd_application: 'app-a-dev',
          project: 'dev',
          repo_url: 'https://git.example.com/devops/gitops-configs.git',
          revision: 'master',
          chart_path: '',
          values_path: 'envs/dev/app-a/kustomization.yaml',
        },
      }),
    )
    expect(screen.getByText('存量纳管')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    expect(await screen.findByText('前往存量导入台同步')).toBeInTheDocument()
    expect(screen.queryByText(/毕业/)).not.toBeInTheDocument()
  })

  it('无 deployments:rollback 权限时回滚菜单禁用并说明原因', async () => {
    const user = userEvent.setup()
    useAuthStore.getState().setPermissions(['applications:view'])
    renderHeader(app({}), deployment)
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    const item = await screen.findByRole('menuitem', { name: /回滚最近部署/ })
    expect(item).toHaveAttribute('aria-disabled', 'true')
    expect(await screen.findByText(/deployments:rollback/)).toBeInTheDocument()
  })

  it('展示 manifest_summary 访问入口（集群内 svc:port 与外部 Ingress 可点击链接）及运行配置抽屉按钮', async () => {
    const user = userEvent.setup()
    const onOpenRuntimeConfig = vi.fn()
    const summary: ManifestSummary = {
      workload_kind: 'Deployment',
      workload_name: 'app-a',
      namespace: 'mall-prod',
      target_container: 'app-a',
      image: 'harbor.example.com/team/app-a:v1.2.0',
      replicas: 2,
      hpa_managed: false,
      containers: [],
      services: [
        {
          service_name: 'app-a-svc',
          type: 'ClusterIP',
          port: 8080,
          target_port: '8080',
          protocol: 'TCP',
        },
      ],
      ingresses: [
        {
          ingress_name: 'app-a-ing',
          host: 'api.mall.example.com',
          path: '/v1',
          tls: true,
        },
      ],
      rendered_yaml: '',
    }
    renderHeader(app({}), deployment, {
      environmentId: 'env-1',
      manifestSummary: summary,
      onOpenRuntimeConfig,
    })

    const entrypoints = screen.getByTestId('access-entrypoints')
    expect(entrypoints).toHaveTextContent('app-a-svc.mall-prod.svc:8080')
    const externalLink = within(entrypoints).getByRole('link', {
      name: 'https://api.mall.example.com/v1',
    })
    expect(externalLink).toHaveAttribute('href', 'https://api.mall.example.com/v1')

    await user.click(screen.getByRole('button', { name: /运行配置/ }))
    expect(onOpenRuntimeConfig).toHaveBeenCalledTimes(1)
  })

  it('一键滚动重启：生产环境提示生成滚动重启审批单并调用 restartApplication', async () => {
    const user = userEvent.setup()
    vi.mocked(restartApplication).mockResolvedValue({
      pending_approval: true,
      deployment_id: 'dep-restart-1',
    })
    renderHeader(app({}), deployment, {
      environmentId: 'env-prod',
      environments: [
        { id: 'env-prod', name: 'prod', is_production: true, require_approval: true } as Environment,
      ],
    })

    await user.click(screen.getByRole('button', { name: /滚动重启/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('滚动重启审批单')
    await user.type(within(dialog).getByLabelText('滚动重启原因'), '刷新连接池')
    await user.click(within(dialog).getByRole('button', { name: '提交滚动重启审批' }))
    await waitFor(() =>
      expect(restartApplication).toHaveBeenCalledWith('a1', {
        environment_id: 'env-prod',
        reason: '刷新连接池',
      }),
    )
  })

  it('S15：页头渲染统一「发布」主按钮，具备 deployments:create 权限时可用', () => {
    useAuthStore.getState().setPermissions(['applications:view', 'deployments:create'])
    renderHeader(app({}))
    expect(screen.getByRole('button', { name: /发\s?布/ })).toBeEnabled()
  })

  it('新接入环境无 deployment_locations 时从 environments 字典解析环境名而不显示原始 UUID', () => {
    renderHeader(
      app({
        gitops_bindings: [
          {
            environment_id: 'env-uuid-99',
            namespace: 'default',
            argocd_application: 'app-a-staging',
            project: 'default',
            repo_url: 'https://git.example.com/ops.git',
            revision: 'main',
            kustomize_path: 'envs/staging/app-a',
          },
        ],
      }),
      undefined,
      {
        environmentId: 'env-uuid-99',
        environments: [{ id: 'env-uuid-99', name: 'staging', is_production: false } as Environment],
      },
    )
    expect(screen.getByText('staging')).toBeInTheDocument()
    expect(screen.queryByText('env-uuid-99')).not.toBeInTheDocument()
  })
})

