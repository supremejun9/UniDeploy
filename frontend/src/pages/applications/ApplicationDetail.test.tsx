import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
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
  preflightEnvironmentOnboard,
  saveApplicationBuildConfig,
  updateApplication,
} from '../../api/applications'
import { listCredentialOptions, listCredentialProjects } from '../../api/settings'
import { listDeployments, syncDeployment, getDeploymentStatus } from '../../api/deployments'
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

it('自动毕业回查失败保留详情，收到新绑定后移除提示并显示原 ArgoCD 项目', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const awaiting = { ...app, graduation_attempted_at: '2026-09-23T10:19:41Z' }
  show(awaiting, client)
  expect(await screen.findByText('自动毕业尚未完成')).toBeInTheDocument()
  expect(screen.getByText(/最近尝试：2026-09-\d{2} \d{2}:\d{2}:\d{2}/)).toBeInTheDocument()
  vi.mocked(getApplication).mockRejectedValueOnce(new Error('offline'))
  await act(async () => { await client.invalidateQueries({ queryKey: ['application', app.id] }) })
  expect(screen.queryByText('应用详情加载失败')).not.toBeInTheDocument()
  expect(screen.getByText('自动毕业尚未完成')).toBeInTheDocument()

  const { status: registrationStatus, ...binding } = app.takeover!
  expect(registrationStatus).toBe('registered')
  vi.mocked(getApplication).mockResolvedValue({
    ...awaiting,
    takeover: undefined,
    gitops: { ...binding, project: 'original-project' },
    graduation_attempted_at: undefined,
  })
  await act(async () => { await client.invalidateQueries({ queryKey: ['application', app.id] }) })
  expect(await screen.findByText('ArgoCD 项目：original-project')).toBeInTheDocument()
  expect(screen.queryByText('自动毕业尚未完成')).not.toBeInTheDocument()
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
  it.each(['普通应用', '接管应用'])('%s 可以进入构建流程、应用设置和概览实例区', async (kind) => {
    show(kind === '普通应用' ? { ...app, takeover: undefined } : app)
    const pipelineTab = await screen.findByRole('tab', { name: /^构建流程/ })
    expect(pipelineTab).not.toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(pipelineTab)
    expect(
      await screen.findByText(kind === '普通应用' ? '流水线面板 app-1' : '流水线面板 app-1 @env-1'),
    ).toBeInTheDocument()
    // 部署配置收敛在「应用设置 → 部署配置」子页签：按环境读写 values 文件
    await userEvent.click(screen.getByRole('tab', { name: /^应用设置/ }))
    await userEvent.click(await screen.findByRole('tab', { name: /^部署配置/ }))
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
    await userEvent.click(await screen.findByRole('tab', { name: /^构建流程/ }))
    expect(screen.getByRole('button', { name: '打开部署控制台' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '打开 GitOps 发布' })).not.toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /^构建流程/ })).toHaveAttribute('aria-selected', 'true')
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
    await screen.findByText('已接管（托管中）')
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
    await userEvent.click(await screen.findByRole('button', { name: /编辑应用/ }))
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
    await userEvent.click(await screen.findByRole('button', { name: /编辑应用/ }))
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
    await screen.findByText('已接管（托管中）')
    expect(screen.queryByRole('button', { name: /编辑应用/ })).not.toBeInTheDocument()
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
    await screen.findByText('已接管（托管中）')
    await userEvent.click(screen.getByRole('tab', { name: /^构建流程/ }))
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
    await screen.findByText('已接管（托管中）')
    // 非法环境 ID 回退到默认环境（接管绑定），并 replace 掉脏参数
    await waitFor(() => expect(search).not.toContain('env='))
    expect(screen.getByText('apps/office-bpm/values.yaml')).toBeInTheDocument()
  })

  it('跨环境接管展示双环境选项卡，切换写入 ?env= 且概览按环境挑绑定', async () => {
    const { status: _reg, ...gitopsBinding } = app.takeover!
    const crossEnvApp: Application = {
      ...app,
      gitops: {
        ...gitopsBinding,
        environment_id: 'env-2',
        values_path: 'apps/uat/office-bpm/values.yaml',
        argocd_application: 'office-bpm-uat',
      },
    }
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      {
        environment_id: 'env-1',
        environment_name: 'dev',
        namespace: 'kr-local',
        desired_replicas: 1,
        ready_replicas: 1,
        containers: null,
        not_found: false,
      },
      {
        environment_id: 'env-2',
        environment_name: 'uat',
        namespace: 'office',
        desired_replicas: 2,
        ready_replicas: 2,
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
    // 默认选中第一个环境 dev，GitOps 卡显示 dev 的接管绑定；环境选项卡带接管状态小标签
    await screen.findByText('已接管（托管中）')
    expect(screen.getByRole('tab', { name: /^dev/ })).toHaveAttribute('aria-selected', 'true')
    expect(within(screen.getByRole('tab', { name: /^dev/ })).getByText('已接管')).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /^uat/ })).toBeInTheDocument()
    expect(within(screen.getByRole('tab', { name: /^uat/ })).getByText('已毕业')).toBeInTheDocument()
    expect(screen.getByText('apps/office-bpm/values.yaml')).toBeInTheDocument()
    // dev 为接管环境：页头显示「已接管（托管中）」，GitOps 卡显示接管绑定的 ArgoCD 应用
    expect(screen.getByText('office-bpm-zh')).toBeInTheDocument()
    expect(screen.getByText('已接管（托管中）')).toBeInTheDocument()
    // 切到 uat：URL 写入 env=env-2，GitOps 卡切换为毕业绑定
    await userEvent.click(screen.getByRole('tab', { name: /^uat/ }))
    expect(search).toContain('env=env-2')
    expect(await screen.findByText('apps/uat/office-bpm/values.yaml')).toBeInTheDocument()
    // uat 已毕业：ArgoCD 应用跟随当前环境，已接管胶囊与接管绑定提示不再显示
    expect(screen.getByText('office-bpm-uat')).toBeInTheDocument()
    expect(screen.queryByText('office-bpm-zh')).not.toBeInTheDocument()
    expect(screen.queryByText('已接管（托管中）')).not.toBeInTheDocument()
    expect(screen.queryByText(/当前展示接管中的绑定/)).not.toBeInTheDocument()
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
    await screen.findByText('已接管（托管中）')
    await userEvent.click(screen.getByRole('tab', { name: /^应用设置/ }))
    await userEvent.click(await screen.findByRole('tab', { name: /^部署配置/ }))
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
    expect(await screen.findByText('已接管（托管中）')).toBeInTheDocument()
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
    expect(await screen.findByText('已接管（托管中）')).toBeInTheDocument()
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
    await screen.findByText('已接管（托管中）')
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

  it('环境栏「接入环境」：集群无存量时选命名空间并初始化绑定后切入新环境', async () => {
    const graduated: Application = {
      ...app,
      takeover: undefined,
      gitops: {
        environment_id: 'env-1',
        namespace: 'kr-local',
        repo_url: 'https://git.example/config.git',
        revision: 'master',
        chart_path: 'templates/generic',
        values_path: 'apps/dev/office-bpm/values.yaml',
      },
    }
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'env-1', name: 'dev', is_production: false },
      { id: 'env-prod', name: 'prod', is_production: true },
    ] as never)
    vi.mocked(preflightEnvironmentOnboard).mockResolvedValue({
      environment_id: 'env-prod',
      environment_name: 'prod',
      status: 'ready',
      namespaces: ['default', 'kr-local'],
      suggested_namespace: 'kr-local',
    })
    vi.mocked(bindApplicationEnvironment).mockResolvedValue({
      environment_id: 'env-prod',
      namespace: 'kr-local',
      repo_url: 'https://git.example/configs.git',
      revision: 'master',
      chart_path: 'templates/generic',
      values_path: 'apps/prod/office-bpm/values.yaml',
    })
    show(graduated)
    const addBtn = await screen.findByTestId('add-env-btn')
    await userEvent.click(addBtn)
    await userEvent.click(await screen.findByText('prod'))
    expect(await screen.findByText('目标集群无存量同名负载，可安全接入')).toBeInTheDocument()
    const confirmBtn = screen.getByRole('button', { name: '确认接入并初始化配置' })
    await userEvent.click(confirmBtn)
    await waitFor(() => {
      expect(bindApplicationEnvironment).toHaveBeenCalledWith('app-1', {
        environment_id: 'env-prod',
        namespace: 'kr-local',
      })
    })
    expect(await screen.findByRole('tab', { name: /prod（生产）/ })).toHaveAttribute('aria-selected', 'true')
  })

  it('环境栏「接入环境」：目标集群存在存量同名负载时阻断并引导跳接管工作台（按 deployments:create 门控）', async () => {
    useAuthStore.getState().setPermissions(['applications:view', 'applications:edit', 'deployments:create'])
    const graduated: Application = {
      ...app,
      takeover: undefined,
      gitops: {
        environment_id: 'env-1',
        namespace: 'kr-local',
        repo_url: 'https://git.example/config.git',
        revision: 'master',
        chart_path: 'templates/generic',
        values_path: 'apps/uat/office-bpm/values.yaml',
      },
    }
    vi.mocked(getApplication).mockResolvedValue(graduated)
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'env-1', name: 'uat', is_production: false },
      { id: 'env-dev', name: 'dev', is_production: false },
    ] as never)
    vi.mocked(preflightEnvironmentOnboard).mockResolvedValue({
      environment_id: 'env-dev',
      environment_name: 'dev',
      status: 'existing_workload',
      reason: '目标环境 dev 集群中已存在同名存量 Deployment，建议前往接管工作台反推配置并安全收编',
      existing_deployments: [
        {
          name: 'office-bpm',
          namespace: 'kr-local',
          image: 'harbor.example.com/dist/office-bpm:1.0',
          replicas: 2,
          ready_replicas: 2,
          already_managed: false,
        },
      ],
    })
    function TakeoverEcho() {
      const loc = useLocation()
      return <div data-testid="takeover-loc">{`${loc.pathname}${loc.search}`}</div>
    }
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/applications/app-1']}>
          <Routes>
            <Route path="/applications/:id" element={<ApplicationDetailPage />} />
            <Route path="/takeover" element={<TakeoverEcho />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await userEvent.click(await screen.findByTestId('add-env-btn'))
    await userEvent.click(await screen.findByText('dev'))
    expect(await screen.findByText('该环境集群已存在存量同名负载，请走接管工作台反推收编')).toBeInTheDocument()
    expect(screen.getByText('harbor.example.com/dist/office-bpm:1.0')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: '前往接管工作台' }))
    expect(await screen.findByTestId('takeover-loc')).toHaveTextContent('/takeover?env=env-dev&q=office-bpm')
  })

  it('接管进行中时禁用「接入环境」入口，并展示托管状态横幅及毕业按钮', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([
      { id: 'env-1', name: 'uat', is_production: false },
      { id: 'env-dev', name: 'dev', is_production: false },
    ] as never)
    show(app)
    expect(await screen.findByTestId('add-env-btn')).toBeDisabled()
    const banner = await screen.findByTestId('takeover-status-banner')
    expect(banner).toHaveTextContent('正处于接管托管状态')
    expect(within(banner).getByRole('button', { name: /完成毕业/ })).toBeInTheDocument()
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
    expect(screen.getByRole('tab', { name: /^构建流程/ })).toBeInTheDocument()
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
