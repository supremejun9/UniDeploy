import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DetailHeader from './DetailHeader'
import { graduateApplication } from '../../api/applications'
import { useAuthStore } from '../../stores/authStore'
import type { Application } from '../../types/application'

vi.mock('../../api/applications', () => ({
  graduateApplication: vi.fn(),
}))
vi.mock('./ApplicationEditor', () => ({ default: () => <div /> }))

function app(overrides: Partial<Application>): Application {
  return {
    id: 'a1',
    name: 'app-a',
    git_repo: 'https://git.example.com/team/app-a.git',
    dockerfile_path: '/Dockerfile',
    default_replicas: 1,
    cpu_limit: '500m',
    memory_limit: '1Gi',
    registry_type: '',
    registry_url: '',
    registry_project: '',
    registry_credential_id: '',
    created_by: 'admin',
    created_at: '2026-09-24T00:00:00Z',
    updated_at: '2026-09-24T00:00:00Z',
    ...overrides,
  }
}

function renderHeader(appObj: Application) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DetailHeader app={appObj} onSync={() => {}} syncing={false} syncDisabled onOpenLogs={() => {}} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useAuthStore.getState().setAuth({ id: 'u1', username: 'admin', email: 'a@a.b', role: 'admin' })
  useAuthStore.getState().setPermissions(['applications:edit', 'applications:view'])
})

describe('DetailHeader 接管状态与毕业入口', () => {
  it('registered 应用展示接管中胶囊与毕业菜单，确认后调用毕业接口', async () => {
    const user = userEvent.setup()
    vi.mocked(graduateApplication).mockResolvedValue(undefined)
    renderHeader(app({
      takeover: {
        status: 'registered',
        environment_id: 'env-1',
        namespace: 'ns',
        argocd_application: 'app-a-dev',
        project: 'dev',
        repo_url: 'https://git.example.com/devops/gitops-configs.git',
        revision: 'master',
        chart_path: 'templates/java-springboot',
        values_path: 'apps/dev/app-a/values.yaml',
      },
    }))
    expect(screen.getByText('接管中')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '更多操作' }))
    await user.click(await screen.findByText('毕业（归属转移）'))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('绑定元组随登记快照留痕')
    await user.click(within(dialog).getByRole('button', { name: /确\s*认\s*毕\s*业/ }))
    await waitFor(() => expect(graduateApplication).toHaveBeenCalledWith('a1'))
  })

  it('普通应用无接管胶囊与毕业菜单', () => {
    renderHeader(app({}))
    expect(screen.queryByText('接管中')).not.toBeInTheDocument()
  })
})

