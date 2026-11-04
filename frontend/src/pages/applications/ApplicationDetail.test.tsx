import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import ApplicationDetailPage from './ApplicationDetail'
import {
  getApplication,
  getApplicationRuntimeConfig,
  getApplicationValues,
  updateApplication,
} from '../../api/applications'
import { listCredentialOptions, listCredentialProjects } from '../../api/settings'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'

vi.mock('../../api/applications', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/applications')>()),
  getApplication: vi.fn(),
  getApplicationValues: vi.fn(),
  updateApplication: vi.fn(),
  getApplicationRuntimeConfig: vi.fn(),
}))
vi.mock('../../api/settings', () => ({
  listCredentialOptions: vi.fn(async () => []),
  listCredentialProjects: vi.fn(async () => []),
}))
vi.mock('./DeploymentTemplatePanel', () => ({ default: () => <div>部署配置面板</div> }))
vi.mock('../../components/pipeline/PipelinePanel', () => ({
  default: ({ applicationId, onDeploy }: { applicationId: string; onDeploy?: () => void }) => (
    <div>
      流水线面板 {applicationId}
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

function show(application = app) {
  vi.mocked(getApplication).mockResolvedValue(application)
  return render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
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

describe('应用仓库编辑', () => {
  it.each(['普通应用', '接管应用'])('%s 可以进入流水线和 Pods 页签', async (kind) => {
    show(kind === '普通应用' ? { ...app, takeover: undefined } : app)
    const pipelineTab = await screen.findByRole('tab', { name: '流水线' })
    expect(pipelineTab).not.toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(pipelineTab)
    expect(await screen.findByText('流水线面板 app-1')).toBeInTheDocument()
    const podTab = screen.getByRole('tab', { name: 'Pods' })
    expect(podTab).not.toHaveAttribute('aria-disabled', 'true')
    await userEvent.click(podTab)
    expect(
      await screen.findByText(`Pod 面板 app-1 ${kind === '接管应用' ? 'env-1' : '全部环境'}`),
    ).toBeInTheDocument()
  })

  it('接管应用构建后的部署使用普通控制台入口', async () => {
    show()
    await userEvent.click(await screen.findByRole('tab', { name: '流水线' }))
    expect(screen.getByRole('button', { name: '打开部署控制台' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '打开 GitOps 发布' })).not.toBeInTheDocument()
    expect(screen.getByRole('tab', { name: '流水线' })).toHaveAttribute('aria-selected', 'true')
  })

  it('接管应用可只配置镜像仓库，地址按凭证与所选项目派生', async () => {
    show()
    await userEvent.click(await screen.findByRole('button', { name: /编辑应用/ }))
    expect(screen.queryByRole('textbox', { name: 'Dockerfile 路径' })).not.toBeInTheDocument()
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
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() =>
      expect(updateApplication).toHaveBeenCalledWith('app-1', {
        git_repo: '',
        dockerfile_path: undefined,
        registry_type: 'harbor',
        registry_url: undefined,
        registry_project: 'team-a',
        registry_credential_id: 'cred-1',
      }),
    )
  })

  it.each(['普通应用', '接管应用'])('%s 可以添加或修改源码仓库', async (kind) => {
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
        dockerfile_path: kind === '普通应用' ? '/Dockerfile' : undefined,
        registry_type: '',
        registry_url: undefined,
        registry_project: '',
        registry_credential_id: '',
      }),
    )
  })

  it('没有应用编辑权限时隐藏入口', async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u2', username: 'viewer', email: 'v@b.c', role: 'developer' })
    useAuthStore.getState().setPermissions(['applications:view'])
    show()
    await screen.findByText('未配置源码仓库')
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

  it('切 tab 写入 ?tab=，切回基本信息清参数', async () => {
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
    await screen.findByText('未配置源码仓库')
    await userEvent.click(screen.getByRole('tab', { name: '流水线' }))
    expect(search).toContain('tab=pipeline')
    await userEvent.click(screen.getByRole('tab', { name: '基本信息' }))
    expect(search).not.toContain('tab=')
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
    expect(await screen.findByText('未配置源码仓库')).toBeInTheDocument()
  })
})
