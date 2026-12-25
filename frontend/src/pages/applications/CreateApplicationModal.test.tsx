import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createApplication } from '../../api/applications'
import { listEnvironments, listEnvironmentNamespaces } from '../../api/environments'
import { listBuildTemplateOptions, listCredentialOptions, listCredentialProjects } from '../../api/settings'
import { useAuthStore } from '../../stores/authStore'
import type { Environment } from '../../types/environment'
import CreateApplicationModal from './CreateApplicationModal'

vi.mock('../../api/applications', () => ({ createApplication: vi.fn() }))
vi.mock('../../api/environments', () => ({
  listEnvironments: vi.fn(),
  listEnvironmentNamespaces: vi.fn(),
}))
vi.mock('../../api/settings', () => ({
  listCredentialOptions: vi.fn(async () => []),
  listCredentialProjects: vi.fn(async () => []),
  listBuildTemplateOptions: vi.fn(async () => []),
  listBaseImageOptions: vi.fn(async () => []),
  listDeployHostOptions: vi.fn(async () => []),
}))

function renderModal() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <CreateApplicationModal open onClose={vi.fn()} onSuccess={vi.fn()} />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

async function choose(label: string, text: string) {
  fireEvent.mouseDown(screen.getByLabelText(label))
  fireEvent.click(await screen.findByText(text, { selector: '.ant-select-item-option-content' }))
}

async function nextStep() {
  fireEvent.click(screen.getByRole('button', { name: '下一步' }))
}

beforeEach(() => {
  vi.resetAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
  useAuthStore.getState().setPermissions(null)
  vi.mocked(listEnvironments).mockResolvedValue([
    { id: 'env-1', name: '测试环境' },
    { id: 'env-2', name: '另一个环境' },
  ] as Environment[])
  vi.mocked(listEnvironmentNamespaces).mockImplementation(async (id) =>
    id === 'env-1' ? ['kr-local'] : ['default'],
  )
  vi.mocked(listCredentialOptions).mockResolvedValue([
    { id: 'cred-1', name: 'harbor 主仓库', type: 'harbor', username: 'admin' },
  ])
  vi.mocked(listCredentialProjects).mockResolvedValue(['team'])
})

describe('创建应用名称空间', () => {
  it('从所选环境读取名称空间并随创建请求提交', async () => {
    renderModal()
    expect(screen.getByLabelText('命名空间')).toBeDisabled()
    fireEvent.change(screen.getByLabelText('应用名称'), { target: { value: 'unideploy' } })
    fireEvent.change(screen.getByLabelText('源码 Git 地址'), {
      target: { value: 'https://git.example/test.git' },
    })
    await choose('部署环境', '测试环境')
    await waitFor(() => expect(screen.getByLabelText('命名空间')).not.toBeDisabled())
    await choose('命名空间', 'kr-local')
    await nextStep()

    await choose('镜像凭证', 'harbor 主仓库（admin）')
    await choose('Harbor 项目', 'team')
    await nextStep()

    await screen.findByText('核对信息')
    fireEvent.click(screen.getByRole('button', { name: '创建应用' }))
    await waitFor(() =>
      expect(createApplication).toHaveBeenCalledWith(
        expect.objectContaining({
          environment_id: 'env-1',
          namespace: 'kr-local',
          name: 'unideploy',
          registry_type: 'harbor',
          registry_credential_id: 'cred-1',
          registry_project: 'team',
        }),
        expect.anything(),
      ),
    )
    expect(listEnvironmentNamespaces).toHaveBeenCalledWith('env-1')
  })

  it('S3：创建完成页主按钮为「去配置流水线」且隐藏「上一步」防重复提交', async () => {
    vi.mocked(createApplication).mockResolvedValue({
      id: 'app-new-1',
      name: 'unideploy',
    } as never)
    renderModal()
    fireEvent.change(screen.getByLabelText('应用名称'), { target: { value: 'unideploy' } })
    fireEvent.change(screen.getByLabelText('源码 Git 地址'), {
      target: { value: 'https://git.example/test.git' },
    })
    await choose('部署环境', '测试环境')
    await waitFor(() => expect(screen.getByLabelText('命名空间')).not.toBeDisabled())
    await choose('命名空间', 'kr-local')
    await nextStep()
    await choose('镜像凭证', 'harbor 主仓库（admin）')
    await choose('Harbor 项目', 'team')
    await nextStep()
    await screen.findByText('核对信息')
    fireEvent.click(screen.getByRole('button', { name: '创建应用' }))
    expect(await screen.findByRole('button', { name: '去配置流水线' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '发起首次部署' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '上一步' })).not.toBeInTheDocument()
  })

  it('切换环境后清空旧名称空间', async () => {
    renderModal()
    await choose('部署环境', '测试环境')
    await waitFor(() => expect(screen.getByLabelText('命名空间')).not.toBeDisabled())
    await choose('命名空间', 'kr-local')
    await choose('部署环境', '另一个环境')
    await waitFor(() => expect(listEnvironmentNamespaces).toHaveBeenCalledWith('env-2'))
    expect(
      document
        .querySelector('#namespace')
        ?.closest('.ant-select')
        ?.querySelector('.ant-select-selection-item'),
    ).toBeNull()
    expect(createApplication).not.toHaveBeenCalled()
  })

  it('读取失败时禁止创建并提供刷新入口', async () => {
    vi.mocked(listEnvironmentNamespaces).mockRejectedValue({
      isAxiosError: true,
      response: { data: { message: '集群不可达' } },
    })
    renderModal()
    await choose('部署环境', '测试环境')
    await screen.findByText('集群不可达')
    expect(screen.getByLabelText('命名空间')).toBeDisabled()
    expect(screen.getByRole('button', { name: /刷新命名空间/ })).toBeEnabled()
    await nextStep()
    // 名称空间读取失败时无法进入下一步，仍停留在基本信息
    expect(document.querySelector('.ud-wz-step.is-active')?.textContent).toContain('基本信息')
    expect(createApplication).not.toHaveBeenCalled()
  })

  it('弹窗未打开时不提前拉取凭证与模板字典', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <CreateApplicationModal open={false} onClose={vi.fn()} onSuccess={vi.fn()} />
        </QueryClientProvider>
      </MemoryRouter>,
    )
    expect(listEnvironments).not.toHaveBeenCalled()
    expect(listCredentialOptions).not.toHaveBeenCalled()
    expect(listBuildTemplateOptions).not.toHaveBeenCalled()
  })

  it('Step 4 完成页按角色权限动态展示 CTA（无部署/流水线配置权限时不显示无效按钮）', async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u2', username: 'viewer', email: 'v@b.c', role: 'developer' })
    useAuthStore.getState().setPermissions(['applications:view', 'applications:create'])
    vi.mocked(createApplication).mockResolvedValue({ id: 'app-new-2', name: 'demo-app' } as never)
    renderModal()
    fireEvent.change(screen.getByLabelText('应用名称'), { target: { value: 'demo-app' } })
    fireEvent.change(screen.getByLabelText('源码 Git 地址'), {
      target: { value: 'https://git.example/demo.git' },
    })
    await choose('部署环境', '测试环境')
    await waitFor(() => expect(screen.getByLabelText('命名空间')).not.toBeDisabled())
    await choose('命名空间', 'kr-local')
    await nextStep()
    await choose('镜像凭证', 'harbor 主仓库（admin）')
    await choose('Harbor 项目', 'team')
    await nextStep()
    await screen.findByText('核对信息')
    fireEvent.click(screen.getByRole('button', { name: '创建应用' }))
    expect(await screen.findByRole('button', { name: '查看应用详情' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '前往部署' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '去配置流水线' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '编辑构建配置' })).not.toBeInTheDocument()
  })

  it('v2.0：支持输入新建 RFC1123 Namespace、选择资源规格预设卡片与无端口后台 Worker 模式，并彻底去除 values.yaml 文案', async () => {
    vi.mocked(listEnvironments).mockResolvedValue([
      {
        id: 'env-dev',
        name: 'dev',
        allow_create_namespace: true,
        default_registry_credential_id: 'cred-1',
        default_registry_project: 'team',
      },
    ] as Environment[])
    vi.mocked(listEnvironmentNamespaces).mockResolvedValue(['default'])
    vi.mocked(createApplication).mockResolvedValue({ id: 'app-v2', name: 'order-worker' } as never)

    renderModal()
    expect(screen.queryByText(/values\.yaml/)).not.toBeInTheDocument()

    fireEvent.change(screen.getByLabelText('应用名称'), { target: { value: 'order-worker' } })
    fireEvent.change(screen.getByLabelText('源码 Git 地址'), {
      target: { value: 'https://git.example/order-worker.git' },
    })
    await choose('部署环境', 'dev')
    await waitFor(() => expect(screen.getByLabelText('命名空间')).not.toBeDisabled())

    // 直接输入集群尚不存在的新 Namespace
    const nsInput = screen.getByLabelText('命名空间')
    fireEvent.mouseDown(nsInput)
    fireEvent.change(nsInput, { target: { value: 'mall-dev' } })
    fireEvent.click(
      await screen.findByText(/mall-dev（新建 Namespace/, {
        selector: '.ant-select-item-option-content',
      }),
    )
    expect(await screen.findByText(/首次部署将自动创建该 Namespace/)).toBeInTheDocument()

    // 选择大内存 / Java 预设卡片 + 无端口后台 Worker
    fireEvent.click(screen.getByTestId('preset-card-large'))
    fireEvent.click(screen.getByRole('radio', { name: '无端口后台 Worker' }))

    await nextStep()
    // 已自动带入环境默认镜像凭证与项目
    expect(await screen.findByText(/已自动带入环境「dev」的默认镜像仓库配置/)).toBeInTheDocument()
    await nextStep()

    expect((await screen.findAllByText(/envs\/dev\/order-worker\//)).length).toBeGreaterThan(0)
    expect(screen.queryByText(/values\.yaml/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '创建应用' }))

    await waitFor(() =>
      expect(createApplication).toHaveBeenCalledWith(
        expect.objectContaining({
          environment_id: 'env-dev',
          namespace: 'mall-dev',
          name: 'order-worker',
          cpu_request: '500m',
          memory_request: '1Gi',
          cpu_limit: '2000m',
          memory_limit: '4Gi',
          service_port: 0,
          create_service: false,
        }),
        expect.anything(),
      ),
    )
  })
})
