import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import dayjs from 'dayjs'
import CredentialSettingsPage from './CredentialSettings'
import NotificationSettingsPage from './NotificationSettings'
import {
  getCredentialReferences,
  getNotificationSettings,
  listCredentials,
  repushCredentialPullSecrets,
  testNotificationSettings,
} from '../../api/settings'

vi.mock('../../api/settings', () => ({
  listCredentials: vi.fn(),
  createCredential: vi.fn(),
  updateCredential: vi.fn(),
  deleteCredential: vi.fn(),
  testCredential: vi.fn(),
  getCredentialReferences: vi.fn(),
  repushCredentialPullSecrets: vi.fn(),
  getNotificationSettings: vi.fn(),
  updateNotificationSettings: vi.fn(),
  testNotificationSettings: vi.fn(),
}))

function wrap(ui: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('系统设置基建治理：凭证到期预警、引用反查、PullSecret 批量重推与通知测试', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('CredentialSettingsPage 展示到期预警标签，支持关联引用抽屉与一键重推 PullSecret 回执弹窗', async () => {
    const user = userEvent.setup()
    vi.mocked(listCredentials).mockResolvedValue([
      {
        id: 'cred-1',
        name: 'harbor-uat',
        type: 'harbor',
        username: 'robot$ci',
        registry_url: 'https://harbor.example.com',
        expires_at: dayjs().add(3, 'day').toISOString(),
        created_at: '2026-09-01T00:00:00Z',
        updated_at: '2026-09-01T00:00:00Z',
      },
      {
        id: 'cred-2',
        name: 'swr-prod',
        type: 'huaweicloud_swr',
        username: 'AK-PROD',
        region: 'cn-north-4',
        expires_at: dayjs().subtract(2, 'day').toISOString(),
        created_at: '2026-09-01T00:00:00Z',
        updated_at: '2026-09-01T00:00:00Z',
      },
    ])
    vi.mocked(getCredentialReferences).mockResolvedValue({
      total: 2,
      applications: [{ id: 'app-1', name: 'order-service', environment_name: 'uat' }],
      environments: [{ id: 'env-1', name: 'uat' }],
    })
    vi.mocked(repushCredentialPullSecrets).mockResolvedValue({
      total: 2,
      succeeded: 1,
      failed: 1,
      results: [
        { environment_name: 'uat', namespace: 'trade-uat', ok: true, message: '同步成功' },
        { environment_name: 'prod', namespace: 'trade-prod', ok: false, error: '连接集群超时' },
      ],
    })

    wrap(<CredentialSettingsPage />)

    expect(await screen.findByText('3 天后到期')).toBeInTheDocument()
    expect(screen.getByText('已过期')).toBeInTheDocument()

    // 点击第一行「更多 → 关联引用」打开抽屉
    await user.click(screen.getByRole('button', { name: '更多操作-harbor-uat' }))
    await user.click(await screen.findByRole('menuitem', { name: /关联引用/ }))
    await waitFor(() => expect(getCredentialReferences).toHaveBeenCalledWith('cred-1'))
    expect(await screen.findByText('order-service')).toBeInTheDocument()

    // 点击第一行「更多 → 重推 PullSecret」展示逐命名空间成功/失败回执
    await user.click(screen.getByRole('button', { name: '更多操作-harbor-uat' }))
    await user.click(await screen.findByRole('menuitem', { name: /重推 PullSecret/ }))
    await waitFor(() => expect(repushCredentialPullSecrets).toHaveBeenCalledWith('cred-1'))
    const modalTitle = await screen.findByText(/PullSecret 批量重推回执/, {
      selector: '.ant-modal-title',
    })
    const dialog = modalTitle.closest('.ant-modal') as HTMLElement
    expect(dialog).toHaveTextContent('成功 1，失败 1')
    expect(within(dialog).getByText('trade-uat')).toBeInTheDocument()
    expect(within(dialog).getByText('连接集群超时')).toBeInTheDocument()
  })

  it('NotificationSettingsPage 支持配置 external_url 与发送测试通知回显逐渠道结果', async () => {
    const user = userEvent.setup()
    vi.mocked(getNotificationSettings).mockResolvedValue({
      enabled: true,
      external_url: 'https://unideploy.example.com',
      dingtalk_webhook_url: '',
      dingtalk_secret: '',
      feishu_webhook_url: 'https://open.feishu.cn/hook/1',
      feishu_secret: '',
      wecom_webhook_url: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=1',
    })
    vi.mocked(testNotificationSettings).mockResolvedValue({
      ok: true,
      results: [
        { channel: 'feishu', ok: true, message: '已投递' },
        { channel: 'wecom', ok: false, error: 'key 无效' },
      ],
    })

    wrap(<NotificationSettingsPage />)

    expect(await screen.findByDisplayValue('https://unideploy.example.com')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /发送测试通知/ }))
    await waitFor(() => expect(testNotificationSettings).toHaveBeenCalledTimes(1))

    const result = await screen.findByTestId('notification-test-result')
    expect(result).toHaveTextContent('飞书机器人 · 成功')
    expect(result).toHaveTextContent('企业微信群机器人 · 失败')
    expect(result).toHaveTextContent('key 无效')
  })
})
