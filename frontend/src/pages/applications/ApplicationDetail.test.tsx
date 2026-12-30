import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import ApplicationDetailPage from './ApplicationDetail'
import {
  bindApplicationEnvironment,
  getApplication,
  getApplicationRuntimeConfig,
  getApplicationValues,
  getApplicationBuildConfig,
  listApplicationImages,
  preflightEnvironmentOnboard,
  saveApplicationBuildConfig,
  saveDeploymentConfig,
  updateApplication,
  updateGitOpsSyncPolicy,
} from '../../api/applications'
import { listCredentialOptions, listCredentialProjects } from '../../api/settings'
import { createDeployment, listDeployments, syncDeployment, getDeploymentStatus } from '../../api/deployments'
import { listApplicationPods } from '../../api/pods'
import { listEnvironments } from '../../api/environments'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'

vi.mock('../../api/applications', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/applications')>()),
  getApplication: vi.fn(),
  getApplicationValues: vi.fn(),
  updateApplication: vi.fn(),
  getApplicationRuntimeConfig: vi.fn(),
  getApplicationBuildConfig: vi.fn(),
  saveApplicationBuildConfig: vi.fn(),
  saveDeploymentConfig: vi.fn(),
  updateGitOpsSyncPolicy: vi.fn(),
  listApplicationImages: vi.fn(async () => []),
  preflightEnvironmentOnboard: vi.fn(),
  bindApplicationEnvironment: vi.fn(),
}))
vi.mock('../../api/pods', () => ({
  listApplicationPods: vi.fn(async () => []),
}))
vi.mock('../../api/deployments', () => ({
  createDeployment: vi.fn(),
  extractWorkloadChangeDetail: vi.fn(() => null),
  listDeployments: vi.fn(),
  syncDeployment: vi.fn(),
  getDeploymentStatus: vi.fn(),
  rollbackDeployment: vi.fn(),
}))
vi.mock('../../api/environments', () => ({
  listEnvironments: vi.fn(async () => []),
}))
vi.mock('../../api/settings', () => ({
  listCredentialOptions: vi.fn(async () => []),
  listCredentialProjects: vi.fn(async () => []),
  listBuildTemplateOptions: vi.fn(async () => []),
  listBaseImageOptions: vi.fn(async () => []),
  listDeployHostOptions: vi.fn(async () => []),
}))
vi.mock('./DeploymentTemplatePanel', () => ({
  default: ({
    environmentId,
    environmentName,
    onDirtyChange,
  }: {
    environmentId?: string
    environmentName?: string
    onDirtyChange?: (dirty: boolean) => void
  }) => (
    <div>
      部署配置面板{environmentId ? ` @${environmentId}${environmentName ? `(${environmentName})` : ''}` : ''}
      <button onClick={() => onDirtyChange?.(true)}>把草稿标记为脏</button>
    </div>
  ),
}))
vi.mock('../../components/pipeline/PipelinePanel', () => ({
  default: ({ applicationId, environmentId, onDeploy }: { applicationId: string; environmentId?: string; onDeploy?: () => void }) => (
    <div>
      流水线面板 {applicationId}{environmentId ? ` @${environmentId}` : ''}
      <button onClick={onDeploy}>{onDeploy ? '打开 GitOps 发布' : '打开部署控制台'}</button>
    </div>
  ),
}))
vi.mock('../../components/artifact/ApplicationArtifacts', () => ({ default: () => null }))
vi.mock('../../components/pod/PodsPanel', () => ({
  default: ({
    applicationId,
    environmentId,
  }: {
    applicationId: string
    environmentId?: string
  }) => (
    <div>
      Pod 面板 {applicationId} {environmentId ?? '全部环境'}
    </div>
  ),
}))
vi.mock('../../components/applications/MemberPanel', () => ({ default: () => null }))
vi.mock('./HostEnvOverviewCard', () => ({
  default: ({ env }: { env: { name: string } }) => <div>主机概览卡片 {env.name}</div>,
}))
vi.mock('./HostDeploymentsPanel', () => ({
  default: ({ applicationId, environmentId }: { applicationId: string; environmentId?: string }) => (
    <div>主机部署历史 {applicationId} {environmentId}</div>
  ),
}))
vi.mock('./HostDeployConfigPanel', () => ({
  default: ({ environmentId }: { environmentId?: string }) => (
    <div>主机部署配置 {environmentId}</div>
  ),
}))
vi.mock('./HostDockerPanel', () => ({
  default: ({ applicationId, environmentId }: { applicationId: string; environmentId?: string }) => (
    <div>Docker 容器面板 {applicationId} {environmentId}</div>
  ),
}))

const app: Application = {
  id: 'app-1',
  name: 'office-bpm',
  git_repo: '',
  dockerfile_path: '/Dockerfile',
  default_replicas: 1,
  cpu_limit: '500m',
  memory_limit: '1Gi',
  registry_type: '',
  registry_url: '',
  registry_project: '',
  registry_credential_id: '',
  created_by: 'admin',
  created_at: '2026-09-23T10:19:41Z',
  updated_at: '2026-09-23T10:19:41Z',
  takeover: {
    status: 'registered',
    environment_id: 'env-1',
    namespace: 'kr-local',
    argocd_application: 'office-bpm-zh',
    project: 'zh',
    repo_url: 'https://git.example/config.git',
    revision: 'master',
    chart_path: 'templates/generic',
    values_path: 'apps/office-bpm/values.yaml',
  },
}

function show(application = app, client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  vi.mocked(getApplication).mockResolvedValue(application)
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/applications/app-1']}>
        <Routes>
          <Route path="/applications/:id" element={<ApplicationDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.resetAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
  useAuthStore.getState().setPermissions(['applications:view', 'applications:edit'])
  vi.mocked(listCredentialOptions).mockResolvedValue([
    {
      id: 'cred-1',
      name: 'harbor-main',
      type: 'harbor',
      username: 'robot',
      registry_url: 'https://harbor.example.com',
    },
  ])
  vi.mocked(listCredentialProjects).mockResolvedValue(['team-a'])
  vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([])
  vi.mocked(listDeployments).mockResolvedValue({
    items: [],
    total: 0,
    page: 1,
    page_size: 20,
  })
  vi.mocked(getDeploymentStatus).mockResolvedValue({ record: {} as DeploymentRecord, argocd: null })
  vi.mocked(getApplicationValues).mockResolvedValue({
    repo_url: app.takeover!.repo_url,
    branch: 'master',
    chart_path: 'templates/generic',
    file_path: 'apps/office-bpm/values.yaml',
    content: '',
    last_commit_id: 'old-sha',
    deployment_config: {
      replicas: 1,
      containers: [{ name: app.name, cpu_limit: '500m', memory_limit: '1Gi' }],
    },
  })
  vi.mocked(updateApplication).mockResolvedValue(app)
})

it('GitOps 配置卡片展示 envs/<env>/<app> 目录、异名负载、主容器、HPA 标签与 Self-Heal 自动自愈开关', async () => {
  vi.mocked(updateGitOpsSyncPolicy).mockResolvedValue({} as never)
  show({
    ...app,
    takeover: undefined,
    gitops_bindings: [
      {
        environment_id: 'env-1',
        namespace: 'mall-prod',
        repo_url: 'https://git.example.com/gitops.git',
        revision: 'main',
        kustomize_path: 'envs/prod/office-bpm',
        workload_kind: 'Deployment',
        workload_name: 'office-bpm-legacy',
        target_container: 'bpm-server',
        hpa_managed: true,
        auto_sync: true,
        self_heal: false,
        argocd_application: 'office-bpm-prod',
        project: 'default',
      },
    ],
    deployment_locations: [
      { environment_id: 'env-1', environment_name: 'prod', namespace: 'mall-prod', is_production: true },
    ],
  })

  expect(await screen.findByText('envs/prod/office-bpm')).toBeInTheDocument()
  expect(screen.getByText('Deployment/office-bpm-legacy')).toBeInTheDocument()
  expect(screen.getByText('异名绑定')).toBeInTheDocument()
  expect(screen.getByText('bpm-server')).toBeInTheDocument()
  expect(screen.getByText('HPA 动态接管（hpa_managed）')).toBeInTheDocument()

  await userEvent.click(screen.getByText('自动+自愈'))
  await waitFor(() =>
    expect(updateGitOpsSyncPolicy).toHaveBeenCalledWith('app-1', {
      environment_id: 'env-1',
      auto_sync: true,
      self_heal: true,
    }),
  )
})

it('多绑定应用切换到非主绑定环境时展示该环境的 GitOps 配置', async () => {
  const mainBinding = {
    environment_id: 'env-1',
    namespace: 'ns-main',
    repo_url: 'https://git.example.com/main.git',
    revision: 'main',
    chart_path: 'charts/main',
    values_path: 'values/main.yaml',
  }
  show({
    ...app,
    takeover: undefined,
    gitops: mainBinding,
    gitops_bindings: [
      mainBinding,
      {
        environment_id: 'env-2',
        namespace: 'ns-b',
        repo_url: 'https://git.example.com/env-b.git',
        revision: 'release',
        chart_path: 'charts/env-b',
        values_path: 'values/env-b.yaml',
      },
    ],
    deployment_locations: [
      { environment_id: 'env-1', environment_name: 'env-1', namespace: 'ns-main' },
      { environment_id: 'env-2', environment_name: 'env-2', namespace: 'ns-b' },
    ],
  })

  await userEvent.click(await screen.findByRole('tab', { name: /env-2/ }))
  expect(await screen.findByText('values/env-b.yaml')).toBeInTheDocument()
  expect(screen.queryByText(/本环境暂无 GitOps 绑定/)).not.toBeInTheDocument()
})

describe('应用仓库编辑', () => {
  it.each(['普通应用', '接管应用'])('%s 可以进入流水线、配置与密钥、应用设置和概览实例区', async (kind) => {
    show(kind === '普通应用' ? { ...app, takeover: undefined } : app)
    const pipelineTab = await screen.findByRole('tab', { name: /^流水线/ })
    expect(pipelineTab).not.toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(pipelineTab)
    expect(
      await screen.findByText(kind === '普通应用' ? '流水线面板 app-1' : '流水线面板 app-1 @env-1'),
    ).toBeInTheDocument()
    // 部署清单收敛在「配置与密钥 → 部署清单 (YAML)」子页签：按环境读写 Kustomize 文件
    await userEvent.click(screen.getByRole('tab', { name: /^配置与密钥/ }))
    await userEvent.click(await screen.findByRole('tab', { name: /^部署清单/ }))
    expect(
      await screen.findByText(kind === '普通应用' ? '部署配置面板' : '部署配置面板 @env-1(env-1)'),
    ).toBeInTheDocument()
    // Pod 面板已直接内嵌在「概览与实例」页签下方
    await userEvent.click(screen.getByRole('tab', { name: /^概览与实例/ }))
    expect(
      await screen.findByText(`Pod 面板 app-1 ${kind === '接管应用' ? 'env-1' : '全部环境'}`),
    ).toBeInTheDocument()
  })

  it('接管应用构建后的部署使用普通控制台入口', async () => {
    show()
    await userEvent.click(await screen.findByRole('tab', { name: /^流水线/ }))
    expect(screen.getByRole('button', { name: '打开部署控制台' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '打开 GitOps 发布' })).not.toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /^流水线/ })).toHaveAttribute('aria-selected', 'true')
  })

  it('接管应用在环境区按环境编辑构建配置（镜像仓库 + Dockerfile）', async () => {
    vi.mocked(getApplicationBuildConfig).mockResolvedValue({
      environment_id: 'env-1',
      git_repo: '',
      registry_type: '',
      registry_url: '',
      registry_project: '',
      registry_credential_id: '',
      dockerfile_source: 'repo',
      dockerfile_path: '/Dockerfile',
      inherited: true,
    })
    show()
    await screen.findByText('存量纳管')
    await userEvent.click(screen.getByRole('tab', { name: /^应用设置/ }))
    await waitFor(() =>
      expect(screen.getByRole('tab', { name: /^构建配置/ })).toHaveAttribute('aria-selected', 'true'),
    )
    expect(await screen.findByText('应用级初始值')).toBeInTheDocument()
    await waitFor(() =>
      expect(screen.getByRole('tab', { name: /env-1/ })).toHaveAttribute('aria-selected', 'true'),
    )
    await userEvent.click(screen.getByRole('button', { name: '编辑本环境构建配置' }))
    await userEvent.click(screen.getByLabelText('镜像仓库类型'))
    await userEvent.click(await screen.findByText('Harbor', { exact: true }))
    await userEvent.click(screen.getByLabelText('镜像凭证'))
    await userEvent.click(
      await screen.findByText('harbor-main（robot）', {
        selector: '.ant-select-item-option-content',
      }),
    )
    await userEvent.click(screen.getByLabelText('Harbor 项目'))
    await userEvent.click(
      await screen.findByText('team-a', { selector: '.ant-select-item-option-content' }),
    )
    await userEvent.click(screen.getByRole('radio', { name: '自定义内容' }))
    await userEvent.type(
      screen.getByRole('textbox', { name: 'Dockerfile 内容' }),
      'FROM alpine:3.20',
    )
    await userEvent.click(screen.getByRole('button', { name: /^保\s*存$/ }))
    await userEvent.click(await screen.findByRole('button', { name: /^确\s*定$|^OK$/ }))
    await waitFor(() =>
      expect(saveApplicationBuildConfig).toHaveBeenCalledWith('app-1', 'env-1', {
        registry_type: 'harbor',
        registry_url: undefined,
        registry_project: 'team-a',
        registry_credential_id: 'cred-1',
        dockerfile_source: 'inline',
        dockerfile_path: undefined,
        build_template_id: undefined,
        build_template_params: undefined,
        dockerfile_inline: 'FROM alpine:3.20',
      }),
    )
  })

  it.each(['普通应用', '接管应用'])('%s 可以添加或修改源码仓库（仅 git_repo）', async (kind) => {
    show(kind === '普通应用' ? { ...app, takeover: undefined } : app)
    await userEvent.click(await screen.findByRole('button', { name: '更多操作' }))
    await userEvent.click(await screen.findByText('编辑应用'))
    await userEvent.type(
      screen.getByRole('textbox', { name: '源码 Git 仓库地址' }),
      'https://git.example/source.git',
    )
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() =>
      expect(updateApplication).toHaveBeenCalledWith('app-1', {
        git_repo: 'https://git.example/source.git',
      }),
    )
  })

  it('编辑应用表单不再包含镜像仓库与 Dockerfile 字段（改在环境构建配置维护）', async () => {
    show()
    await userEvent.click(await screen.findByRole('button', { name: '更多操作' }))
    await userEvent.click(await screen.findByText('编辑应用'))
    expect(screen.queryByLabelText('镜像仓库类型')).not.toBeInTheDocument()
    expect(screen.queryByRole('radio', { name: '仓库内文件' })).not.toBeInTheDocument()
    expect(await screen.findByText(/镜像仓库与 Dockerfile 按环境独立配置/)).toBeInTheDocument()
  })

  it('没有应用编辑权限时隐藏入口', async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u2', username: 'viewer', email: 'v@b.c', role: 'developer' })
    useAuthStore.getState().setPermissions(['applications:view'])
    show()
    await screen.findByText('存量纳管')
    await userEvent.click(screen.getByRole('button', { name: '更多操作' }))
    expect(screen.queryByText('编辑应用')).not.toBeInTheDocument()
  })
})

describe('tab 进 URL 与错误态（spec 4.4）', () => {
  // MemoryRouter 的 location 与 jsdom window.location 无关，用探针读取内部 URL
  function LocationProbe({ onChange }: { onChange: (search: string) => void }) {
    const { search } = useLocation()
    onChange(search)
    return null
  }

  it('切 tab 写入 ?tab=，切回环境概览清参数', async () => {
    let search = ''
    vi.mocked(getApplication).mockResolvedValue(app)
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MemoryRouter initialEntries={['/applications/app-1']}>
          <Routes>
            <Route path="/applications/:id" element={<ApplicationDetailPage />} />
          </Routes>
          <LocationProbe onChange={(s) => (search = s)} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await screen.findByText('存量纳管')
    await userEvent.click(screen.getByRole('tab', { name: /^流水线/ }))
    expect(search).toContain('tab=pipeline')
    await userEvent.click(screen.getByRole('tab', { name: /^概览与实例/ }))
    expect(search).not.toContain('tab=')
  })

  it('非法 ?env= 归一化为默认环境并从 URL 移除', async () => {
    let search = ''
    vi.mocked(getApplication).mockResolvedValue(app)
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MemoryRouter initialEntries={['/applications/app-1?env=not-exist']}>
          <Routes>
            <Route path="/applications/:id" element={<ApplicationDetailPage />} />
          </Routes>
          <LocationProbe onChange={(s) => (search = s)} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await screen.findByText('存量纳管')
    // 非法环境 ID 回退到默认环境（接管绑定），并 replace 掉脏参数
    await waitFor(() => expect(search).not.toContain('env='))
    expect(screen.getByText('apps/office-bpm/values.yaml')).toBeInTheDocument()
  })

  it('环境胶囊严格按 sort_order ASC 排序并对 replicas === 0 展示休眠徽章，切换写入 ?env=', async () => {
    const { status: _reg, ...gitopsBinding } = app.takeover!
    const crossEnvApp: Application = {
      ...app,
      takeover: undefined,
      gitops_bindings: [
        {
          ...gitopsBinding,
          environment_id: 'env-prod',
          kustomize_path: 'envs/prod/office-bpm',
          argocd_application: 'office-bpm-prod',
        },
        {
          ...gitopsBinding,
          environment_id: 'env-dev',
          kustomize_path: 'envs/dev/office-bpm',
          argocd_application: 'office-bpm-dev',
        },
        {
          ...gitopsBinding,
          environment_id: 'env-uat',
          kustomize_path: 'envs/uat/office-bpm',
          argocd_application: 'office-bpm-uat',
        },
      ],
    }
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'env-prod', name: 'prod', is_production: true, sort_order: 40 },
      { id: 'env-uat', name: 'uat', is_production: false, sort_order: 30 },
      { id: 'env-dev', name: 'dev', is_production: false, sort_order: 10 },
    ] as never)
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      {
        environment_id: 'env-dev',
        environment_name: 'dev',
        namespace: 'kr-local',
        desired_replicas: 0,
        ready_replicas: 0,
        containers: null,
        not_found: false,
      },
      {
        environment_id: 'env-uat',
        environment_name: 'uat',
        namespace: 'office',
        desired_replicas: 2,
        ready_replicas: 2,
        containers: null,
        not_found: false,
      },
      {
        environment_id: 'env-prod',
        environment_name: 'prod',
        namespace: 'office-prod',
        desired_replicas: 3,
        ready_replicas: 3,
        containers: null,
        not_found: false,
      },
    ])
    let search = ''
    vi.mocked(getApplication).mockResolvedValue(crossEnvApp)
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MemoryRouter initialEntries={['/applications/app-1']}>
          <Routes>
            <Route path="/applications/:id" element={<ApplicationDetailPage />} />
          </Routes>
          <LocationProbe onChange={(s) => (search = s)} />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 按 sort_order ASC 固定排列：dev (10) → uat (30) → prod (40)
    const tablist = await screen.findByRole('tablist', { name: '应用环境' })
    const tabs = within(tablist).getAllByRole('tab')
    expect(tabs[0]).toHaveTextContent('dev')
    expect(tabs[1]).toHaveTextContent('uat')
    expect(tabs[2]).toHaveTextContent('prod')
    // dev 0/0 休眠态友好标识
    expect(tabs[0]).toHaveTextContent('已休眠 (0/0)')
    expect(tabs[0]).toHaveAttribute('aria-selected', 'true')

    await userEvent.click(tabs[1])
    expect(search).toContain('env=env-uat')
    expect(await screen.findByText('envs/uat/office-bpm')).toBeInTheDocument()
    expect(screen.getByText('office-bpm-uat')).toBeInTheDocument()
  })

  it('部署记录与重新同步按当前环境取数，跨环境不串台', async () => {
    useAuthStore.getState().setPermissions(['applications:view', 'applications:edit', 'deployments:create'])
    const { status: _status, ...gitopsBinding } = app.takeover!
    const crossEnvApp: Application = {
      ...app,
      gitops: { ...gitopsBinding, environment_id: 'env-2', values_path: 'apps/uat/office-bpm/values.yaml' },
    }
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      { environment_id: 'env-1', environment_name: 'dev', namespace: 'kr-local', desired_replicas: 1, ready_replicas: 1, containers: null, not_found: false },
      { environment_id: 'env-2', environment_name: 'uat', namespace: 'office', desired_replicas: 1, ready_replicas: 1, containers: null, not_found: false },
    ])
    const deployment = (id: string, envId: string): DeploymentRecord => ({
      id,
      application_id: 'app-1',
      environment_id: envId,
      image_tag: 'v1',
      status: 'running',
      description: '',
      operator: 'admin',
      started_at: null,
      finished_at: null,
      duration_seconds: null,
      argocd_application_name: 'argo',
      namespace: 'default',
      rollback_from: null,
      created_at: '2026-11-01T10:00:00Z',
      updated_at: '2026-11-01T10:00:00Z',
    })
    vi.mocked(listDeployments).mockImplementation(async (params) => ({
      items: [params.environment_id === 'env-2' ? deployment('dep-uat', 'env-2') : deployment('dep-dev', 'env-1')],
      total: 1,
      page: 1,
      page_size: 50,
    }))
    show(crossEnvApp)
    // 默认环境 dev：部署记录查询携带 env-1
    await waitFor(() =>
      expect(listDeployments).toHaveBeenCalledWith(
        expect.objectContaining({ application_id: 'app-1', environment_id: 'env-1' }),
      ),
    )
    await userEvent.click(await screen.findByRole('tab', { name: /^uat/ }))
    // 切到 uat 后按 env-2 重新拉取，重新同步命中该环境最近记录
    await waitFor(() =>
      expect(listDeployments).toHaveBeenCalledWith(
        expect.objectContaining({ application_id: 'app-1', environment_id: 'env-2' }),
      ),
    )
    await waitFor(() => expect(getDeploymentStatus).toHaveBeenCalledWith('dep-uat'))
    await userEvent.click(screen.getByRole('button', { name: '更多操作' }))
    const resyncItem = await screen.findByRole('menuitem', { name: /重新同步到集群/ })
    expect(resyncItem).not.toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(resyncItem)
    await waitFor(() => expect(syncDeployment).toHaveBeenCalledWith('dep-uat'))
  })

  it('部署配置有未保存修改时，切环境先确认；取消留下，确认后切换', async () => {
    const { status: _dirtyStatus, ...gitopsBinding } = app.takeover!
    const crossEnvApp: Application = {
      ...app,
      gitops: { ...gitopsBinding, environment_id: 'env-2', values_path: 'apps/uat/office-bpm/values.yaml' },
    }
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      { environment_id: 'env-1', environment_name: 'dev', namespace: 'kr-local', desired_replicas: 1, ready_replicas: 1, containers: null, not_found: false },
      { environment_id: 'env-2', environment_name: 'uat', namespace: 'office', desired_replicas: 1, ready_replicas: 1, containers: null, not_found: false },
    ])
    show(crossEnvApp)
    await screen.findByText('存量纳管')
    await userEvent.click(screen.getByRole('tab', { name: /^配置与密钥/ }))
    await userEvent.click(await screen.findByRole('tab', { name: /^部署清单/ }))
    expect(await screen.findByText(/部署配置面板 @env-1/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: '把草稿标记为脏' }))
    // 未保存时切环境：弹确认，取消后仍留在 dev
    await userEvent.click(screen.getByRole('tab', { name: /^uat/ }))
    // antd Modal 标题同时渲染在 aria 镜像与正文，findByText 会命中两个节点
    expect((await screen.findAllByText('有未保存的部署配置修改')).length).toBeGreaterThan(0)
    await userEvent.click(screen.getByRole('button', { name: /继续编辑/ }))
    expect(screen.getByRole('tab', { name: /^dev/ })).toHaveAttribute('aria-selected', 'true')
    // 再次切换并确认放弃：进入 uat
    await userEvent.click(screen.getByRole('tab', { name: /^uat/ }))
    await userEvent.click(await screen.findByRole('button', { name: /放弃并离开/ }))
    await waitFor(() => expect(screen.getByRole('tab', { name: /^uat/ })).toHaveAttribute('aria-selected', 'true'))
  })

  it('加载失败渲染错误 Alert 并支持重试与返回', async () => {
    vi.mocked(getApplication).mockRejectedValueOnce(new Error('network down'))
    show()
    expect(await screen.findByText('应用详情加载失败')).toBeInTheDocument()
    // antd 两字按钮文本自动插空格，accessible name 带空格
    const retryBtn = screen.getByRole('button', { name: /^重\s?试$/ })
    expect(screen.getByRole('button', { name: /^返\s?回$/ })).toBeInTheDocument()
    expect(screen.queryByText('应用不存在或已删除')).toBeNull()
    // 重试命中队列后续的 resolved mock，恢复详情渲染
    await userEvent.click(retryBtn)
    expect(await screen.findByText('存量纳管')).toBeInTheDocument()
  })
})

describe('GitOps vs Live 状态横幅与 Pods 徽标', () => {
  const runtimeRow = (ready: number) => ({
    environment_id: 'env-1',
    environment_name: 'dev',
    namespace: 'default',
    desired_replicas: 1,
    ready_replicas: ready,
    containers: null,
    not_found: false,
  })

  it('副本未就绪时渲染红色对照横幅、Pods 徽标与对症快捷操作', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([runtimeRow(0)])
    vi.mocked(listApplicationPods).mockResolvedValue([
      {
        name: 'unideploy-dev-6f89b9-x29l',
        namespace: 'default',
        environment: 'dev',
        status: 'Pending',
        reason: 'CrashLoopBackOff',
        node: 'kind-worker',
        restarts: 3,
        created_at: '2026-11-05T10:00:00Z',
        containers: [],
      },
    ])
    // 部署记录存在时横幅才提供「查看 Pod 事件」（事件接口按部署记录寻址）
    vi.mocked(listDeployments).mockResolvedValue({
      items: [
        {
          id: 'dep-1',
          application_id: 'app-1',
          environment_id: 'env-1',
          image_tag: 'v1',
          status: 'failed',
          description: '',
          operator: 'admin',
          started_at: null,
          finished_at: null,
          duration_seconds: null,
          argocd_application_name: 'office-bpm-dev',
          namespace: 'default',
          rollback_from: null,
          created_at: '2026-11-01T10:00:00Z',
          updated_at: '2026-11-01T10:00:00Z',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    })
    show()
    // CrashLoop 场景：标题描述具体问题，不再显示 Deployment Alert 标签
    expect(await screen.findByText(/Pod 反复崩溃/)).toBeInTheDocument()
    expect(screen.getByText(/个副本，\s*实际/)).toBeInTheDocument()
    expect(screen.getByText(/个就绪/)).toBeInTheDocument()
    expect(screen.getByText('unideploy-dev-6f89b9-x29l')).toBeInTheDocument()
    expect(screen.getByText('CrashLoopBackOff')).toBeInTheDocument()
    expect(screen.queryByText('Deployment Alert')).not.toBeInTheDocument()
    // 对症按钮：查看日志 + 查看 Pod 事件（不统一给「重新 Sync」）
    expect(screen.getByRole('button', { name: /^查\s?看日志$/ })).toBeInTheDocument()
    // 部署记录按环境生效后才带出该按钮（首帧不再拉全量，故等待记录返回）
    expect(await screen.findByRole('button', { name: /查看 Pod 事件/ })).toBeInTheDocument()
    // 概览与实例 Tab 徽标展示实时 ready/desired 数字（限定 tab bar，避开横幅文案）
    expect(
      within(screen.getByRole('tab', { name: /^概览与实例/ })).getByText('0/1'),
    ).toBeInTheDocument()
  })

  it('副本全部就绪时不渲染告警横幅与 Pods 徽标，对比表展示就绪状态', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([runtimeRow(1)])
    show()
    // 正常态不占横幅，副本对照由对比表承担
    expect(await screen.findByText('1 ready')).toBeInTheDocument()
    expect(screen.queryByText(/集群运行副本数不符合期望/)).not.toBeInTheDocument()
    // 全就绪时概览与实例 Tab 不显示徽标
    expect(
      within(screen.getByRole('tab', { name: /^概览与实例/ })).queryByText('1/1'),
    ).not.toBeInTheDocument()
  })

  it('无运行记录时横幅与 Pods 徽标均不渲染', async () => {
    show()
    expect(await screen.findByText('存量纳管')).toBeInTheDocument()
    expect(screen.queryByText(/集群运行副本数不符合期望/)).not.toBeInTheDocument()
    expect(
      within(screen.getByRole('tab', { name: /^概览与实例/ })).queryByText('0/1'),
    ).not.toBeInTheDocument()
    // 横幅快捷操作不出现
    expect(screen.queryByRole('button', { name: /查看 Pod 事件/ })).not.toBeInTheDocument()
  })

  it('重新同步（收纳在更多操作中）对最近一次部署触发 sync', async () => {
    // 触发同步需要 deployments:create 权限（与后端 PermDeploymentsCreate 对齐）
    useAuthStore
      .getState()
      .setPermissions(['applications:view', 'applications:edit', 'deployments:create'])
    const record: DeploymentRecord = {
      id: 'dep-1',
      application_id: 'app-1',
      environment_id: 'env-1',
      image_tag: 'v1',
      status: 'running',
      description: '',
      operator: 'admin',
      started_at: null,
      finished_at: null,
      duration_seconds: null,
      argocd_application_name: 'unideploy-dev',
      namespace: 'default',
      rollback_from: null,
      created_at: '2026-11-01T10:00:00Z',
      updated_at: '2026-11-01T10:00:00Z',
    }
    vi.mocked(listDeployments).mockResolvedValue({
      items: [record],
      total: 1,
      page: 1,
      page_size: 20,
    })
    show()
    await waitFor(() => expect(getDeploymentStatus).toHaveBeenCalledWith('dep-1'))
    await userEvent.click(screen.getByRole('button', { name: '更多操作' }))
    const resyncItem = await screen.findByRole('menuitem', { name: /重新同步到集群/ })
    expect(resyncItem).not.toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(resyncItem)
    await waitFor(() => expect(syncDeployment).toHaveBeenCalledWith('dep-1'))
  })

  it('没有部署记录时更多操作中的重新同步菜单项禁用', async () => {
    show()
    await screen.findByText('存量纳管')
    await userEvent.click(screen.getByRole('button', { name: '更多操作' }))
    const resyncItem = await screen.findByRole('menuitem', { name: /重新同步到集群/ })
    expect(resyncItem).toHaveAttribute('aria-disabled', 'true')
  })

  it('横幅「查看日志」按钮切换到 Pods 页签', async () => {
    // 横幅仅在异常态渲染，先制造未就绪 + CrashLoop 数据
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([runtimeRow(0)])
    vi.mocked(listApplicationPods).mockResolvedValue([
      {
        name: 'pod-1',
        namespace: 'default',
        environment: 'dev',
        status: 'Running',
        reason: 'CrashLoopBackOff',
        node: 'kind-worker',
        restarts: 3,
        created_at: '2026-11-05T10:00:00Z',
        containers: [],
      },
    ])
    show()
    await userEvent.click(await screen.findByRole('button', { name: /^查\s?看日志$/ }))
    expect(await screen.findByText('Pod 面板 app-1 env-1')).toBeInTheDocument()
  })

  it('环境栏「接入环境」场景 A：集群无存量时默认推荐从已有上游环境克隆基线配置并切入新环境', async () => {
    const boundApp: Application = {
      ...app,
      takeover: undefined,
      gitops_bindings: [
        {
          environment_id: 'env-1',
          namespace: 'kr-local',
          repo_url: 'https://git.example/config.git',
          revision: 'main',
          kustomize_path: 'envs/uat/office-bpm',
        },
      ],
    }
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'env-1', name: 'uat', is_production: false, sort_order: 30 },
      { id: 'env-prod', name: 'prod', is_production: true, sort_order: 40, promote_from_env_id: 'env-1' },
    ] as never)
    vi.mocked(preflightEnvironmentOnboard).mockResolvedValue({
      environment_id: 'env-prod',
      environment_name: 'prod',
      status: 'ready',
      allow_create_namespace: true,
      namespaces: ['default', 'kr-local'],
      suggested_namespace: 'kr-local',
    })
    vi.mocked(bindApplicationEnvironment).mockResolvedValue({
      environment_id: 'env-prod',
      namespace: 'kr-local',
      repo_url: 'https://git.example/configs.git',
      revision: 'main',
      kustomize_path: 'envs/prod/office-bpm',
    })
    show(boundApp)
    const addBtn = await screen.findByTestId('add-env-btn')
    await userEvent.click(addBtn)
    await userEvent.click(await screen.findByText('prod'))
    expect(await screen.findByText('全新初始化原生 Kustomize 环境配置')).toBeInTheDocument()
    const confirmBtn = screen.getByRole('button', { name: '确认接入并初始化配置' })
    await userEvent.click(confirmBtn)
    await waitFor(() => {
      expect(bindApplicationEnvironment).toHaveBeenCalledWith('app-1', {
        environment_id: 'env-prod',
        namespace: 'kr-local',
        mode: 'init',
        clone_from_env_id: 'env-1',
      })
    })
    await waitFor(() => {
      expect(screen.getByRole('tab', { name: /prod（生产）/ })).toHaveAttribute('aria-selected', 'true')
    })
  })

  it('环境栏「接入环境」场景 B：探测到存量未纳管负载时智能推荐 0 重启原地收编（支持异名负载、主容器与 HPA 免管）', async () => {
    useAuthStore.getState().setPermissions(['applications:view', 'applications:edit', 'deployments:create'])
    const boundApp: Application = {
      ...app,
      takeover: undefined,
      gitops_bindings: [
        {
          environment_id: 'env-1',
          namespace: 'kr-local',
          repo_url: 'https://git.example/config.git',
          revision: 'main',
          kustomize_path: 'envs/uat/office-bpm',
        },
      ],
    }
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'env-1', name: 'uat', is_production: false },
      { id: 'env-prod', name: 'prod', is_production: true },
    ] as never)
    vi.mocked(preflightEnvironmentOnboard).mockResolvedValue({
      environment_id: 'env-prod',
      environment_name: 'prod',
      status: 'existing_workload',
      namespaces: ['mall-prod'],
      existing_workloads: [
        {
          name: 'office-bpm-prod',
          namespace: 'mall-prod',
          kind: 'Deployment',
          images: ['swr.example.com/org/office-bpm:v1.0'],
          containers: ['office-bpm-core', 'sidecar'],
          replicas: 3,
          hpa_managed: true,
          has_service: true,
          has_ingress: false,
          plaintext_sensitive_env: ['DB_PASS'],
          managed: false,
        },
      ],
    })
    vi.mocked(bindApplicationEnvironment).mockResolvedValue({
      environment_id: 'env-prod',
      namespace: 'mall-prod',
      repo_url: 'https://git.example/config.git',
      revision: 'main',
      kustomize_path: 'envs/prod/office-bpm',
      workload_name: 'office-bpm-prod',
    })

    show(boundApp)
    await userEvent.click(await screen.findByTestId('add-env-btn'))
    await userEvent.click(await screen.findByText('prod'))

    expect(
      await screen.findByText(/已智能推荐「场景 B：0 重启原地收编」/),
    ).toBeInTheDocument()
    expect(screen.getByText('HPA 副本动态托管兼容（hpa_managed）')).toBeInTheDocument()
    expect(screen.getByText(/检测到疑似明文敏感环境变量告警/)).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: '确认 0 重启原地收编' }))
    await waitFor(() =>
      expect(bindApplicationEnvironment).toHaveBeenCalledWith('app-1', {
        environment_id: 'env-prod',
        namespace: 'mall-prod',
        mode: 'adopt',
        workload_name: 'office-bpm-prod',
        workload_kind: 'Deployment',
        target_container: 'office-bpm-core',
        include_services: false,
        include_ingresses: false,
      }),
    )
  })

  it('运行配置抽屉 + 发布弹窗：HPA 副本置灰、明文密码拦截、生产提交配置变更审批闭环，以及封网与生产 :latest 拦截', async () => {
    useAuthStore.getState().setPermissions(['applications:view', 'applications:edit', 'deployments:create'])
    vi.mocked(listEnvironments).mockResolvedValue([
      {
        id: 'env-1',
        name: 'prod',
        is_production: true,
        require_approval: true,
        is_frozen: true,
        freeze_reason: '年终结算封网',
      },
    ] as never)
    vi.mocked(getApplicationValues).mockResolvedValue({
      repo_url: 'https://git.example/config.git',
      branch: 'main',
      kustomize_path: 'envs/prod/office-bpm',
      file_path: 'envs/prod/office-bpm/kustomization.yaml',
      content: '',
      last_commit_id: 'sha-base-99',
      requires_approval: true,
      manifest_summary: {
        workload_kind: 'Deployment',
        workload_name: 'office-bpm',
        namespace: 'mall-prod',
        target_container: 'office-bpm',
        image: 'swr.example.com/org/office-bpm:v1.0.0',
        replicas: 3,
        hpa_managed: true,
        containers: [
          {
            name: 'office-bpm',
            image: 'swr.example.com/org/office-bpm:v1.0.0',
            is_target: true,
            cpu_request: '250m',
            memory_request: '512Mi',
            cpu_limit: '1000m',
            memory_limit: '1Gi',
            envs: [
              { name: 'SPRING_PROFILES_ACTIVE', value: 'prod' },
              { name: 'DB_SECRET', ref_type: 'secretKeyRef', ref_name: 'bpm-secret', ref_key: 'pwd' },
            ],
          },
        ],
        rendered_yaml: '',
      },
    })
    vi.mocked(saveDeploymentConfig).mockResolvedValue({
      pending_approval: true,
      deployment_id: 'dep-cfg-99',
    })
    vi.mocked(listApplicationImages).mockResolvedValue([
      { tag: 'v1.2.0', created_at: '2026-12-20T10:00:00Z', source: 'artifact', git_commit: 'abcdef123456' },
      { tag: 'v1.1.9', created_at: '2026-12-19T10:00:00Z', source: 'registry', digest: 'sha256:9876543210abcdef' },
    ])
    vi.mocked(createDeployment).mockResolvedValue({ id: 'dep-img-1', status: 'pending_approval' } as never)

    show({ ...app, takeover: undefined, deployment_locations: [{ environment_id: 'env-1', environment_name: 'prod', namespace: 'mall-prod', is_production: true }] })

    // 1. 打开运行配置抽屉
    const runtimeBtns = await screen.findAllByRole('button', { name: /运行配置/ })
    await userEvent.click(runtimeBtns[0])
    expect(await screen.findByText('由集群 HPA 动态接管')).toBeInTheDocument()
    expect(screen.getByLabelText('实例副本数')).toBeDisabled()
    expect(screen.getByText(/secretKeyRef/)).toBeInTheDocument()

    // 新增明文密码变量应立即拦截
    await userEvent.click(screen.getByRole('button', { name: /新增普通环境变量/ }))
    const keyInputs = screen.getAllByLabelText('环境变量键名')
    const valInputs = screen.getAllByLabelText('环境变量值')
    await userEvent.type(keyInputs[keyInputs.length - 1], 'MYSQL_PASSWORD')
    await userEvent.type(valInputs[valInputs.length - 1], '123456')
    expect(await screen.findByText(/已拦截疑似明文敏感凭证变量：MYSQL_PASSWORD/)).toBeInTheDocument()
    const submitApprovalBtn = screen.getByRole('button', { name: '提交配置变更审批' })
    expect(submitApprovalBtn).toBeDisabled()

    // 删除违规明文项后可提交配置变更审批单
    await userEvent.click(screen.getByRole('button', { name: '删除环境变量-MYSQL_PASSWORD' }))
    expect(submitApprovalBtn).toBeEnabled()
    await userEvent.click(submitApprovalBtn)
    await waitFor(() =>
      expect(saveDeploymentConfig).toHaveBeenCalledWith(
        'app-1',
        expect.objectContaining({
          last_commit_id: 'sha-base-99',
          base_commit_sha: 'sha-base-99',
        }),
        'env-1',
      ),
    )
    expect(await screen.findByText(/配置变更审批单已生成/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /^关\s?闭$/ }))

    // 2. 打开发布弹窗（默认「从代码构建并发布」），切到「选择已有镜像版本」验证封网提示与生产 :latest 拦截
    await userEvent.click(screen.getByRole('button', { name: /^发\s?布$/ }))
    expect(await screen.findByTestId('publish-freeze-banner')).toHaveTextContent('年终结算封网')
    await userEvent.click(screen.getByText('选择已有镜像版本'))
    const tagInput = screen.getByLabelText(/镜像版本号/)
    await userEvent.type(tagInput, 'latest')
    expect(await screen.findByTestId('prod-latest-blocked')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '确认发布' })).toBeDisabled()
  })

  it('无 applications:edit 权限时隐藏「接入环境」按钮', async () => {
    useAuthStore.getState().setPermissions(['applications:view'])
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'env-1', name: 'uat', is_production: false },
      { id: 'env-dev', name: 'dev', is_production: false },
    ] as never)
    show({ ...app, takeover: undefined })
    await screen.findByText('office-bpm')
    expect(screen.queryByTestId('add-env-btn')).not.toBeInTheDocument()
  })

  it('ImagePullBackOff 告警横幅按 artifactsEnabled 与 settings:manage 门控按钮', async () => {
    useAuthStore.getState().setAuth({ id: 'u2', username: 'dev', email: 'd@b.c', role: 'developer' })
    useAuthStore.getState().setPermissions(['applications:view'])
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([runtimeRow(0)])
    vi.mocked(listApplicationPods).mockResolvedValue([
      {
        name: 'bad-img-pod',
        namespace: 'default',
        environment: 'dev',
        status: 'Pending',
        reason: 'ImagePullBackOff',
        node: 'n1',
        restarts: 0,
        created_at: '2026-11-05T10:00:00Z',
        containers: [{ name: 'app', image: 'reg/app:bad', ready: false, restarts: 0, state: 'Waiting', state_reason: 'ImagePullBackOff' }],
      },
    ])
    show()
    expect(await screen.findByText(/镜像拉取失败/)).toBeInTheDocument()
    // artifacts_enabled 默认为 false 且无 settings:manage 权限：两按钮均不渲染
    expect(screen.queryByRole('button', { name: '在制品中查找该 Tag' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '检查仓库凭证' })).not.toBeInTheDocument()
  })

  it('非 K8s 主机环境收敛为 4 个顶层页签并在概览内嵌 Docker 容器面板', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([
      {
        id: 'env-host',
        name: 'docker-demo',
        env_type: 'host',
        host_tags: ['demo-docker'],
        is_production: false,
      },
    ] as never)
    const hostApp: Application = {
      ...app,
      takeover: undefined,
      deployment_locations: [
        { environment_id: 'env-host', environment_name: 'docker-demo', namespace: '' },
      ],
    }
    show(hostApp)
    expect(await screen.findByText('主机概览卡片 docker-demo')).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /^概览与实例/ })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /^发布记录/ })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /^流水线/ })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /^应用设置/ })).toBeInTheDocument()
    // 概览页直接展示 Docker 容器面板，无需额外切换
    expect(await screen.findByText('Docker 容器面板 app-1 env-host')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('tab', { name: /^发布记录/ }))
    expect(await screen.findByText('主机部署历史 app-1 env-host')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('tab', { name: /^应用设置/ }))
    await userEvent.click(await screen.findByRole('tab', { name: /^部署配置/ }))
    expect(await screen.findByText('主机部署配置 env-host')).toBeInTheDocument()
  })

  it('非 K8s 主机应用「接入环境」严格按类型隔离，仅展示其他 Docker 主机环境而不混入 K8s 环境', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'env-host-1', name: 'docker-dev', env_type: 'host', is_production: false },
      { id: 'env-host-2', name: 'docker-prod', env_type: 'host', is_production: true },
      { id: 'env-k8s-dev', name: 'k8s-dev', env_type: 'gitops', is_production: false },
    ] as never)
    const hostApp: Application = {
      ...app,
      takeover: undefined,
      deployment_locations: [
        { environment_id: 'env-host-1', environment_name: 'docker-dev', namespace: '' },
      ],
    }
    show(hostApp)
    expect(await screen.findByText('主机概览卡片 docker-dev')).toBeInTheDocument()
    await userEvent.click(screen.getByTestId('add-env-btn'))
    expect(await screen.findByText('docker-prod')).toBeInTheDocument()
    expect(screen.queryByText('k8s-dev')).not.toBeInTheDocument()
  })
})
