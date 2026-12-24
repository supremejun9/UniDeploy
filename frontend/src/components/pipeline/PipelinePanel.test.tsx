import { beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, useLocation } from 'react-router-dom'
import PipelinePanel from './PipelinePanel'
import { getApplicationPipeline, listPipelineRuns, triggerPipelineBuild, upsertApplicationPipeline } from '../../api/pipelines'
import { listEnvironments } from '../../api/environments'
import { listBaseImageOptions, listBuildCredentialOptions } from '../../api/settings'
import { useAuthStore } from '../../stores/authStore'
import type { Pipeline } from '../../types/pipeline'

vi.mock('../../api/pipelines', async (original) => ({
  ...(await original<typeof import('../../api/pipelines')>()),
  getApplicationPipeline: vi.fn(), listPipelineRuns: vi.fn(), triggerPipelineBuild: vi.fn(), upsertApplicationPipeline: vi.fn(),
}))

vi.mock('../../api/settings', async (original) => ({
  ...(await original<typeof import('../../api/settings')>()),
  listBuildCredentialOptions: vi.fn(),
  listBaseImageOptions: vi.fn(),
}))

vi.mock('../../api/environments', async (original) => ({
  ...(await original<typeof import('../../api/environments')>()),
  listEnvironments: vi.fn(),
}))

const pipeline: Pipeline = {
  id: 'pipe-1', application_id: 'app-1', jenkins_job_name: 'team/office-bpm',
  jenkins_params: { BRANCH: 'main' }, variables: {}, auto_trigger: false, created_at: '', updated_at: '',
}

function show(onDeploy?: () => void) {
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <MemoryRouter><PipelinePanel applicationId="app-1" applicationName="office-bpm" onDeploy={onDeploy} /></MemoryRouter>
  </QueryClientProvider>)
}

beforeEach(() => {
  vi.resetAllMocks()
  useAuthStore.getState().setAuth({ id: 'user-1', username: 'owner', email: '', role: 'developer' })
  useAuthStore.getState().setPermissions(['pipelines:view', 'pipelines:configure', 'pipelines:trigger', 'deployments:create'])
  vi.mocked(getApplicationPipeline).mockResolvedValue(pipeline)
  vi.mocked(listPipelineRuns).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
  vi.mocked(listEnvironments).mockResolvedValue([
    { id: 'env-1', name: 'dev', k8s_cluster_url: '', argocd_url: '', registry_url: '', is_active: true, require_approval: false, default_approvers: [], is_production: false, rollback_require_approval: false, last_connection_status: 'unknown', last_connection_at: null, created_at: '', updated_at: '' },
  ])
  vi.mocked(upsertApplicationPipeline).mockResolvedValue(pipeline)
  vi.mocked(listBuildCredentialOptions).mockResolvedValue([
    { id: 'cred-mvn', name: 'nexus-maven', type: 'maven_settings' },
    { id: 'cred-git', name: 'gitlab-token', type: 'git_token', host: 'gitlab.company.com' },
  ])
  vi.mocked(listBaseImageOptions).mockResolvedValue([
    { id: 'img-jdk17', name: 'jdk17-native', image_ref: 'harbor.example.com/base/jdk:17' },
    { id: 'img-jdk21', name: 'jdk21-native', image_ref: 'harbor.example.com/base/jdk:21', remarks: 'JDK 21 基础镜像' },
  ])
})

it('未关联流水线时可配置已有 Jenkins Job', async () => {
  vi.mocked(getApplicationPipeline).mockRejectedValue({ response: { status: 404 } })
  show()
  await userEvent.click(await screen.findByRole('button', { name: /配置流水线/ }))
  await userEvent.type(screen.getByRole('textbox', { name: 'Jenkins Job 名' }), 'team/office-bpm')
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', {
    jenkins_job_name: 'team/office-bpm', jenkins_params: {}, variables: {}, provider: 'jenkins',
    native_dockerfile_path: '', native_base_image: '', native_build_credential_ids: [], auto_trigger: false,
  }))
})

it('流水线变量回显并可编辑后随保存提交', async () => {
  vi.mocked(getApplicationPipeline).mockResolvedValue({ ...pipeline, variables: { BRANCH: 'main', IMAGE_REF: 'app:v1' } })
  show()
  await userEvent.click(await screen.findByRole('button', { name: /修改配置/ }))
  // 已有变量按 key/value 行回显
  const nameInputs = screen.getAllByPlaceholderText('变量名，如 IMAGE_REF')
  expect(nameInputs).toHaveLength(2)
  expect(nameInputs[0]).toHaveValue('BRANCH')
  // 值 main 同时出现在默认参数行与变量行；app:v1 为变量行独有
  expect(screen.getAllByDisplayValue('main')).toHaveLength(2)
  // 编辑变量值后保存：variables 全量随 payload 提交
  const editInput = screen.getByDisplayValue('app:v1')
  await userEvent.clear(editInput)
  await userEvent.type(editInput, 'app:v2')
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', expect.objectContaining({
    variables: { BRANCH: 'main', IMAGE_REF: 'app:v2' },
  })))
})

it('可新增流水线变量行并随保存提交', async () => {
  show()
  await userEvent.click(await screen.findByRole('button', { name: /修改配置/ }))
  await userEvent.click(screen.getByRole('button', { name: /添加变量/ }))
  await userEvent.type(screen.getByPlaceholderText('变量名，如 IMAGE_REF'), 'IMAGE_REF')
  await userEvent.type(screen.getByPlaceholderText('值，如 harbor.example.com/app:v1'), 'harbor.example.com/team/app:v9')
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', expect.objectContaining({
    jenkins_params: { BRANCH: 'main' },
    variables: { IMAGE_REF: 'harbor.example.com/team/app:v9' },
  })))
})

it('存量 native 流水线打开弹窗回显 Dockerfile 路径并隐藏 Jenkins Job 名', async () => {
  vi.mocked(getApplicationPipeline).mockResolvedValue({
    ...pipeline, provider: 'native', native_config: { dockerfile_path: '/docker/Dockerfile' },
  })
  show()
  await userEvent.click(await screen.findByRole('button', { name: /修改配置/ }))
  expect(screen.queryByRole('textbox', { name: 'Jenkins Job 名' })).not.toBeInTheDocument()
  expect(screen.getByRole('textbox', { name: 'Dockerfile 路径' })).toHaveValue('/docker/Dockerfile')
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', {
    jenkins_job_name: '', jenkins_params: { BRANCH: 'main' }, variables: {}, provider: 'native',
    native_dockerfile_path: '/docker/Dockerfile', native_base_image: '', native_build_credential_ids: [], auto_trigger: false,
  }))
})

it('构建引擎选项不再提供原生构建', async () => {
  vi.mocked(getApplicationPipeline).mockRejectedValue({ response: { status: 404 } })
  show()
  await userEvent.click(await screen.findByRole('button', { name: /配置流水线/ }))
  expect(screen.queryByRole('radio', { name: /原生构建/ })).not.toBeInTheDocument()
  expect(screen.getByRole('radio', { name: 'Jenkins' })).toBeInTheDocument()
  expect(screen.getByRole('radio', { name: 'DAG 编排' })).toBeInTheDocument()
})

it('选择 DAG 引擎时隐藏单节点配置，保存后跳转编排画布', async () => {
  let pathname = ''
  function LocationProbe() {
    const loc = useLocation()
    pathname = loc.pathname
    return null
  }
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <LocationProbe />
        <PipelinePanel applicationId="app-1" applicationName="office-bpm" />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await userEvent.click(await screen.findByRole('button', { name: /修改配置/ }))
  await userEvent.click(screen.getByRole('radio', { name: 'DAG 编排' }))
  expect(screen.queryByRole('textbox', { name: 'Jenkins Job 名' })).not.toBeInTheDocument()
  expect(screen.queryByRole('textbox', { name: 'Dockerfile 路径' })).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: /保存并进入编排画布/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', expect.objectContaining({ provider: 'dag' })))
  await waitFor(() => expect(pathname).toBe('/pipelines/dag/pipe-1/edit'))
})

it('首次配置 DAG 进入编排画布时使用保存返回的流水线 ID', async () => {
  vi.mocked(getApplicationPipeline).mockRejectedValue({ response: { status: 404 } })
  vi.mocked(upsertApplicationPipeline).mockResolvedValue({ ...pipeline, id: 'pipe-new' })
  let pathname = ''
  function LocationProbe() {
    pathname = useLocation().pathname
    return null
  }
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <LocationProbe />
        <PipelinePanel applicationId="app-1" applicationName="office-bpm" />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await userEvent.click(await screen.findByRole('button', { name: /配置流水线/ }))
  await userEvent.click(screen.getByRole('radio', { name: 'DAG 编排' }))
  await userEvent.click(screen.getByRole('button', { name: /保存并进入编排画布/ }))
  await waitFor(() => expect(pathname).toBe('/pipelines/dag/pipe-new/edit'))
})

it('存量 native 流水线从镜像库下拉选择基础镜像后随保存提交', async () => {
  vi.mocked(getApplicationPipeline).mockResolvedValue({ ...pipeline, provider: 'native' })
  show()
  await userEvent.click(await screen.findByRole('button', { name: /修改配置/ }))

  // 基础镜像下拉：仅展示名称（镜像地址不可见），选中后镜像地址随 payload 提交
  const baseImageSelect = screen.getByRole('combobox', { name: '基础镜像' })
  await userEvent.click(baseImageSelect)
  await userEvent.click(await screen.findByText('jdk17-native'))
  await userEvent.keyboard('{Escape}')
  // 选中后 selector 展示名称（非镜像地址）
  const baseImageSelector = baseImageSelect.closest('.ant-select') as HTMLElement
  expect(baseImageSelector).toHaveTextContent('jdk17-native')
  expect(baseImageSelector).not.toHaveTextContent('harbor.example.com/base')

  // 构建凭证多选下拉：选项展示「名称 (类型)」，选中后随 payload 提交
  const credSelect = screen.getByRole('combobox', { name: '构建凭证' })
  await userEvent.click(credSelect)
  await userEvent.click(await screen.findByTitle('nexus-maven (Maven)'))
  await userEvent.click(screen.getByTitle('gitlab-token (Git Token)'))
  await userEvent.keyboard('{Escape}')

  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', expect.objectContaining({
    provider: 'native',
    native_base_image: 'harbor.example.com/base/jdk:17',
    native_build_credential_ids: ['cred-mvn', 'cred-git'],
  })))
})

it('存量手填的非库内镜像地址在弹窗中回显并随保存保留', async () => {
  vi.mocked(getApplicationPipeline).mockResolvedValue({
    ...pipeline,
    provider: 'native',
    native_config: { base_image: 'legacy-registry.example.com/private/jdk:11' },
  })
  show()
  await userEvent.click(await screen.findByRole('button', { name: /修改配置/ }))
  await screen.findByText('构建引擎')
  // 非库内地址以裸值兜底回显，保存时原样保留
  expect(screen.getByTitle('legacy-registry.example.com/private/jdk:11')).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', expect.objectContaining({
    provider: 'native',
    native_base_image: 'legacy-registry.example.com/private/jdk:11',
  })))
})

it('镜像库不可用时提示且可留空保存', async () => {
  vi.mocked(getApplicationPipeline).mockResolvedValue({ ...pipeline, provider: 'native' })
  vi.mocked(listBaseImageOptions).mockRejectedValue(new Error('boom'))
  show()
  await userEvent.click(await screen.findByRole('button', { name: /修改配置/ }))

  expect(screen.getByText(/镜像库暂不可用/)).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: /保\s*存/ }))
  await waitFor(() => expect(upsertApplicationPipeline).toHaveBeenCalledWith('app-1', expect.objectContaining({
    provider: 'native',
    native_base_image: '',
  })))
})

it('构建记录不按环境过滤：未产生部署的构建也展示并标注未部署', async () => {
  vi.mocked(listPipelineRuns).mockResolvedValue({ items: [
    {
      id: 'run-pure', pipeline_id: 'pipe-1', jenkins_build_id: 0, provider: 'dag', status: 'failed',
      triggered_by: 'owner', parameters: {}, started_at: null, finished_at: null,
      duration_seconds: null, created_at: '', updated_at: '', environment_ids: [],
    },
    {
      id: 'run-deployed', pipeline_id: 'pipe-1', jenkins_build_id: 3, provider: 'dag', status: 'success',
      triggered_by: 'owner', parameters: {}, started_at: null, finished_at: null,
      duration_seconds: 8, created_at: '', updated_at: '', environment_ids: ['env-1'],
    },
  ], total: 2, page: 1, page_size: 20 })
  show()

  expect(await screen.findByText('#run-pure')).toBeInTheDocument()
  expect(listPipelineRuns).toHaveBeenCalledWith(expect.not.objectContaining({ environment_id: expect.anything() }))
  expect(screen.getByText('未部署')).toBeInTheDocument()
  expect(screen.getByText('dev')).toBeInTheDocument()
})

it('构建历史展示来源徽标：Jenkins 蓝色 / Native 绿色', async () => {  vi.mocked(listPipelineRuns).mockResolvedValue({ items: [
    {
      id: 'run-j', pipeline_id: 'pipe-1', jenkins_build_id: 9, status: 'success', triggered_by: 'owner',
      parameters: {}, started_at: null, finished_at: null, duration_seconds: 5, created_at: '', updated_at: '',
    },
    {
      id: 'run-n', pipeline_id: 'pipe-1', jenkins_build_id: 0, provider: 'native', status: 'running',
      triggered_by: 'owner', parameters: {}, started_at: null, finished_at: null,
      duration_seconds: null, created_at: '', updated_at: '',
    },
  ], total: 2, page: 1, page_size: 20 })
  show()
  const jenkinsTag = await screen.findByText('Jenkins')
  expect(jenkinsTag).toHaveClass('ant-tag-blue')
  const nativeTag = await screen.findByText('Native')
  expect(nativeTag).toHaveClass('ant-tag-green')
})

it('构建成功后使用接管应用的 GitOps 发布入口', async () => {
  const onDeploy = vi.fn()
  vi.mocked(listPipelineRuns).mockResolvedValue({ items: [{
    id: 'run-1', pipeline_id: 'pipe-1', jenkins_build_id: 12, status: 'success', triggered_by: 'owner',
    parameters: {}, started_at: null, finished_at: null, duration_seconds: 10, created_at: '', updated_at: '',
  }], total: 1, page: 1, page_size: 20 })
  show(onDeploy)
  expect(await screen.findByText('#12')).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: /部署/ }))
  expect(onDeploy).toHaveBeenCalledOnce()
  expect(screen.queryByRole('button', { name: /重试/ })).not.toBeInTheDocument()
})

it('失败构建可带原 TAG 和参数重试', async () => {
  vi.mocked(listPipelineRuns).mockResolvedValue({ items: [{
    id: 'run-failed', pipeline_id: 'pipe-1', jenkins_build_id: 0, provider: 'dag', status: 'failed',
    triggered_by: 'owner', parameters: { TAG: 'release-20261119_1', BRANCH: 'main' },
    started_at: null, finished_at: null, duration_seconds: null, created_at: '', updated_at: '',
  }], total: 1, page: 1, page_size: 20 })
  vi.mocked(triggerPipelineBuild).mockReturnValue(new Promise(() => {}))
  show()

  await userEvent.click(await screen.findByRole('button', { name: /重试/ }, { timeout: 5000 }))
  const dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByText('release-20261119_1')).toBeInTheDocument()
  expect(within(dialog).getByDisplayValue('main')).toBeInTheDocument()
  await userEvent.click(within(dialog).getByRole('button', { name: /^触\s*发$/ }))
  await waitFor(() => expect(triggerPipelineBuild).toHaveBeenCalledWith('pipe-1', {
    BRANCH: 'main', TAG: 'release-20261119_1',
  }))
})

it('无流水线触发权限时不显示重试', async () => {
  useAuthStore.getState().setPermissions(['pipelines:view', 'deployments:create'])
  vi.mocked(listPipelineRuns).mockResolvedValue({ items: [{
    id: 'run-failed', pipeline_id: 'pipe-1', jenkins_build_id: 0, provider: 'dag', status: 'failed',
    triggered_by: 'owner', parameters: { TAG: 'release-20261119_1' },
    started_at: null, finished_at: null, duration_seconds: null, created_at: '', updated_at: '',
  }], total: 1, page: 1, page_size: 20 })
  show()

  expect(await screen.findByText('#run-fail')).toBeInTheDocument()
  expect(screen.queryByRole('button', { name: /重试/ })).not.toBeInTheDocument()
})

it('仅查看权限不显示配置或构建按钮', async () => {
  useAuthStore.getState().setPermissions(['pipelines:view'])
  show()
  await screen.findByText('team/office-bpm')
  expect(screen.queryByRole('button', { name: /立即构建/ })).not.toBeInTheDocument()
  expect(screen.queryByRole('button', { name: /修改配置/ })).not.toBeInTheDocument()
})

it('接口报错时显示错误与重试，不误报"尚未配置"', async () => {
  vi.mocked(getApplicationPipeline).mockRejectedValueOnce(new Error('boom'))
  show()
  expect(await screen.findByText('流水线加载失败')).toBeInTheDocument()
  expect(screen.queryByText(/尚未配置流水线/)).not.toBeInTheDocument()
  vi.mocked(getApplicationPipeline).mockResolvedValueOnce(pipeline)
  await userEvent.click(screen.getByRole('button', { name: /重\s*试/ }))
  expect(await screen.findByText('team/office-bpm')).toBeInTheDocument()
})

it('后端 404 视为未配置流水线，走空态引导而非错误告警', async () => {
  vi.mocked(getApplicationPipeline).mockRejectedValueOnce(
    Object.assign(new Error('Not Found'), { isAxiosError: true, response: { status: 404 } }),
  )
  show()
  expect(await screen.findByText(/尚未配置流水线/)).toBeInTheDocument()
  expect(screen.queryByText('流水线加载失败')).not.toBeInTheDocument()
})

it('按环境隔离：加载/保存携带 environment_id，进入画布锁定 env_id 与 env_name', async () => {
  vi.mocked(getApplicationPipeline).mockRejectedValueOnce(
    Object.assign(new Error('Not Found'), { isAxiosError: true, response: { status: 404 } }),
  )
  vi.mocked(upsertApplicationPipeline).mockResolvedValue({ ...pipeline, id: 'pipe-dev', provider: 'dag', environment_id: 'env-dev' })
  let search = ''
  function LocationProbe() {
    search = useLocation().search
    return null
  }
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <LocationProbe />
        <PipelinePanel applicationId="app-1" applicationName="office-bpm" environmentId="env-dev" environmentName="dev" />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  expect(await screen.findByText(/当前环境（dev）尚未配置流水线/)).toBeInTheDocument()
  expect(getApplicationPipeline).toHaveBeenCalledWith('app-1', 'env-dev')
  await userEvent.click(screen.getByRole('button', { name: /配置流水线/ }))
  await userEvent.click(screen.getByRole('radio', { name: 'DAG 编排' }))
  await userEvent.click(screen.getByRole('button', { name: /保存并进入编排画布/ }))
  await waitFor(() =>
    expect(upsertApplicationPipeline).toHaveBeenCalledWith(
      'app-1',
      expect.objectContaining({ environment_id: 'env-dev', provider: 'dag' }),
    ),
  )
  await waitFor(() => {
    const sp = new URLSearchParams(search)
    expect(sp.get('app_name')).toBe('office-bpm')
    expect(sp.get('env_id')).toBe('env-dev')
    expect(sp.get('env_name')).toBe('dev')
  })
})
