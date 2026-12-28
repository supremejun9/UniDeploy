import { beforeEach, describe, it, expect, vi } from 'vitest'
import { render, screen, within, waitFor, fireEvent } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import {
  getApplicationValues,
  saveApplicationValues,
  listApplicationMembers,
} from '../../api/applications'
import { useAuthStore } from '../../stores/authStore'
import type { Application, ApplicationEnvPermissions } from '../../types/application'
import type { Environment } from '../../types/environment'

vi.mock('../../api/applications', () => ({
  getApplicationValues: vi.fn(),
  saveApplicationValues: vi.fn(),
  listApplicationMembers: vi.fn(),
}))

const content = `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - deployment.yaml
`

const app = { id: 'app-1', name: 'office-bpm' } as Application

function show(props?: {
  environmentId?: string
  environmentName?: string
  env?: Environment
  envPermissions?: ApplicationEnvPermissions
  onDirtyChange?: (dirty: boolean) => void
}) {
  return render(
    <MemoryRouter>
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
          })
        }
      >
        <DeploymentTemplatePanel app={app} {...props} />
      </QueryClientProvider>
    </MemoryRouter>,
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
    branch: 'main',
    kustomize_path: 'envs/dev/office-bpm',
    file_path: 'envs/dev/office-bpm/kustomization.yaml',
    content,
    last_commit_id: 'old',
  })
})

describe('多文件 Kustomize YAML 面板', () => {
  it('保留原文，确认后携带版本提交，只显示 GitLab 提交成功', async () => {
    vi.mocked(saveApplicationValues).mockResolvedValue({ commit_id: 'new' })
    show({ environmentName: 'dev' })
    await userEvent.click(await screen.findByRole('button', { name: '编辑 YAML' }))
    const editor = screen.getByRole('textbox', { name: 'values YAML' })
    expect(editor).toHaveValue(content)
    expect(screen.getByRole('button', { name: '同步 GitLab' })).toBeDisabled()
    const nextContent = `${content}# updated\n`
    fireEvent.change(editor, { target: { value: nextContent } })
    await userEvent.click(screen.getByRole('button', { name: '同步 GitLab' }))
    expect(saveApplicationValues).not.toHaveBeenCalled()
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByRole('textbox', { name: '修改前' })).toHaveValue(content)
    await userEvent.click(dialog.getByRole('button', { name: '确认提交' }))
    await waitFor(() =>
      expect(saveApplicationValues).toHaveBeenCalledWith(
        'app-1',
        {
          content: nextContent,
          last_commit_id: 'old',
          message: '',
        },
        undefined,
      ),
    )
    expect(await screen.findByText('已提交到 GitLab')).toBeInTheDocument()
  })

  it('409 乐观锁冲突时保留编辑内容并友好提示刷新最新基线', async () => {
    vi.mocked(saveApplicationValues).mockRejectedValue({
      isAxiosError: true,
      response: { status: 409, data: { message: 'base_commit_sha 冲突' } },
    })
    show({ environmentName: 'uat' })
    await userEvent.click(await screen.findByRole('button', { name: '编辑 YAML' }))
    const draft = `${content}# draft\n`
    fireEvent.change(screen.getByRole('textbox', { name: 'values YAML' }), {
      target: { value: draft },
    })
    await userEvent.click(screen.getByRole('button', { name: '同步 GitLab' }))
    await userEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', { name: '确认提交' }),
    )
    expect(await screen.findByText(/编辑内容已保留/)).toBeInTheDocument()
    expect(screen.getAllByText(/刷新最新基线/).length).toBeGreaterThan(0)
    expect(screen.getByRole('textbox', { name: 'values YAML' })).toHaveValue(draft)
  })

  it('多文件切换 + 生产环境强色标警示条 + 提交 YAML 变更审批闭环', async () => {
    vi.mocked(getApplicationValues).mockResolvedValue({
      repo_url: 'https://git.example/team/gitops-prod.git',
      branch: 'main',
      kustomize_path: 'envs/prod/office-bpm',
      file_path: 'envs/prod/office-bpm/kustomization.yaml',
      content,
      files: {
        'kustomization.yaml': content,
        'deployment.yaml': 'apiVersion: apps/v1\nkind: Deployment\n',
        'service.yaml': 'apiVersion: v1\nkind: Service\n',
      },
      rendered_yaml: 'apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: office-bpm\n',
      last_commit_id: 'sha-prod-1',
      requires_approval: true,
    })
    vi.mocked(saveApplicationValues).mockResolvedValue({
      pending_approval: true,
      deployment_id: 'dep-yaml-1',
    })

    show({
      environmentId: 'env-prod',
      environmentName: 'prod',
      env: { id: 'env-prod', name: 'prod', is_production: true, require_approval: true } as Environment,
    })

    const banner = await screen.findByTestId('yaml-env-color-banner')
    expect(banner).toHaveTextContent('PROD · 生产高危环境（prod）')
    expect(banner).toHaveTextContent(
      'https://git.example/team/gitops-prod.git / main / envs/prod/office-bpm/kustomization.yaml',
    )

    // 切换到 deployment.yaml 页签与 rendered.yaml 只读预览页签
    await userEvent.click(screen.getByRole('tab', { name: /deployment\.yaml/ }))
    expect(banner).toHaveTextContent('envs/prod/office-bpm/deployment.yaml')
    expect(screen.getByRole('textbox', { name: 'values YAML' })).toHaveValue(
      'apiVersion: apps/v1\nkind: Deployment\n',
    )

    await userEvent.click(screen.getByRole('tab', { name: /rendered\.yaml/ }))
    expect(screen.getByRole('button', { name: '编辑 YAML' })).toBeDisabled()

    await userEvent.click(screen.getByRole('tab', { name: /kustomization\.yaml/ }))
    await userEvent.click(screen.getByRole('button', { name: '编辑 YAML' }))
    fireEvent.change(screen.getByRole('textbox', { name: 'values YAML' }), {
      target: { value: `${content}# prod-patch\n` },
    })
    const submitApprovalBtn = screen.getByRole('button', { name: '提交 YAML 变更审批' })
    await userEvent.click(submitApprovalBtn)
    const dialog = within(await screen.findByRole('dialog'))
    await userEvent.click(dialog.getByRole('button', { name: '提交审批单' }))

    await waitFor(() =>
      expect(saveApplicationValues).toHaveBeenCalledWith(
        'app-1',
        expect.objectContaining({
          last_commit_id: 'sha-prod-1',
          base_commit_sha: 'sha-prod-1',
          files: expect.objectContaining({
            'kustomization.yaml': `${content}# prod-patch\n`,
          }),
        }),
        'env-prod',
      ),
    )
    expect(await screen.findByText('YAML 变更审批单已提交')).toBeInTheDocument()
  })

  it('普通成员只读；支持消费后端 envPermissions.can_edit_config 判定编辑权限', async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u2', username: 'member', email: 'm@b.c', role: 'developer' })
    vi.mocked(listApplicationMembers).mockResolvedValue([
      { user_id: 'u2', username: 'member', role: 'member', created_at: '' },
    ])
    const { unmount } = show()
    expect(await screen.findByRole('button', { name: '编辑 YAML' })).toBeDisabled()
    unmount()

    // 项目组继承 owner 时后端返回 can_edit_config: true，应放开编辑
    show({
      envPermissions: {
        effective_role: 'owner',
        can_edit_config: true,
      },
    })
    expect(await screen.findByRole('button', { name: '编辑 YAML' })).toBeEnabled()
  })

  it('编辑态切换至 rendered.yaml 只读页签时禁用提交，且审批提交成功后重置 dirty 为 false', async () => {
    const onDirtyChange = vi.fn()
    vi.mocked(getApplicationValues).mockResolvedValue({
      repo_url: 'https://git.example/team/gitops-prod.git',
      branch: 'main',
      kustomize_path: 'envs/prod/office-bpm',
      file_path: 'envs/prod/office-bpm/kustomization.yaml',
      content,
      files: {
        'kustomization.yaml': content,
        'deployment.yaml': 'apiVersion: apps/v1\nkind: Deployment\n',
      },
      rendered_yaml: 'apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: office-bpm\n',
      last_commit_id: 'sha-prod-2',
      requires_approval: true,
    })
    vi.mocked(saveApplicationValues).mockResolvedValue({
      pending_approval: true,
      deployment_id: 'dep-yaml-2',
    })

    show({
      environmentId: 'env-prod',
      environmentName: 'prod',
      env: { id: 'env-prod', name: 'prod', is_production: true, require_approval: true } as Environment,
      onDirtyChange,
    })

    await userEvent.click(await screen.findByRole('button', { name: '编辑 YAML' }))
    fireEvent.change(screen.getByRole('textbox', { name: 'values YAML' }), {
      target: { value: `${content}# dirty-change\n` },
    })
    expect(onDirtyChange).toHaveBeenLastCalledWith(true)

    // 切到 rendered.yaml 时必须禁用提交按钮，防止提交合成 __rendered__ 路径
    await userEvent.click(screen.getByRole('tab', { name: /rendered\.yaml/ }))
    expect(screen.getByRole('button', { name: '提交 YAML 变更审批' })).toBeDisabled()

    // 切回真实文件并提交审批单，成功后 dirty 应重置为 false
    await userEvent.click(screen.getByRole('tab', { name: /kustomization\.yaml/ }))
    await userEvent.click(screen.getByRole('button', { name: '提交 YAML 变更审批' }))
    const dialog = within(await screen.findByRole('dialog'))
    await userEvent.click(dialog.getByRole('button', { name: '提交审批单' }))

    await waitFor(() => expect(screen.getByText('YAML 变更审批单已提交')).toBeInTheDocument())
    expect(onDirtyChange).toHaveBeenLastCalledWith(false)
    expect(screen.getByText('与已加载版本一致')).toBeInTheDocument()
  })
})
