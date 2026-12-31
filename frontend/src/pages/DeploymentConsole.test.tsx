import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DeploymentConsolePage from './DeploymentConsole'
import { confirmDeploymentWrite, createDeployment, getDeploymentStatus, getDeploymentResources, getDeploymentEvents, getDeploymentPodLog, listDeployments } from '../api/deployments'
import { listAllApplications, listApplicationImages } from '../api/applications'
import { listEnvironments } from '../api/environments'
import type { Environment } from '../types/environment'
import type { DeploymentRecord } from '../types/deployment'
import { useAuthStore } from '../stores/authStore'

vi.mock('../api/applications', () => ({
  listAllApplications: vi.fn(),
  listApplicationImages: vi.fn(),
}))
vi.mock('../api/environments', () => ({
  listEnvironments: vi.fn(),
}))
// extractWorkloadChangeDetail 保留真实实现：40901 用例依赖它解析 axios 错误
vi.mock('../api/deployments', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/deployments')>()),
  createDeployment: vi.fn(),
  listDeployments: vi.fn(),
  getDeploymentStatus: vi.fn(),
  getDeploymentApproval: vi.fn(),
  syncDeployment: vi.fn(),
  cancelDeployment: vi.fn(),
  confirmDeploymentWrite: vi.fn(),
  getDeploymentResources: vi.fn(),
  getDeploymentEvents: vi.fn(),
  getDeploymentPodLog: vi.fn(),
}))

const mockedApps = vi.mocked(listAllApplications)
const mockedImages = vi.mocked(listApplicationImages)
const mockedEnvs = vi.mocked(listEnvironments)
const mockedCreate = vi.mocked(createDeployment)
const mockedRecent = vi.mocked(listDeployments)
const mockedStatus = vi.mocked(getDeploymentStatus)
const mockedResources = vi.mocked(getDeploymentResources)
const mockedEvents = vi.mocked(getDeploymentEvents)
const mockedPodLog = vi.mocked(getDeploymentPodLog)

function makeEnv(id: string, name: string, isProduction: boolean): Environment {
  return {
    id,
    name,
    k8s_cluster_url: 'https://k8s.example.com',
    argocd_url: 'https://argo.example.com',
    registry_url: 'reg.example.com',
    is_active: true,
    require_approval: isProduction,
    default_approvers: isProduction ? ['alice', 'bob'] : [],
    is_production: isProduction,
    rollback_require_approval: false,
    last_connection_status: 'healthy',
    last_connection_at: null,
    created_at: '2026-09-11T00:00:00Z',
    updated_at: '2026-09-11T00:00:00Z',
  }
}

function makeRecord(overrides: Partial<DeploymentRecord>): DeploymentRecord {
  return {
    id: 'd1',
    application_id: 'app-1',
    environment_id: 'env-1',
    image_tag: 'v9.9.9',
    status: 'pending',
    description: '',
    operator: 'dev',
    started_at: null,
    finished_at: null,
    duration_seconds: null,
    argocd_application_name: 'app-env',
    namespace: '',
    rollback_from: null,
    created_at: '2026-09-11T00:00:00Z',
    updated_at: '2026-09-11T00:00:00Z',
    application: { id: 'app-1', name: 'order-service' },
    environment: { id: 'env-1', name: 'dev' },
    ...overrides,
  }
}

function CurrentURL() {
  const location = useLocation()
  return (
    <span data-testid="current-url">
      {location.pathname}
      {location.search}
    </span>
  )
}

function renderConsole(initial = '/deployments') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initial]}>
        <CurrentURL />
        <Routes>
          <Route path="/deployments" element={<DeploymentConsolePage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

async function pickSelectOption(index: number, optionText: RegExp | string) {
  // antd Select 以 mousedown 打开下拉，选项渲染在 body 顶层；
  // findAllByText 会同时命中 rc-select 的 a11y 镜像节点（无点击处理器），
  // 必须点击真实下拉选项的 content 节点
  fireEvent.mouseDown(screen.getAllByRole('combobox')[index])
  const candidates = await screen.findAllByText(optionText)
  const target =
    candidates.find((el) => el.className.includes('ant-select-item-option-content')) ??
    candidates[0]
  fireEvent.click(target)
}

beforeEach(() => {
  vi.resetAllMocks()
  sessionStorage.clear()
  useAuthStore
    .getState()
    .setAuth({ id: 'console-user', username: 'dev', email: '', role: 'developer' })
  useAuthStore.getState().setPermissions(['deployments:view', 'deployments:create'])
  mockedRecent.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 5 } as never)
  mockedApps.mockResolvedValue([
    {
      id: 'app-1',
      name: 'order-service',
      git_repo: 'https://git.example.com/team/order-service.git',
      dockerfile_path: 'Dockerfile',
      default_replicas: 2,
      cpu_limit: '500m',
      memory_limit: '512Mi',
      registry_type: 'harbor',
      registry_url: 'reg.example.com/team',
      registry_project: '',
      registry_credential_id: '',
      created_by: 'admin',
      created_at: '2026-09-10T00:00:00Z',
      updated_at: '2026-09-10T00:00:00Z',
    },
  ])
  mockedImages.mockResolvedValue([
    { tag: 'v9.9.9', created_at: '2026-09-10T00:00:00Z', size: 1024 },
  ])
  mockedCreate.mockResolvedValue(makeRecord({ id: 'new-1', status: 'running' }))
  mockedStatus.mockResolvedValue({
    record: makeRecord({}),
    argocd: { health: 'Healthy', sync: 'Synced' },
    resources: [],
  })
})

describe('DeploymentConsole 部署发起', () => {
  it('从历史详情链接进入时聚焦正确的部署状态区域', async () => {
    mockedEnvs.mockResolvedValue([])
    renderConsole('/deployments?deployment=d1#deployment-details')
    expect(screen.getByRole('region', { name: '部署状态' })).toHaveFocus()
    await waitFor(() => expect(mockedStatus).toHaveBeenCalledWith('d1'))
  })

  it('详情链接刷新后只恢复跟踪状态，不回填发起表单', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    const first = renderConsole('/deployments?deployment=d1')
    expect(await screen.findByText('部署状态')).toBeInTheDocument()
    await waitFor(() =>
      expect(sessionStorage.getItem('unideploy-last-deployment:console-user')).toBe('d1'),
    )
    first.unmount()
    renderConsole('/deployments?deployment=d1')
    expect(await screen.findByText('ArgoCD 实时状态：')).toBeInTheDocument()
    await waitFor(() => expect(mockedStatus).toHaveBeenCalledTimes(2))
    // 打开部署详情不得把记录回填为新的发起表单，避免误点重复部署（B2）
    expect(mockedImages).not.toHaveBeenCalled()
    expect(screen.getAllByRole('combobox')[0].closest('.ant-select')).toHaveTextContent(
      '搜索并选择应用',
    )
    expect(screen.getAllByRole('combobox')[1].closest('.ant-select')).toHaveTextContent(
      '请先选择应用',
    )
    expect(screen.getAllByRole('combobox')[2].closest('.ant-select')).toHaveTextContent(
      '请先选择应用',
    )
    expect(mockedCreate).not.toHaveBeenCalled()
  })

  it('从菜单重新进入控制台恢复最近详情，并补回 URL；收起后不再恢复', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    sessionStorage.setItem('unideploy-last-deployment:console-user', 'd1')
    renderConsole()
    expect(await screen.findByText('ArgoCD 实时状态：')).toBeInTheDocument()
    expect(screen.getByTestId('current-url')).toHaveTextContent('/deployments?deployment=d1')
    await userEvent.click(screen.getByRole('button', { name: '收起详情' }))
    await waitFor(() => expect(screen.queryByText('部署状态')).not.toBeInTheDocument())
    expect(sessionStorage.getItem('unideploy-last-deployment:console-user')).toBeNull()
    expect(screen.getByTestId('current-url').textContent).toBe('/deployments')
    expect(mockedCreate).not.toHaveBeenCalled()
  })

  it('流水线预填新发布不恢复旧部署详情', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    sessionStorage.setItem('unideploy-last-deployment:console-user', 'd1')
    renderConsole('/deployments?application=app-1&image=v9.9.9')
    // 镜像 Tag 按环境构建配置定位：未选环境时不加载镜像列表
    await waitFor(() => expect(mockedImages).not.toHaveBeenCalled())
    expect(screen.queryByText('部署状态')).not.toBeInTheDocument()
    expect(mockedStatus).not.toHaveBeenCalled()
  })

  it('切换账号不会恢复其他账号的部署记录', async () => {
    mockedEnvs.mockResolvedValue([])
    sessionStorage.setItem('unideploy-last-deployment:other-user', 'd1')
    renderConsole()
    await waitFor(() => expect(mockedEnvs).toHaveBeenCalled())
    expect(screen.queryByText('部署状态')).not.toBeInTheDocument()
    expect(mockedStatus).not.toHaveBeenCalled()
  })

  it('详情读取失败显示错误并允许重试，不静默隐藏', async () => {
    mockedEnvs.mockResolvedValue([])
    mockedStatus.mockRejectedValueOnce(new Error('连接暂时失败'))
    renderConsole('/deployments?deployment=d1')
    expect(await screen.findByText(/部署详情加载失败/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /重\s*试/ }))
    expect(await screen.findByText('ArgoCD 实时状态：')).toBeInTheDocument()
    expect(screen.getByTestId('current-url')).toHaveTextContent('deployment=d1')
    expect(mockedCreate).not.toHaveBeenCalled()
  })
  async function withGitOpsApplication() {
    const normal = (await mockedApps())[0]
    mockedApps.mockResolvedValue([
      normal,
      {
        ...normal,
        id: 'gitops-app',
        name: 'office-bpm',
        takeover: {
          status: 'registered',
          environment_id: 'env-zh',
          namespace: 'kr-local',
          argocd_application: 'office-bpm-zh',
          project: 'zh',
          repo_url: 'https://git.example/config.git',
          revision: 'master',
          chart_path: 'templates/java-springboot',
          values_path: 'apps/office-bpm/values.yaml',
        },
      },
    ])
    mockedEnvs.mockResolvedValue([makeEnv('env-zh', 'zh', false)])
  }

  it('接管应用保留镜像版本和环境选择，发布所选镜像', async () => {
    await withGitOpsApplication()
    mockedEnvs.mockResolvedValue([makeEnv('env-zh', 'zh', false), makeEnv('other', '其他', false)])
    renderConsole()
    await pickSelectOption(0, 'office-bpm')
    expect(screen.getAllByRole('combobox')).toHaveLength(3)
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('gitops-app', 50, 'env-zh'))
    // 表单顺序：应用 → 目标环境 → 镜像版本；接管应用环境已绑定，只需选镜像
    await pickSelectOption(2, /v9\.9\.9/)
    expect(screen.queryByText('其他')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /发起部署/ }))
    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(1))
    expect(mockedCreate.mock.calls[0][0]).toEqual({
      application_id: 'gitops-app',
      environment_id: 'env-zh',
      image_tag: 'v9.9.9',
      description: undefined,
    })
    await waitFor(() =>
      expect(screen.getByTestId('current-url')).toHaveTextContent('deployment=new-1'),
    )
  })

  it('接管应用预填镜像链接可直接发布，切换应用清除镜像与环境', async () => {
    await withGitOpsApplication()
    renderConsole('/deployments?application=gitops-app&image=v9.9.9')
    await waitFor(() => expect(screen.getByRole('button', { name: /发起部署/ })).toBeEnabled())
    expect(screen.getAllByRole('combobox')).toHaveLength(3)
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('gitops-app', 50, 'env-zh'))
    await pickSelectOption(0, 'order-service')
    // 切换普通应用后环境被清空，镜像列表不再按环境加载
    expect(mockedImages).not.toHaveBeenCalledWith('app-1', 50, 'env-zh')
    expect(screen.getByRole('button', { name: /发起部署/ })).toBeDisabled()
    expect(mockedCreate).not.toHaveBeenCalled()
  })

  it('绑定环境已停用时不能发起接管应用发布', async () => {
    await withGitOpsApplication()
    mockedEnvs.mockResolvedValue([makeEnv('other', '其他', false)])
    renderConsole('/deployments?application=gitops-app&image=v9.9.9')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('gitops-app', 50, 'env-zh'))
    expect(screen.getByRole('button', { name: /发起部署/ })).toBeDisabled()
    expect(mockedCreate).not.toHaveBeenCalled()
  })

  it('切换目标环境后清空已选镜像，需按新环境重新选择', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-dev', 'dev', false), makeEnv('env-uat', 'uat', false)])
    renderConsole()

    await pickSelectOption(0, 'order-service')
    await pickSelectOption(1, 'dev')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1', 50, 'env-dev'))
    await pickSelectOption(2, /v9\.9\.9/)
    expect(await screen.findByRole('button', { name: /发起部署/ })).toBeEnabled()

    // 切到 uat：镜像 tag 清空，需按新环境仓库重新选择
    await pickSelectOption(1, 'uat')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1', 50, 'env-uat'))
    expect(screen.getByRole('button', { name: /发起部署/ })).toBeDisabled()
    expect(mockedCreate).not.toHaveBeenCalled()
  })

  it('非 prod 环境点击部署直接发起，不弹确认框', async () => {
    const user = userEvent.setup()
    mockedEnvs.mockResolvedValue([makeEnv('env-dev', 'dev', false)])
    renderConsole()

    await pickSelectOption(0, 'order-service')
    // 镜像列表按环境仓库加载：表单顺序为应用 → 环境 → 镜像
    await pickSelectOption(1, 'dev')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1', 50, 'env-dev'))
    await pickSelectOption(2, /v9\.9\.9/)
    // antd Button 按钮文案含「发起部署」，图标不影响按名称定位
    await user.click(await screen.findByRole('button', { name: /发起部署/ }))

    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(1))
    // useMutation 的 mutationFn 会附加 react-query 执行上下文作为第二参数
    expect(mockedCreate.mock.calls[0][0]).toEqual({
      application_id: 'app-1',
      environment_id: 'env-dev',
      image_tag: 'v9.9.9',
      description: undefined,
    })
    expect(screen.queryByText('生产环境部署确认')).not.toBeInTheDocument()
  })

  it('prod 环境点击部署先弹确认框，确认后才发起', async () => {
    const user = userEvent.setup()
    mockedEnvs.mockResolvedValue([makeEnv('env-prod', 'prod', true)])
    renderConsole()

    await pickSelectOption(0, 'order-service')
    await pickSelectOption(1, 'prod')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1', 50, 'env-prod'))
    await pickSelectOption(2, /v9\.9\.9/)

    await user.click(await screen.findByRole('button', { name: /发起部署/ }))

    // 弹出确认框并展示关键信息，此时尚未发起部署
    expect(await screen.findByText('生产环境部署确认')).toBeInTheDocument()
    // Select 回显与确认框内会同时出现应用名/镜像名，断言确认框内可见即可
    expect(screen.getAllByText('order-service').length).toBeGreaterThan(0)
    expect(screen.getAllByText('v9.9.9').length).toBeGreaterThan(0)
    expect(screen.getByText('alice、bob')).toBeInTheDocument()
    expect(mockedCreate).not.toHaveBeenCalled()

    // 确认按钮来自 Modal okText="确认部署"（超过两字不触发 antd 自动插空格）
    await user.click(screen.getByRole('button', { name: '确认部署' }))
    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(1))
    expect(mockedCreate.mock.calls[0][0]).toEqual({
      application_id: 'app-1',
      environment_id: 'env-prod',
      image_tag: 'v9.9.9',
      description: undefined,
    })
  })

  it('部署失败时原位展示失败下钻面板', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-dev', 'dev', false)])
    mockedStatus.mockResolvedValue({
      record: makeRecord({ status: 'failed' }),
      argocd: { health: 'Degraded', sync: 'Synced' },
      resources: [],
      error: undefined,
    })
    renderConsole('/deployments?deployment=d1')

    // 失败记录 + 原位下钻面板（资源树表格被面板替代）
    expect(await screen.findByText('失败下钻')).toBeInTheDocument()
    expect(
      screen.getByText('部署失败，可在此排查 Pod 状态、最近事件（Warning 优先）与容器日志'),
    ).toBeInTheDocument()
    expect(screen.getAllByRole('tab', { name: /最近事件/ }).length).toBeGreaterThan(0)
  })

  it('接管应用迁移首部署 40901 弹差异确认，确认后带 force 重提交', async () => {
    const axiosError = Object.assign(new Error('Request failed with status code 409'), {
      isAxiosError: true,
      response: {
        status: 409,
        data: {
          code: 40901,
          message: '接管应用迁移首次部署会变更工作负载，请核对差异详情后确认执行',
          detail: {
            type: 'workload_change_requires_confirmation',
            target_image: 'reg.example.com/team/order-service:v9.9.9',
            diff: [{ path: 'spec.replicas', existing: 3, rendered: 2 }],
          },
        },
      },
    })
    mockedEnvs.mockResolvedValue([makeEnv('env-dev', 'dev', false)])
    mockedCreate.mockRejectedValueOnce(axiosError)
    renderConsole()

    await pickSelectOption(0, 'order-service')
    await pickSelectOption(1, 'dev')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1', 50, 'env-dev'))
    await pickSelectOption(2, /v9\.9\.9/)
    await userEvent.click(await screen.findByRole('button', { name: /发起部署/ }))

    // 首次提交 40901 → 弹差异确认 Modal（含 diff），未发起第二次请求
    expect(await screen.findByText('迁移首部署工作负载差异确认')).toBeInTheDocument()
    expect(screen.getByText('spec.replicas')).toBeInTheDocument()
    expect(mockedCreate).toHaveBeenCalledTimes(1)

    await userEvent.click(screen.getByRole('button', { name: '确认执行部署' }))
    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(2))
    expect(mockedCreate.mock.calls[1][0]).toEqual({
      application_id: 'app-1',
      environment_id: 'env-dev',
      image_tag: 'v9.9.9',
      description: undefined,
      force: true,
    })
    // 确认后 Modal 关闭并进入部署跟踪
    await waitFor(() =>
      expect(screen.queryByText('迁移首部署工作负载差异确认')).not.toBeInTheDocument(),
    )
    await waitFor(() =>
      expect(screen.getByTestId('current-url')).toHaveTextContent('deployment=new-1'),
    )
  })

  it('迁移差异确认 Modal 点取消关闭，不带 force 重复提交', async () => {
    const axiosError = Object.assign(new Error('Request failed with status code 409'), {
      isAxiosError: true,
      response: {
        status: 409,
        data: {
          code: 40901,
          message: '接管应用迁移首次部署会变更工作负载，请核对差异详情后确认执行',
          detail: {
            type: 'workload_change_requires_confirmation',
            target_image: 'reg.example.com/team/order-service:v9.9.9',
            diff: [{ path: 'spec.replicas', existing: 3, rendered: 2 }],
          },
        },
      },
    })
    mockedEnvs.mockResolvedValue([makeEnv('env-dev', 'dev', false)])
    mockedCreate.mockRejectedValueOnce(axiosError)
    renderConsole()

    await pickSelectOption(0, 'order-service')
    await pickSelectOption(1, 'dev')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1', 50, 'env-dev'))
    await pickSelectOption(2, /v9\.9\.9/)
    await userEvent.click(await screen.findByRole('button', { name: /发起部署/ }))
    await screen.findByText('迁移首部署工作负载差异确认')
    await userEvent.click(screen.getByRole('button', { name: '取 消' }))
    await waitFor(() =>
      expect(screen.queryByText('迁移首部署工作负载差异确认')).not.toBeInTheDocument(),
    )
    expect(mockedCreate).toHaveBeenCalledTimes(1)
  })

  it('部署详情展示四阶段步骤条、关键信息网格与资源诊断入口', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    mockedStatus.mockResolvedValue({
      record: makeRecord({
        status: 'running',
        started_at: '2026-11-09T14:49:45Z',
        namespace: 'default',
        argocd_application_name: 'unideploy-dev',
        description: '修复登录超时问题',
      }),
      argocd: { health: 'Degraded', sync: 'Unknown' },
      resources: [
        { group: 'apps', kind: 'Deployment', namespace: 'default', name: 'unideploy', health: 'Degraded' },
      ],
    })
    renderConsole('/deployments?deployment=d1')

    expect(await screen.findByText('确认写入')).toBeInTheDocument()
    // 卡片标题与步骤条都含「发起部署」，这里只确认渲染存在即可
    expect(screen.getAllByText('发起部署').length).toBeGreaterThanOrEqual(1)
    expect(screen.getByText('ArgoCD 同步')).toBeInTheDocument()
    expect(screen.getByText('Pod 就绪')).toBeInTheDocument()
    // 关键信息网格（描述、ArgoCD 应用等独有字段）
    expect(screen.getByText('修复登录超时问题')).toBeInTheDocument()
    expect(screen.getByText('unideploy-dev')).toBeInTheDocument()
    // ArgoCD 顶部状态标签
    expect(screen.getByText('Health: Degraded')).toBeInTheDocument()
    expect(screen.getByText('Sync: Unknown')).toBeInTheDocument()
    // 资源表快捷诊断按钮
    expect(screen.getByRole('button', { name: /查看日志/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /查看 Events/ })).toBeInTheDocument()
  })

  it.each(['application_create', 'rollback_sync'] as const)('仅核验原发布的 %s 回执，不把旧健康冒认为本次成功', async (kind) => {
    useAuthStore.getState().setAuth({ id: 'console-user', username: 'admin', email: '', role: 'admin' })
    mockedEnvs.mockResolvedValue([])
    const record = makeRecord({ started_at: '2026-11-09T14:49:45Z' })
    mockedStatus.mockResolvedValue({
      record,
      unconfirmed_write: kind,
      argocd: { health: 'Healthy', sync: 'Synced' },
      resources: [{ group: 'apps', kind: 'Deployment', namespace: 'default', name: 'old-workload', health: 'Healthy' }],
    })
    vi.mocked(confirmDeploymentWrite).mockImplementationOnce(async () => {
      mockedStatus.mockResolvedValue({ record, applied_at: '2026-11-09T14:59:45Z', resources: [] })
      return record
    })
    renderConsole('/deployments?deployment=d1')
    const verify = await screen.findByRole('button', { name: '核验发布回执' })
    expect(screen.getByText('本次写入结果待确认')).toBeInTheDocument()
    expect(screen.queryByText('Health: Healthy')).not.toBeInTheDocument()
    expect(screen.queryByText('old-workload')).not.toBeInTheDocument()
    await userEvent.click(verify)
    const dialog = within(screen.getByRole('dialog'))
    const submit = dialog.getByRole('button', { name: '提交核验' })
    const reason = dialog.getByRole('textbox', { name: '核验依据或工单编号' })
    expect(submit).toBeDisabled()
    fireEvent.change(reason, { target: { value: '核'.repeat(334) } })
    expect(submit).toBeDisabled()
    fireEvent.change(reason, { target: { value: '  工单 UAT-112  ' } })
    await userEvent.click(submit)
    await waitFor(() => expect(vi.mocked(confirmDeploymentWrite).mock.calls).toEqual([['d1', '工单 UAT-112']]))
    expect(await screen.findByText('写入确认时间')).toBeInTheDocument()
    expect(screen.queryByText('部署成功')).not.toBeInTheDocument()
    expect(mockedCreate).not.toHaveBeenCalled()
  })

  it('非管理员可见待确认状态但不能核验', async () => {
    mockedEnvs.mockResolvedValue([])
    mockedStatus.mockResolvedValue({ record: makeRecord({}), unconfirmed_write: 'application_create' })
    renderConsole('/deployments?deployment=d1')
    expect(await screen.findByText('本次写入结果待确认')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '核验发布回执' })).not.toBeInTheDocument()
    expect(confirmDeploymentWrite).not.toHaveBeenCalled()
  })

  it('资源表「查看日志」打开诊断弹层，选择 Pod 后拉取日志', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    mockedStatus.mockResolvedValue({
      record: makeRecord({ status: 'running', started_at: '2026-11-09T14:49:45Z' }),
      argocd: { health: 'Healthy', sync: 'Synced' },
      resources: [
        { group: 'apps', kind: 'Deployment', namespace: 'default', name: 'unideploy', health: 'Healthy' },
      ],
    })
    mockedResources.mockResolvedValue([
      {
        name: 'unideploy',
        replicas: 1,
        ready: 1,
        available: 1,
        pods: [
          {
            name: 'unideploy-abc',
            status: 'Running',
            restarts: 0,
            start_time: null,
            containers: [
              { name: 'app', image: 'img', ready: true, restarts: 0, state: 'Running' },
            ],
          },
        ],
      },
    ])
    mockedEvents.mockResolvedValue([])
    mockedPodLog.mockResolvedValue({
      pod: 'unideploy-abc',
      container: 'app',
      fetched_at: '2026-11-09T15:00:00Z',
      log: 'hello\nworld',
    })
    renderConsole('/deployments?deployment=d1')

    expect(await screen.findByText('ArgoCD 实时状态：')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /查看日志/ }))
    expect(await screen.findByText('部署诊断')).toBeInTheDocument()
    // 弹层内 Pod 下拉为第 4 个 combobox（前 3 个为表单应用/镜像/环境）
    await pickSelectOption(3, 'unideploy-abc')
    await waitFor(() => expect(mockedPodLog).toHaveBeenCalledWith('d1', 'unideploy-abc', undefined, 1000, false))
    expect(await screen.findByText('hello')).toBeInTheDocument()
  })

  it('资源表「查看 Events」打开诊断弹层展示事件明细', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    mockedStatus.mockResolvedValue({
      record: makeRecord({ status: 'running', started_at: '2026-11-09T14:49:45Z' }),
      argocd: { health: 'Degraded', sync: 'Synced' },
      resources: [
        { group: 'apps', kind: 'Deployment', namespace: 'default', name: 'unideploy', health: 'Degraded' },
      ],
    })
    mockedResources.mockResolvedValue([])
    mockedEvents.mockResolvedValue([
      {
        first_seen: '2026-11-09T14:50:00Z',
        last_seen: '2026-11-09T14:51:00Z',
        type: 'Warning',
        reason: 'BackOff',
        message: 'Back-off restarting failed container',
        count: 3,
        object_name: 'unideploy-abc',
      },
    ])
    renderConsole('/deployments?deployment=d1')

    expect(await screen.findByText('ArgoCD 实时状态：')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /查看 Events/ }))
    expect(await screen.findByText('部署诊断')).toBeInTheDocument()
    expect(screen.getByText('BackOff')).toBeInTheDocument()
    expect(screen.getByText('Back-off restarting failed container')).toBeInTheDocument()
  })

  it('S3：携带 ?application=&env=&image= 进入时自动预填目标环境与镜像 Tag，首次选环境不清空预填 Tag', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false), makeEnv('env-2', 'prod', true)])
    mockedImages.mockResolvedValue([
      { tag: 'v2.3.4', pushed_at: '2026-12-17T00:00:00Z' },
    ] as never)
    renderConsole('/deployments?application=app-1&env=env-1&image=v2.3.4')
    expect(await screen.findByText(/dev · 无需审批/)).toBeInTheDocument()
    expect(screen.getAllByText('v2.3.4').length).toBeGreaterThan(0)
  })

  it('S13：仅当目标环境为活跃接管（registered）时展示托管横幅，rolled_back 不再误锁定或显示横幅', async () => {
    const normal = (await mockedApps())[0]
    mockedApps.mockResolvedValue([
      {
        ...normal,
        id: 'app-reg',
        name: 'app-registered',
        takeover: {
          status: 'registered',
          environment_id: 'env-1',
          namespace: 'default',
          argocd_application: 'app-reg-dev',
          project: 'dev',
          repo_url: 'https://git.example/ops.git',
          revision: 'main',
          chart_path: 'charts/app',
          values_path: 'apps/dev/app-reg/values.yaml',
        },
      },
      {
        ...normal,
        id: 'app-rb',
        name: 'app-rolled-back',
        takeover: {
          status: 'rolled_back',
          environment_id: 'env-1',
          namespace: 'default',
          argocd_application: 'app-rb-dev',
          project: 'dev',
          repo_url: 'https://git.example/ops.git',
          revision: 'main',
          chart_path: 'charts/app',
          values_path: 'apps/dev/app-rb/values.yaml',
        },
      },
    ])
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false), makeEnv('env-2', 'prod', true)])
    renderConsole()

    await pickSelectOption(0, 'app-registered')
    expect(await screen.findByText('当前环境处于接管托管状态')).toBeInTheDocument()

    await pickSelectOption(0, 'app-rolled-back')
    await waitFor(() =>
      expect(screen.queryByText('当前环境处于接管托管状态')).not.toBeInTheDocument(),
    )
    // rolled_back 可自由选择 prod 环境，不被 env-1 锁死
    await pickSelectOption(1, 'prod')
    expect(screen.queryByText('当前环境处于接管托管状态')).not.toBeInTheDocument()
  })

  it('过滤 host 主机环境，并在选中已冻结环境时展示冻结警告横幅', async () => {
    mockedApps.mockResolvedValue([
      {
        id: 'app-1',
        name: 'order-service',
        gitops_bindings: [{ environment_id: 'env-frozen' }],
      } as never,
    ])
    mockedEnvs.mockResolvedValue([
      { ...makeEnv('env-host', 'host-prod', false), env_type: 'host' },
      { ...makeEnv('env-frozen', 'prod', true), is_frozen: true, freeze_reason: '大促封网期间禁止变更' },
    ])
    mockedImages.mockResolvedValue([])
    mockedRecent.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 5 } as never)

    renderConsole()
    await pickSelectOption(0, 'order-service')

    fireEvent.mouseDown(screen.getAllByRole('combobox')[1])
    expect(await screen.findByText('prod', { selector: '.ant-select-item-option-content' })).toBeInTheDocument()
    expect(screen.queryByText('host-prod')).not.toBeInTheDocument()
    fireEvent.click(screen.getByText('prod', { selector: '.ant-select-item-option-content' }))

    const alert = await screen.findByTestId('env-frozen-alert')
    expect(alert).toHaveTextContent('该环境已冻结，当前禁止发布')
    expect(alert).toHaveTextContent('大促封网期间禁止变更')
  })

  it('K8s Deployment 环境展示「先发 1 台金丝雀验证」开关并透传 canary: true', async () => {
    const user = userEvent.setup()
    mockedApps.mockResolvedValue([
      {
        id: 'app-1',
        name: 'order-service',
        gitops_bindings: [{ environment_id: 'env-1', workload_kind: 'Deployment' }],
      } as never,
    ])
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    mockedImages.mockResolvedValue([{ tag: 'v2.5.0', created_at: '2026-12-31T08:00:00Z' }] as never)
    mockedRecent.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 5 } as never)
    mockedCreate.mockResolvedValue(makeRecord({ id: 'd-canary', canary_enabled: true, canary_status: 'verifying' }))

    renderConsole()
    await pickSelectOption(0, 'order-service')
    await pickSelectOption(1, 'dev')
    await pickSelectOption(2, /v2\.5\.0/)

    const canaryBox = await screen.findByTestId('console-canary-option')
    expect(canaryBox).toHaveTextContent('先发 1 台金丝雀验证')

    const canarySwitch = within(canaryBox).getByRole('switch', { name: '先发 1 台金丝雀验证' })
    await user.click(canarySwitch)
    expect(canarySwitch).toBeChecked()

    await user.click(screen.getByRole('button', { name: /发起金丝雀验证/ }))
    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(1))
    expect(mockedCreate.mock.calls[0][0]).toEqual({
      application_id: 'app-1',
      environment_id: 'env-1',
      image_tag: 'v2.5.0',
      description: undefined,
      canary: true,
    })
  })

  it('StatefulSet 工作负载不展示金丝雀开关', async () => {
    mockedApps.mockResolvedValue([
      {
        id: 'app-sts',
        name: 'redis-worker',
        gitops_bindings: [{ environment_id: 'env-1', workload_kind: 'StatefulSet' }],
      } as never,
    ])
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    mockedImages.mockResolvedValue([{ tag: 'v1.0.0', created_at: '2026-12-31T08:00:00Z' }] as never)
    mockedRecent.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 5 } as never)

    renderConsole()
    await pickSelectOption(0, 'redis-worker')
    await pickSelectOption(1, 'dev')
    await pickSelectOption(2, /v1\.0\.0/)

    expect(screen.queryByTestId('console-canary-option')).not.toBeInTheDocument()
  })
})
