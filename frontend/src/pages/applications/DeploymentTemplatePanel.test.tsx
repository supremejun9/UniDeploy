import { beforeEach, describe, it, expect, vi } from 'vitest'
import { render, screen, within, waitFor, fireEvent } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import {
  getApplicationValues,
  saveApplicationValues,
  listApplicationMembers,
} from '../../api/applications'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
vi.mock('../../api/applications', () => ({
  getApplicationValues: vi.fn(),
  saveApplicationValues: vi.fn(),
  listApplicationMembers: vi.fn(),
}))
const content = `# comment
app:
  name: office-bpm
  namespace: kr-local
replicas: 1
`
const app = { id: 'app-1', name: 'office-bpm', takeover: { status: 'registered' } } as Application
function show() {
  return render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <DeploymentTemplatePanel app={app} />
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
    chart_path: 'templates/java-springboot',
    content,
    last_commit_id: 'old',
  })
})
describe('部署模板', () => {
  it('保留原文，确认后携带版本提交，只显示 GitLab 提交成功', async () => {
    vi.mocked(saveApplicationValues).mockResolvedValue({ commit_id: 'new' })
    show()
    await userEvent.click(await screen.findByRole('button', { name: '编辑 values' }))
    const editor = screen.getByRole('textbox', { name: 'values YAML' })
    expect(editor).toHaveValue(content)
    expect(screen.getByRole('button', { name: '同步 GitLab' })).toBeDisabled()
    fireEvent.change(editor, { target: { value: content.replace('replicas: 1', 'replicas: 2') } })
    await userEvent.click(screen.getByRole('button', { name: '同步 GitLab' }))
    expect(saveApplicationValues).not.toHaveBeenCalled()
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByRole('textbox', { name: '修改前' })).toHaveValue(content)
    await userEvent.click(dialog.getByRole('button', { name: '确认提交' }))
    await waitFor(() =>
      expect(saveApplicationValues).toHaveBeenCalledWith(
        'app-1',
        {
          content: content.replace('replicas: 1', 'replicas: 2'),
          last_commit_id: 'old',
          message: '',
        },
        undefined,
      ),
    )
    expect(await screen.findByText('已提交到 GitLab')).toBeInTheDocument()
  })
  it('提交失败保留编辑内容', async () => {
    vi.mocked(saveApplicationValues).mockRejectedValue(new Error('conflict'))
    show()
    await userEvent.click(await screen.findByRole('button', { name: '编辑 values' }))
    fireEvent.change(screen.getByRole('textbox', { name: 'values YAML' }), {
      target: {
        value:
          content +
          `# draft
`,
      },
    })
    await userEvent.click(screen.getByRole('button', { name: '同步 GitLab' }))
    await userEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', { name: '确认提交' }),
    )
    expect(await screen.findByText(/编辑内容已保留/)).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'values YAML' })).toHaveValue(
      content +
        `# draft
`,
    )
  })
  it('普通成员只读', async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u2', username: 'member', email: 'm@b.c', role: 'developer' })
    vi.mocked(listApplicationMembers).mockResolvedValue([
      { user_id: 'u2', username: 'member', role: 'member', created_at: '' },
    ])
    show()
    expect(await screen.findByRole('button', { name: '编辑 values' })).toBeDisabled()
  })
})
