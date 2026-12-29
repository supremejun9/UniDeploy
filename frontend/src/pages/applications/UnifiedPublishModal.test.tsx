import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import UnifiedPublishModal from './UnifiedPublishModal'
import { createDeployment } from '../../api/deployments'
import { getApplicationPipeline } from '../../api/pipelines'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
import type { Environment } from '../../types/environment'

vi.mock('../../api/applications', () => ({
  listApplicationImages: vi.fn().mockResolvedValue([]),
}))
vi.mock('../../api/pipelines', () => ({
  getApplicationPipeline: vi.fn().mockResolvedValue(null),
  listPipelineGitRefs: vi.fn().mockResolvedValue({ branches: ['main', 'release/v1.0'], tags: ['v1.0.0'] }),
  triggerPipelineBuild: vi.fn(),
}))
vi.mock('../../api/deployments', () => ({
  createDeployment: vi.fn(),
  extractWorkloadChangeDetail: vi.fn(() => null),
}))

const mockApp = {
  id: 'app-1',
  name: 'pay-core',
} as Application

const gitopsEnv = {
  id: 'env-dev',
  name: 'dev',
  env_type: 'gitops',
  is_production: false,
} as Environment

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@b.c', role: 'admin' })
})

describe('UnifiedPublishModal 默认构建页签与金丝雀验证开关', () => {
  it('默认打开「从代码构建并发布」页签，切到「选择已有镜像版本」后展示金丝雀开关并透传 canary: true', async () => {
    const user = userEvent.setup()
    vi.mocked(createDeployment).mockResolvedValue({ id: 'dep-canary-1', status: 'running' } as never)

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <UnifiedPublishModal
            open
            app={mockApp}
            env={gitopsEnv}
            workloadKind="Deployment"
            onClose={vi.fn()}
            onOpenPipeline={vi.fn()}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('button', { name: '开始构建并发布' })).toBeInTheDocument()

    await user.click(within(dialog).getByText('选择已有镜像版本'))
    expect(within(dialog).getByTestId('publish-canary-option')).toBeInTheDocument()

    await user.type(within(dialog).getByRole('combobox'), 'v2.5.0')
    await user.click(within(dialog).getByRole('switch', { name: '先发 1 台金丝雀验证' }))
    await user.click(within(dialog).getByRole('button', { name: '确认发布' }))

    await waitFor(() =>
      expect(createDeployment).toHaveBeenCalledWith(
        expect.objectContaining({
          application_id: 'app-1',
          environment_id: 'env-dev',
          image_tag: 'v2.5.0',
          canary: true,
        }),
      ),
    )
  })

  it('StatefulSet / CronJob 工作负载在镜像发布页签不展示金丝雀验证开关', async () => {
    const user = userEvent.setup()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <UnifiedPublishModal
            open
            app={mockApp}
            env={gitopsEnv}
            workloadKind="StatefulSet"
            onClose={vi.fn()}
            onOpenPipeline={vi.fn()}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByText('选择已有镜像版本'))
    expect(within(dialog).queryByTestId('publish-canary-option')).not.toBeInTheDocument()
  })

  it('封网环境下：构建模式明确禁止强推，切至镜像模式勾选管理员紧急放行后携带 force: true', async () => {
    const user = userEvent.setup()
    vi.mocked(createDeployment).mockResolvedValue({ id: 'dep-force-1', status: 'running' } as never)
    const frozenEnv = {
      ...gitopsEnv,
      is_frozen: true,
      freeze_reason: '大促封网保护',
    } as Environment

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <UnifiedPublishModal
            open
            app={mockApp}
            env={frozenEnv}
            workloadKind="Deployment"
            onClose={vi.fn()}
            onOpenPipeline={vi.fn()}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByTestId('publish-freeze-banner')).toHaveTextContent('从代码构建并发布流水线不支持封网强推')
    expect(within(dialog).getByRole('button', { name: '开始构建并发布' })).toBeDisabled()

    await user.click(within(dialog).getByRole('button', { name: '切换至「选择已有镜像版本」' }))
    const confirmBtn = within(dialog).getByRole('button', { name: '确认发布' })
    expect(confirmBtn).toBeDisabled()

    await user.type(within(dialog).getByRole('combobox'), 'v3.0.1-hotfix')
    await user.click(within(dialog).getByRole('checkbox', { name: /管理员紧急放行/ }))
    expect(confirmBtn).toBeEnabled()

    await user.click(confirmBtn)
    await waitFor(() =>
      expect(createDeployment).toHaveBeenCalledWith(
        expect.objectContaining({
          application_id: 'app-1',
          environment_id: 'env-dev',
          image_tag: 'v3.0.1-hotfix',
          force: true,
        }),
      ),
    )
  })

  it('已配置流水线时（先挂载 buildForm）切到「选择已有镜像版本」并开启金丝雀可正常提交，不会因 Form 复用丢字段', async () => {
    const user = userEvent.setup()
    vi.mocked(getApplicationPipeline).mockResolvedValueOnce({ id: 'pipe-1', provider: 'dag' } as never)
    vi.mocked(createDeployment).mockResolvedValue({ id: 'dep-switched-1', status: 'running' } as never)

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <UnifiedPublishModal
            open
            app={mockApp}
            env={gitopsEnv}
            workloadKind="Deployment"
            onClose={vi.fn()}
            onOpenPipeline={vi.fn()}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const dialog = await screen.findByRole('dialog')
    // 确认 buildForm 已经真实挂载（渲染了构建镜像版本号输入框）
    await within(dialog).findByText('构建镜像版本号（Tag）')

    await user.click(within(dialog).getByText('选择已有镜像版本'))
    await user.type(within(dialog).getByRole('combobox'), '1.31-alpine-appuser')
    await user.click(within(dialog).getByRole('switch', { name: '先发 1 台金丝雀验证' }))
    await user.click(within(dialog).getByRole('button', { name: '确认发布' }))

    await waitFor(() =>
      expect(createDeployment).toHaveBeenCalledWith(
        expect.objectContaining({
          application_id: 'app-1',
          environment_id: 'env-dev',
          image_tag: '1.31-alpine-appuser',
          canary: true,
        }),
      ),
    )
  })
})
