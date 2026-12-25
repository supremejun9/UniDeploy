import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import BusinessSecretsPanel from './BusinessSecretsPanel'
import {
  createApplicationSecret,
  deleteApplicationSecret,
  listApplicationSecrets,
  syncApplicationSecret,
  updateApplicationSecret,
} from '../../api/secrets'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'

vi.mock('../../api/secrets', () => ({
  listApplicationSecrets: vi.fn(),
  createApplicationSecret: vi.fn(),
  updateApplicationSecret: vi.fn(),
  deleteApplicationSecret: vi.fn(),
  syncApplicationSecret: vi.fn(),
}))

const mockApp = {
  id: 'app-1',
  name: 'pay-service',
} as Application

function renderPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <BusinessSecretsPanel app={mockApp} environmentId="env-prod" environmentName="prod" />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
  useAuthStore.getState().setPermissions(['applications:view', 'applications:edit'])
  vi.mocked(listApplicationSecrets).mockResolvedValue({
    items: [
      {
        id: 'sec-1',
        application_id: 'app-1',
        environment_id: 'env-prod',
        secret_name: 'pay-db-secret',
        description: '数据库连接密码',
        keys: ['DB_USER', 'DB_PASSWORD'],
        attach_env_from: true,
        last_synced_at: '2026-12-25T10:00:00Z',
        last_sync_error: '',
        created_by: 'admin',
        updated_by: 'admin',
        created_at: '2026-12-25T09:00:00Z',
        updated_at: '2026-12-25T10:00:00Z',
      },
    ],
  })
})

describe('BusinessSecretsPanel', () => {
  it('展示 AES-256-GCM 安全声明与密钥列表，支持立即同步与删除', async () => {
    const user = userEvent.setup()
    vi.mocked(syncApplicationSecret).mockResolvedValue({
      id: 'sec-1',
      application_id: 'app-1',
      environment_id: 'env-prod',
      secret_name: 'pay-db-secret',
      description: '数据库连接密码',
      keys: ['DB_USER', 'DB_PASSWORD'],
      attach_env_from: true,
      last_synced_at: '2026-12-25T10:05:00Z',
      last_sync_error: '',
      created_by: 'admin',
      updated_by: 'admin',
      created_at: '2026-12-25T09:00:00Z',
      updated_at: '2026-12-25T10:05:00Z',
    })
    vi.mocked(deleteApplicationSecret).mockResolvedValue({ deleted: true })

    renderPanel()

    expect(screen.getByTestId('secrets-security-banner')).toHaveTextContent(
      '所有密钥仅在平台 PostgreSQL 中 AES-256-GCM 加密存储并只写不回显，绝不进入 GitLab 仓库，仅通过集群窄权限 SSA 下发',
    )
    expect(await screen.findByText('pay-db-secret')).toBeInTheDocument()
    expect(screen.getByText('DB_USER')).toBeInTheDocument()
    expect(screen.getByText('DB_PASSWORD')).toBeInTheDocument()
    expect(screen.getByText('已同步')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /立即同步到集群/ }))
    await waitFor(() => expect(syncApplicationSecret).toHaveBeenCalledWith('app-1', 'sec-1'))

    await user.click(screen.getByRole('button', { name: /删\s*除/ }))
    const popBtns = document.querySelector('.ant-popconfirm-buttons') as HTMLElement
    await user.click(within(popBtns).getByRole('button', { name: /删\s*除/ }))
    await waitFor(() => expect(deleteApplicationSecret).toHaveBeenCalledWith('app-1', 'sec-1'))
  })

  it('新建弹窗拦截 unideploy-regcred- 前缀，合法填写后提交加密存储', async () => {
    const user = userEvent.setup()
    vi.mocked(createApplicationSecret).mockResolvedValue({
      id: 'sec-2',
      application_id: 'app-1',
      environment_id: 'env-prod',
      secret_name: 'redis-auth',
      description: '',
      keys: ['REDIS_PASS'],
      attach_env_from: true,
      created_by: 'admin',
      updated_by: 'admin',
      created_at: '2026-12-25T10:00:00Z',
      updated_at: '2026-12-25T10:00:00Z',
    })

    renderPanel()
    await screen.findByText('pay-db-secret')

    await user.click(screen.getByRole('button', { name: /新建加密 Secret/ }))
    const dialog = await screen.findByRole('dialog')
    const nameInput = within(dialog).getByLabelText('Secret 名称')
    await user.type(nameInput, 'unideploy-regcred-prod')
    await user.click(within(dialog).getByRole('button', { name: '创建并加密存储' }))

    expect(
      await within(dialog).findByText(/禁止使用平台保留前缀 unideploy-regcred-/),
    ).toBeInTheDocument()
    expect(createApplicationSecret).not.toHaveBeenCalled()

    await user.clear(nameInput)
    await user.type(nameInput, 'redis-auth')
    await user.type(within(dialog).getByPlaceholderText(/DB_PASSWORD/), 'REDIS_PASS')
    await user.type(within(dialog).getByPlaceholderText(/输入敏感值/), 's3cr3t!')
    await user.click(within(dialog).getByRole('button', { name: '创建并加密存储' }))

    await waitFor(() =>
      expect(createApplicationSecret).toHaveBeenCalledWith('app-1', {
        environment_id: 'env-prod',
        secret_name: 'redis-auth',
        description: undefined,
        data: { REDIS_PASS: 's3cr3t!' },
        attach_env_from: true,
        sync_now: true,
      }),
    )
  })

  it('更新密钥弹窗不回显旧明文并支持提交新键值对覆盖', async () => {
    const user = userEvent.setup()
    vi.mocked(updateApplicationSecret).mockResolvedValue({
      id: 'sec-1',
      application_id: 'app-1',
      environment_id: 'env-prod',
      secret_name: 'pay-db-secret',
      description: '数据库连接密码',
      keys: ['DB_USER', 'DB_PASSWORD'],
      attach_env_from: true,
      created_by: 'admin',
      updated_by: 'admin',
      created_at: '2026-12-25T09:00:00Z',
      updated_at: '2026-12-25T10:10:00Z',
    })

    renderPanel()
    await screen.findByText('pay-db-secret')

    await user.click(screen.getByRole('button', { name: /更新密钥/ }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('只写不回显策略')
    // 更新弹窗不预填任何密码框
    expect(within(dialog).queryByPlaceholderText(/输入敏感值/)).not.toBeInTheDocument()

    await user.click(within(dialog).getByRole('button', { name: /添加密钥键值/ }))
    await user.type(within(dialog).getByPlaceholderText(/DB_PASSWORD/), 'DB_PASSWORD')
    await user.type(within(dialog).getByPlaceholderText(/输入敏感值/), 'new-pass-2026')
    await user.click(within(dialog).getByRole('button', { name: '保存更新' }))

    await waitFor(() =>
      expect(updateApplicationSecret).toHaveBeenCalledWith(
        'app-1',
        'sec-1',
        expect.objectContaining({
          secret_name: 'pay-db-secret',
          data: { DB_PASSWORD: 'new-pass-2026' },
        }),
      ),
    )
  })
})
