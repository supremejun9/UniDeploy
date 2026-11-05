import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DeploymentConsolePage from './DeploymentConsole'
import { createDeployment, getDeploymentStatus } from '../api/deployments'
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
  getDeploymentStatus: vi.fn(),
  getDeploymentApproval: vi.fn(),
  syncDeployment: vi.fn(),
  cancelDeployment: vi.fn(),
}))

const mockedApps = vi.mocked(listAllApplications)
const mockedImages = vi.mocked(listApplicationImages)
const mockedEnvs = vi.mocked(listEnvironments)
const mockedCreate = vi.mocked(createDeployment)
const mockedStatus = vi.mocked(getDeploymentStatus)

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
  vi.clearAllMocks()
  sessionStorage.clear()
  useAuthStore
    .getState()
    .setAuth({ id: 'console-user', username: 'dev', email: '', role: 'developer' })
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
  it('详情链接刷新后重新读取记录并恢复应用、镜像和环境', async () => {
    mockedEnvs.mockResolvedValue([makeEnv('env-1', 'dev', false)])
    const first = renderConsole('/deployments?deployment=d1')
    expect(await screen.findByText('部署状态')).toBeInTheDocument()
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1'), { timeout: 5000 })
    expect(sessionStorage.getItem('unideploy-last-deployment:console-user')).toBe('d1')
    first.unmount()
    renderConsole('/deployments?deployment=d1')
    expect(await screen.findByText('ArgoCD 实时状态：')).toBeInTheDocument()
    await waitFor(() => expect(mockedStatus).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1'), { timeout: 5000 })
    expect(screen.getAllByRole('combobox')[0].closest('.ant-select')).toHaveTextContent(
      'order-service',
    )
    expect(screen.getAllByRole('combobox')[1].closest('.ant-select')).toHaveTextContent('v9.9.9')
    expect(screen.getAllByRole('combobox')[2].closest('.ant-select')).toHaveTextContent('dev')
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
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1'))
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
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('gitops-app'))
    await pickSelectOption(1, /v9\.9\.9/)
    await pickSelectOption(2, 'zh')
    expect(screen.queryByText('其他')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: '部 署' }))
    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(1))
    expect(mockedCreate.mock.calls[0][0]).toEqual({
      application_id: 'gitops-app',
      environment_id: 'env-zh',
      image_tag: 'v9.9.9',
      description: undefined,
    })
    expect(screen.getByTestId('current-url')).toHaveTextContent('deployment=new-1')
  })

  it('接管应用预填镜像链接可直接发布，切换应用清除镜像与环境', async () => {
    await withGitOpsApplication()
    renderConsole('/deployments?application=gitops-app&image=v9.9.9')
    await waitFor(() => expect(screen.getByRole('button', { name: '部 署' })).toBeEnabled())
    expect(screen.getAllByRole('combobox')).toHaveLength(3)
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('gitops-app'))
    await pickSelectOption(0, 'order-service')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('app-1'))
    expect(screen.getByRole('button', { name: '部 署' })).toBeDisabled()
    expect(mockedCreate).not.toHaveBeenCalled()
  })

  it('绑定环境已停用时不能发起接管应用发布', async () => {
    await withGitOpsApplication()
    mockedEnvs.mockResolvedValue([makeEnv('other', '其他', false)])
    renderConsole('/deployments?application=gitops-app&image=v9.9.9')
    await waitFor(() => expect(mockedImages).toHaveBeenCalledWith('gitops-app'))
    expect(screen.getByRole('button', { name: '部 署' })).toBeDisabled()
    expect(mockedCreate).not.toHaveBeenCalled()
  })

  it('非 prod 环境点击部署直接发起，不弹确认框', async () => {
    const user = userEvent.setup()
    mockedEnvs.mockResolvedValue([makeEnv('env-dev', 'dev', false)])
    renderConsole()

    await pickSelectOption(0, 'order-service')
    await pickSelectOption(1, /v9\.9\.9/)
    await pickSelectOption(2, 'dev')
    // antd Button 两个汉字间自动插入空格，accessible name 为「部 署」
    await user.click(await screen.findByRole('button', { name: '部 署' }))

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
    await pickSelectOption(1, /v9\.9\.9/)
    await pickSelectOption(2, 'prod')

    await user.click(await screen.findByRole('button', { name: '部 署' }))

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
    await pickSelectOption(1, /v9\.9\.9/)
    await pickSelectOption(2, 'dev')
    await userEvent.click(await screen.findByRole('button', { name: '部 署' }))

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
    expect(screen.getByTestId('current-url')).toHaveTextContent('deployment=new-1')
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
    await pickSelectOption(1, /v9\.9\.9/)
    await pickSelectOption(2, 'dev')
    await userEvent.click(await screen.findByRole('button', { name: '部 署' }))
    await screen.findByText('迁移首部署工作负载差异确认')
    await userEvent.click(screen.getByRole('button', { name: '取 消' }))
    await waitFor(() =>
      expect(screen.queryByText('迁移首部署工作负载差异确认')).not.toBeInTheDocument(),
    )
    expect(mockedCreate).toHaveBeenCalledTimes(1)
  })
})
