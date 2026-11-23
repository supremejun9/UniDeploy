import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ReplicaValue, ResourceLimits } from './DeploymentConfigEditor'
import ApplicationEditor from './ApplicationEditor'
import {
  getApplicationValues,
  listApplicationMembers,
  saveDeploymentConfig,
  updateApplication,
} from '../../api/applications'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'

vi.mock('../../api/applications', () => ({
  getApplicationValues: vi.fn(),
  listApplicationMembers: vi.fn(),
  saveDeploymentConfig: vi.fn(),
  updateApplication: vi.fn(),
}))

vi.mock('../../api/settings', () => ({
  listCredentialOptions: vi.fn(async () => []),
  listCredentialProjects: vi.fn(async () => []),
  listBuildTemplateOptions: vi.fn(async () => []),
}))

const config = {
  replicas: 0,
  containers: [
    { name: 'office-bpm', cpu_limit: '500m', memory_limit: '1Gi' },
    { name: 'sidecar', cpu_limit: '', memory_limit: '' },
  ],
}
const app = {
  id: 'app-1',
  name: 'office-bpm',
  git_repo: 'https://git.example/source.git',
  dockerfile_path: '/Dockerfile',
  default_replicas: 99,
  cpu_limit: 'wrong',
  memory_limit: 'wrong',
  deployment_config: config,
} as Application
function show(application = app) {
  return render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <ApplicationEditor app={application} />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.resetAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
  useAuthStore
    .getState()
    .setPermissions(['applications:view', 'applications:edit', 'deployments:create'])
  vi.mocked(getApplicationValues).mockResolvedValue({
    repo_url: 'https://git.example/team/config.git',
    branch: 'master',
    file_path: 'apps/office-bpm/values.yaml',
    chart_path: 'templates/generic',
    content: 'YAML snapshot',
    last_commit_id: 'old-sha',
    deployment_config: config,
  })
  vi.mocked(updateApplication).mockResolvedValue(app)
})

describe('副本和资源配置', () => {
  it('列表显示 YAML 中的零副本和各容器限制，缺失限制显示未限制', () => {
    render(
      <>
        <ReplicaValue app={app} />
        <ResourceLimits app={app} />
      </>,
    )
    expect(screen.getByText('0')).toBeInTheDocument()
    expect(screen.getByText('office-bpm: 500m / 1Gi')).toBeInTheDocument()
    expect(screen.getByText('sidecar: 未限制 / 未限制')).toBeInTheDocument()
    expect(screen.queryByText('99')).not.toBeInTheDocument()
  })
  it('读取失败时显示错误，不显示数据库默认值', () => {
    render(
      <>
        <ReplicaValue
          app={{ ...app, deployment_config: undefined, deployment_config_error: 'Git read failed' }}
        />
        <ResourceLimits app={{ ...app, deployment_config: undefined }} />
      </>,
    )
    expect(screen.getByText('读取失败')).toBeInTheDocument()
    expect(screen.getByText('未同步')).toBeInTheDocument()
    expect(screen.queryByText('99')).not.toBeInTheDocument()
  })
  it('有同步时间的快照正常渲染副本数', () => {
    render(
      <ReplicaValue
        app={{
          ...app,
          deployment_config_synced_at: '2026-10-11T10:00:00Z',
          deployment_config: {
            replicas: 2,
            containers: [{ name: 'app', cpu_limit: '500m', memory_limit: '1Gi' }],
          },
        }}
      />,
    )
    expect(screen.getByText('2')).toBeTruthy()
  })
  it('无配置且无错误时显示未同步', () => {
    render(<ResourceLimits app={{ ...app, deployment_config: undefined }} />)
    expect(screen.getByText('未同步')).toBeTruthy()
  })
  it('副本无配置且无错误时显示未同步', () => {
    render(<ReplicaValue app={{ ...app, deployment_config: undefined }} />)
    expect(screen.getByText('未同步')).toBeInTheDocument()
  })
  it('副本 Tooltip 展示 GitOps 同步时间', async () => {
    render(
      <ReplicaValue
        app={{
          ...app,
          deployment_config_synced_at: '2026-10-11T10:00:00Z',
          deployment_config: {
            replicas: 2,
            containers: [{ name: 'app', cpu_limit: '500m', memory_limit: '1Gi' }],
          },
        }}
      />,
    )
    fireEvent.mouseEnter(screen.getByText('2'))
    const tooltip = await screen.findByText(/GitOps 配置同步于/)
    expect(tooltip.closest('.ant-tooltip')).not.toBeNull()
  })
  it.each(['普通应用', '接管应用'])('%s 从 YAML 填表并携带版本提交指定容器的修改', async (kind) => {
    vi.mocked(saveDeploymentConfig).mockResolvedValue({ commit_id: 'new-sha' })
    show(
      kind === '接管应用'
        ? { ...app, takeover: { status: 'registered' } as Application['takeover'] }
        : app,
    )
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    const cpus = await screen.findAllByRole('textbox', { name: 'CPU 限制' })
    await waitFor(() => {
      expect(cpus[0]).toHaveValue('500m')
      expect(cpus[1]).toHaveValue('')
      expect(screen.getByRole('spinbutton', { name: '默认副本数' })).toHaveValue('0')
    })
    fireEvent.change(cpus[1], { target: { value: '200m' } })
    fireEvent.change(screen.getByRole('spinbutton', { name: '默认副本数' }), {
      target: { value: '3' },
    })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() =>
      expect(saveDeploymentConfig).toHaveBeenCalledWith('app-1', {
        last_commit_id: 'old-sha',
        replicas: 3,
        containers: [{ name: 'sidecar', cpu_limit: '200m', memory_limit: undefined }],
      }),
    )
  })
  it('版本冲突保留表单内容并允许重新加载', async () => {
    vi.mocked(saveDeploymentConfig).mockRejectedValue(new Error('版本冲突'))
    show()
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    const cpus = await screen.findAllByRole('textbox', { name: 'CPU 限制' })
    fireEvent.change(cpus[0], { target: { value: '750m' } })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(await screen.findByText(/修改内容已保留/)).toBeInTheDocument()
    expect(cpus[0]).toHaveValue('750m')
    expect(screen.getByRole('button', { name: '重新加载' })).toBeEnabled()
  })
  it('同一个弹窗同时保存仓库和 YAML，仓库接口不接收副本或资源字段', async () => {
    vi.mocked(saveDeploymentConfig).mockResolvedValue({ commit_id: 'new-sha' })
    show()
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    const replicas = await screen.findByRole('spinbutton', { name: '默认副本数' })
    expect(screen.queryByRole('button', { name: '编辑仓库' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '编辑副本和资源' })).not.toBeInTheDocument()
    fireEvent.change(screen.getByRole('textbox', { name: '源码 Git 仓库地址' }), {
      target: { value: 'https://git.example/new-source.git' },
    })
    fireEvent.change(replicas, { target: { value: '2' } })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() =>
      expect(saveDeploymentConfig).toHaveBeenCalledWith('app-1', {
        last_commit_id: 'old-sha',
        replicas: 2,
        containers: [],
      }),
    )
    expect(updateApplication).toHaveBeenCalledWith('app-1', {
      git_repo: 'https://git.example/new-source.git',
      dockerfile_source: 'repo',
      dockerfile_path: '/Dockerfile',
      registry_type: '',
      registry_url: undefined,
      registry_project: '',
      registry_credential_id: '',
    })
    expect(vi.mocked(updateApplication).mock.invocationCallOrder[0]).toBeLessThan(
      vi.mocked(saveDeploymentConfig).mock.invocationCallOrder[0],
    )
  })
  it('仓库保存后 Git 同步失败会保留输入，重试不重复保存仓库', async () => {
    vi.mocked(saveDeploymentConfig)
      .mockRejectedValueOnce({ isAxiosError: true, response: { data: { message: '版本冲突' } } })
      .mockResolvedValueOnce({ commit_id: 'new-sha' })
    show()
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    const replicas = await screen.findByRole('spinbutton', { name: '默认副本数' })
    fireEvent.change(screen.getByRole('textbox', { name: '源码 Git 仓库地址' }), {
      target: { value: 'https://git.example/new-source.git' },
    })
    fireEvent.change(replicas, { target: { value: '2' } })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(await screen.findByText(/仓库信息已保存，副本和资源同步失败/)).toBeInTheDocument()
    expect(replicas).toHaveValue('2')
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(saveDeploymentConfig).toHaveBeenCalledTimes(2))
    expect(updateApplication).toHaveBeenCalledTimes(1)
  })
  it('仓库保存失败时不提交 YAML，两个区域的修改都保留', async () => {
    vi.mocked(updateApplication).mockRejectedValue({
      isAxiosError: true,
      response: { data: { message: '仓库地址无效' } },
    })
    show()
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    const replicas = await screen.findByRole('spinbutton', { name: '默认副本数' })
    fireEvent.change(screen.getByRole('textbox', { name: '源码 Git 仓库地址' }), {
      target: { value: 'https://git.example/new-source.git' },
    })
    fireEvent.change(replicas, { target: { value: '2' } })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(await screen.findByText('仓库地址无效')).toBeInTheDocument()
    expect(replicas).toHaveValue('2')
    expect(saveDeploymentConfig).not.toHaveBeenCalled()
  })
  it('没有修改时直接关闭，不产生空 Git 提交', async () => {
    show()
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    await screen.findByRole('spinbutton', { name: '默认副本数' })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(await screen.findByText('没有需要保存的修改')).toBeInTheDocument()
    expect(updateApplication).not.toHaveBeenCalled()
    expect(saveDeploymentConfig).not.toHaveBeenCalled()
  })
  it('毕业后纯镜像应用源码仓库可留空保存，普通应用清空被必填拦截', async () => {
    vi.mocked(saveDeploymentConfig).mockResolvedValue({ commit_id: 'new-sha' })
    const graduated = {
      ...app,
      git_repo: '',
      gitops: {
        repo_url: 'https://git.example/team/config.git',
        revision: 'master',
        chart_path: 'templates/generic',
        values_path: 'apps/office-bpm/values.yaml',
      },
    } as Application
    const { unmount } = show(graduated)
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    const replicas = await screen.findByRole('spinbutton', { name: '默认副本数' })
    expect(screen.getByRole('textbox', { name: '源码 Git 仓库地址' })).toHaveValue('')
    expect(screen.getByText(/可留空（纯镜像应用）/)).toBeInTheDocument()
    fireEvent.change(replicas, { target: { value: '2' } })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(saveDeploymentConfig).toHaveBeenCalledTimes(1))
    expect(screen.queryByText('Git 仓库地址不能为空')).not.toBeInTheDocument()
    unmount()

    show()
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    await screen.findByRole('spinbutton', { name: '默认副本数' })
    fireEvent.change(screen.getByRole('textbox', { name: '源码 Git 仓库地址' }), {
      target: { value: '' },
    })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(await screen.findByText('Git 仓库地址不能为空')).toBeInTheDocument()
    expect(updateApplication).not.toHaveBeenCalled()
  })
  it('普通成员和需要审批的环境只能读取', async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u2', username: 'member', email: 'm@b.c', role: 'developer' })
    vi.mocked(listApplicationMembers).mockResolvedValue([
      { user_id: 'u2', username: 'member', role: 'member', created_at: '' },
    ])
    vi.mocked(getApplicationValues).mockResolvedValue({
      repo_url: 'repo',
      branch: 'main',
      chart_path: 'templates/generic',
      file_path: 'apps/office-bpm/values.yaml',
      content: '',
      last_commit_id: 'old',
      deployment_config: config,
      read_only_reason: '该环境要求审批',
    })
    show()
    await userEvent.click(screen.getByRole('button', { name: '编辑应用' }))
    expect(await screen.findByText('该环境要求审批')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '保存' })).toBeEnabled()
    expect(screen.getByRole('spinbutton', { name: '默认副本数' })).toBeDisabled()
    expect(screen.getByRole('textbox', { name: '源码 Git 仓库地址' })).toBeEnabled()
    fireEvent.change(screen.getByRole('textbox', { name: '源码 Git 仓库地址' }), {
      target: { value: 'https://git.example/new-source.git' },
    })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(updateApplication).toHaveBeenCalledTimes(1))
    expect(saveDeploymentConfig).not.toHaveBeenCalled()
  })
})
