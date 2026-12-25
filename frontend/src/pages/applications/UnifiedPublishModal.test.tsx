import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import UnifiedPublishModal from './UnifiedPublishModal'
import { createDeployment } from '../../api/deployments'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'
import type { Environment } from '../../types/environment'

vi.mock('../../api/applications', () => ({
  listApplicationImages: vi.fn().mockResolvedValue([]),
}))
vi.mock('../../api/pipelines', () => ({
  getApplicationPipeline: vi.fn().mockResolvedValue(null),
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

describe('UnifiedPublishModal 金丝雀验证开关', () => {
  it('GitOps Deployment 工作负载展示「先发 1 台金丝雀验证」开关并透传 canary: true', async () => {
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

  it('StatefulSet / CronJob 工作负载不展示金丝雀验证开关', async () => {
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
    expect(within(dialog).queryByTestId('publish-canary-option')).not.toBeInTheDocument()
  })
})
