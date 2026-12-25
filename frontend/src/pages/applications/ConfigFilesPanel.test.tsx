import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import ConfigFilesPanel from './ConfigFilesPanel'
import { deleteConfigFile, listConfigFiles, upsertConfigFile } from '../../api/secrets'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'

vi.mock('../../api/secrets', () => ({
  listConfigFiles: vi.fn(),
  upsertConfigFile: vi.fn(),
  deleteConfigFile: vi.fn(),
}))

const mockApp = {
  id: 'app-1',
  name: 'order-api',
} as Application

function renderPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ConfigFilesPanel app={mockApp} environmentId="env-prod" environmentName="prod" />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
  useAuthStore.getState().setPermissions(['applications:view', 'applications:edit'])
  vi.mocked(listConfigFiles).mockResolvedValue({
    commit_sha: 'abc123456789',
    items: [
      {
        name: 'application.yaml',
        content: 'server:\n  port: 8080\n',
        config_map_name: 'order-api-cfg',
        mount_path: '/etc/app',
        as_env_from: true,
      },
    ],
  })
})

describe('ConfigFilesPanel', () => {
  it('展示 configMapGenerator 说明横幅与配置文件列表，并支持删除', async () => {
    const user = userEvent.setup()
    vi.mocked(deleteConfigFile).mockResolvedValue({ committed: true, commit_sha: 'def999' })

    renderPanel()

    expect(screen.getByTestId('config-files-info-banner')).toHaveTextContent('configMapGenerator')
    expect(await screen.findByText('application.yaml')).toBeInTheDocument()
    expect(screen.getByText('order-api-cfg')).toBeInTheDocument()
    expect(screen.getByText('/etc/app')).toBeInTheDocument()
    expect(screen.getByText('envFrom')).toBeInTheDocument()
    expect(screen.getByText('commit abc12345')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /删\s*除/ }))
    const popBtns = document.querySelector('.ant-popconfirm-buttons') as HTMLElement
    await user.click(within(popBtns).getByRole('button', { name: /删\s*除/ }))

    await waitFor(() =>
      expect(deleteConfigFile).toHaveBeenCalledWith('app-1', {
        environment_id: 'env-prod',
        name: 'application.yaml',
        base_commit_sha: 'abc123456789',
        description: '删除配置文件 application.yaml',
      }),
    )
  })

  it('新增配置文件提交后返回 approval_required 时展示「审批单已提交」提示', async () => {
    const user = userEvent.setup()
    vi.mocked(upsertConfigFile).mockResolvedValue({
      approval_required: true,
      deployment: { id: 'dep-cfg-1' } as never,
    })

    renderPanel()
    await screen.findByText('application.yaml')

    await user.click(screen.getByRole('button', { name: /新增配置文件/ }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText(/文件名/), 'logback.xml')
    await user.type(within(dialog).getByLabelText(/文件内容/), '<configuration />')
    await user.click(within(dialog).getByRole('button', { name: '保存并提交' }))

    await waitFor(() =>
      expect(upsertConfigFile).toHaveBeenCalledWith(
        'app-1',
        expect.objectContaining({
          environment_id: 'env-prod',
          name: 'logback.xml',
          content: '<configuration />',
          mount_path: '/etc/app',
          base_commit_sha: 'abc123456789',
        }),
      ),
    )

    expect(await screen.findByTestId('config-file-approval-alert')).toHaveTextContent('审批单已提交')
  })
})
