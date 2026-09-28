import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DeploymentConsolePage from './DeploymentConsole'
import { createDeployment, getDeploymentStatus } from '../api/deployments'
import { listAllApplications, listApplicationImages } from '../api/applications'
import { listEnvironments } from '../api/environments'
import type { Environment } from '../types/environment'
import type { DeploymentRecord } from '../types/deployment'

vi.mock('../api/applications', () => ({
  listAllApplications: vi.fn(),
  listApplicationImages: vi.fn(),
}))
vi.mock('../api/environments', () => ({
  listEnvironments: vi.fn(),
}))
vi.mock('../api/deployments', () => ({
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
    application: { id: 'app-1', name: 'order-service' },
    environment: { id: 'env-1', name: 'dev' },
    ...overrides,
  }
}

function renderConsole(initial = '/deployments') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initial]}>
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
    candidates.find((el) => el.className.includes('ant-select-item-option-content')) ?? candidates[0]
  fireEvent.click(target)
}

beforeEach(() => {
  vi.clearAllMocks()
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
      registry_credential_id: '',
      created_by: 'admin',
      created_at: '2026-09-10T00:00:00Z',
      updated_at: '2026-09-10T00:00:00Z',
    },
  ])
  mockedImages.mockResolvedValue([{ tag: 'v9.9.9', created_at: '2026-09-10T00:00:00Z', size: 1024 }])
  mockedCreate.mockResolvedValue(makeRecord({ id: 'new-1', status: 'running' }))
  mockedStatus.mockResolvedValue({
    record: makeRecord({}),
    argocd: { health: 'Healthy', sync: 'Synced' },
    resources: [],
  })
})

describe('DeploymentConsole 部署发起', () => {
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
    expect(screen.getByText('部署失败，可在此排查 Pod 状态、最近事件（Warning 优先）与容器日志')).toBeInTheDocument()
    expect(screen.getAllByRole('tab', { name: /最近事件/ }).length).toBeGreaterThan(0)
  })
})
