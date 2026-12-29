import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DetailHeader from './DetailHeader'
import { restartApplication, scaleApplication, unbindApplicationEnvironment } from '../../api/applications'
import { triggerCronJob } from '../../api/secrets'
import { useAuthStore } from '../../stores/authStore'
import type {
  Application,
  ApplicationEnvPermissions,
  ApplicationRuntimeConfig,
  ManifestSummary,
} from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'
import type { Environment } from '../../types/environment'

vi.mock('../../api/applications', () => ({
  restartApplication: vi.fn(),
  scaleApplication: vi.fn(),
  unbindApplicationEnvironment: vi.fn(),
}))
vi.mock('../../api/secrets', () => ({
  triggerCronJob: vi.fn(),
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
    environmentName?: string
    environments?: Environment[]
    envDeployments?: DeploymentRecord[]
    manifestSummary?: ManifestSummary | null
    envRows?: ApplicationRuntimeConfig[]
    envPermissions?: ApplicationEnvPermissions
    onEnvironmentUnbound?: (envId: string) => void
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

  it('非生产 K8s 环境支持「休眠停机」与「恢复运行」一键切换', async () => {
    const user = userEvent.setup()
    vi.mocked(scaleApplication).mockResolvedValue({ commit_id: 'sha-scale-1' })

    const devEnv = { id: 'env-dev', name: 'dev', is_production: false } as Environment
    const { unmount } = renderHeader(app({}), deployment, {
      environmentId: 'env-dev',
      environmentName: 'dev',
      environments: [devEnv],
      envRows: [
        {
          environment_id: 'env-dev',
          environment_name: 'dev',
          namespace: 'dev',
          desired_replicas: 2,
          ready_replicas: 2,
          containers: null,
          not_found: false,
        },
      ],
    })

    await user.click(screen.getByRole('button', { name: '更多操作' }))
    await user.click(await screen.findByTestId('header-sleep-btn'))
    const sleepDialog = await screen.findByRole('dialog')
    expect(sleepDialog).toHaveTextContent('副本数缩容至 0')
    await user.click(within(sleepDialog).getByRole('button', { name: '确认休眠停机' }))
    await waitFor(() =>
      expect(scaleApplication).toHaveBeenCalledWith('a1', {
        environment_id: 'env-dev',
        action: 'sleep',
        reason: undefined,
      }),
    )
    unmount()

    // 休眠态展示「恢复运行」并按 last_nonzero_replicas 恢复
    renderHeader(
      app({
        gitops_bindings: [
          {
            environment_id: 'env-dev',
            namespace: 'dev',
            repo_url: 'https://git.example.com/ops.git',
            revision: 'main',
            last_nonzero_replicas: 3,
          },
        ],
      }),
      deployment,
      {
        environmentId: 'env-dev',
        environmentName: 'dev',
        environments: [devEnv],
        envRows: [
          {
            environment_id: 'env-dev',
            environment_name: 'dev',
            namespace: 'dev',
            desired_replicas: 0,
            ready_replicas: 0,
            containers: null,
            not_found: false,
          },
        ],
      },
    )
    await user.click(screen.getByTestId('header-wake-btn'))
    const wakeDialog = await screen.findByRole('dialog')
    await user.click(within(wakeDialog).getByRole('button', { name: '确认恢复至 3 副本' }))
    await waitFor(() =>
      expect(scaleApplication).toHaveBeenCalledWith('a1', {
        environment_id: 'env-dev',
        action: 'wake',
        replicas: 3,
        reason: undefined,
      }),
    )
  })

  it('后端真实扁平权限字段生效且 Commit 链接优先取合法十六进制 git_commit_sha', async () => {
    const user = userEvent.setup()
    vi.mocked(scaleApplication).mockResolvedValue({ pending_approval: true, deployment_id: 'dep-scale-1' })

    const { unmount } = renderHeader(
      app({}),
      {
        ...deployment,
        git_commit_sha: 'a1b2c3d4e5f60123456789abcdef0123456789ab',
        target_revision: 'main',
      },
      {
        environmentId: 'env-dev',
        environmentName: 'dev',
        environments: [{ id: 'env-dev', name: 'dev', is_production: false } as Environment],
        envPermissions: {
          effective_role: 'member',
          can_deploy: false,
          deploy_reason: '封网期间禁止发布',
          can_unbind: true,
        },
      },
    )

    const commitLink = screen.getByRole('link', { name: 'a1b2c3d' })
    expect(commitLink).toHaveAttribute(
      'href',
      'https://git.example.com/team/app-a/-/commit/a1b2c3d4e5f60123456789abcdef0123456789ab',
    )
    const publishBtn = screen.getByRole('button', { name: /发\s?布/ })
    expect(publishBtn).toBeDisabled()
    await user.hover(publishBtn.parentElement as HTMLElement)
    expect(await screen.findByText('封网期间禁止发布')).toBeInTheDocument()
    unmount()

    // 非十六进制 target_revision（如分支名 main）不生成错误 /-/commit/main 链接
    renderHeader(
      app({}),
      {
        ...deployment,
        git_commit_sha: undefined,
        target_revision: 'main',
      },
      {
        environmentId: 'env-dev',
        environmentName: 'dev',
        environments: [{ id: 'env-dev', name: 'dev', is_production: false } as Environment],
      },
    )
    expect(screen.getByText('main')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'main' })).not.toBeInTheDocument()
  })

  it('金丝雀中止等无 git_commit_sha 的最新记录，优先回退本环境最近真实 Git Commit SHA 而非显示分支名', () => {
    const canaryAborted = {
      id: 'dep-canary',
      application_id: 'a1',
      environment_id: 'env-dev',
      image_tag: 'v1.0.0',
      status: 'success',
      canary_enabled: true,
      canary_status: 'aborted',
      git_commit_sha: '',
      target_revision: 'master',
      operator: 'admin',
      created_at: '2026-12-29T02:47:00Z',
    } as DeploymentRecord
    const realGitDeploy = {
      id: 'dep-git',
      application_id: 'a1',
      environment_id: 'env-dev',
      image_tag: 'v1.0.0',
      status: 'success',
      git_commit_sha: 'abf0d3299887766554433221100aabbccddeeff0',
      target_revision: 'master',
      operator: 'admin',
      created_at: '2026-12-29T02:45:00Z',
    } as DeploymentRecord

    renderHeader(
      app({ git_repo: 'https://git.example.com/team/app-a.git' }),
      canaryAborted,
      {
        environmentId: 'env-dev',
        environmentName: 'dev',
        envDeployments: [canaryAborted, realGitDeploy],
        environments: [{ id: 'env-dev', name: 'dev', is_production: false } as Environment],
      },
    )
    expect(screen.getByRole('link', { name: 'abf0d32' })).toHaveAttribute(
      'href',
      'https://git.example.com/team/app-a/-/commit/abf0d3299887766554433221100aabbccddeeff0',
    )
    expect(screen.queryByText('master')).not.toBeInTheDocument()
  })

  it('更多菜单「解绑此环境」提示保留集群 Pod 并调用 unbindApplicationEnvironment，受限按钮用 DisabledWithReason 解释原因', async () => {
    const user = userEvent.setup()
    const onUnbound = vi.fn()
    vi.mocked(unbindApplicationEnvironment).mockResolvedValue(undefined)

    renderHeader(app({}), deployment, {
      environmentId: 'env-dev',
      environmentName: 'dev',
      environments: [{ id: 'env-dev', name: 'dev', is_production: false } as Environment],
      envPermissions: {
        deploy: { allowed: false, reason: '该环境仅限 QA 角色发起发布' },
        unbind: { allowed: true },
      },
      onEnvironmentUnbound: onUnbound,
    })

    // 受限发布按钮被禁用并悬浮展示后端返回的中文拦截原因
    const publishBtn = screen.getByRole('button', { name: /发\s?布/ })
    expect(publishBtn).toBeDisabled()
    await user.hover(publishBtn.parentElement as HTMLElement)
    expect(await screen.findByText('该环境仅限 QA 角色发起发布')).toBeInTheDocument()

    // 解绑此环境
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    await user.click(await screen.findByRole('menuitem', { name: /解绑此环境/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('100% 保留集群中正在运行的业务 Pod')
    await user.click(within(dialog).getByRole('button', { name: '确认解绑此环境' }))
    await waitFor(() =>
      expect(unbindApplicationEnvironment).toHaveBeenCalledWith('a1', 'env-dev', {
        reason: undefined,
      }),
    )
    expect(onUnbound).toHaveBeenCalledWith('env-dev')
  })

  it('Batch 3：StatefulSet / CronJob 展示工作负载类型标签，CronJob 支持一键「立即触发一次 Job」', async () => {
    const user = userEvent.setup()
    vi.mocked(triggerCronJob).mockResolvedValue({
      job_name: 'nightly-report-manual-abc12',
      namespace: 'batch',
      cronjob_name: 'nightly-report',
      created_at: '2026-12-25T10:00:00Z',
    })

    const { unmount } = renderHeader(
      app({
        gitops_bindings: [
          {
            environment_id: 'env-dev',
            namespace: 'db',
            repo_url: 'https://git.example.com/ops.git',
            revision: 'main',
            workload_kind: 'StatefulSet',
          },
        ],
      }),
      deployment,
      {
        environmentId: 'env-dev',
        environmentName: 'dev',
        environments: [{ id: 'env-dev', name: 'dev', is_production: false } as Environment],
      },
    )

    expect(screen.getByTestId('workload-kind-tag')).toHaveTextContent('StatefulSet')
    expect(screen.queryByTestId('trigger-cronjob-btn')).not.toBeInTheDocument()
    unmount()

    renderHeader(
      app({
        gitops_bindings: [
          {
            environment_id: 'env-dev',
            namespace: 'batch',
            repo_url: 'https://git.example.com/ops.git',
            revision: 'main',
            workload_kind: 'CronJob',
          },
        ],
      }),
      deployment,
      {
        environmentId: 'env-dev',
        environmentName: 'dev',
        environments: [{ id: 'env-dev', name: 'dev', is_production: false } as Environment],
      },
    )

    expect(screen.getByTestId('workload-kind-tag')).toHaveTextContent('CronJob')
    await user.click(screen.getByTestId('trigger-cronjob-btn'))
    await waitFor(() => expect(triggerCronJob).toHaveBeenCalledWith('a1', 'env-dev'))
  })
})

