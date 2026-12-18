import { beforeEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import GitLabRepoSettingsPage from './GitLabRepoSettings'
import { listGitLabRepos, testGitLabRepo } from '../../api/settings'

vi.mock('../../api/settings', async (original) => ({
  ...(await original<typeof import('../../api/settings')>()),
  listGitLabRepos: vi.fn(),
  testGitLabRepo: vi.fn(),
}))

function LocationProbe() {
  const loc = useLocation()
  return <div data-testid="loc-probe">{loc.pathname + loc.search}</div>
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/settings?tab=gitlab']}>
        <Routes>
          <Route
            path="/settings"
            element={
              <>
                <GitLabRepoSettingsPage />
                <LocationProbe />
              </>
            }
          />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(listGitLabRepos).mockResolvedValue([
    {
      id: 'repo-1',
      name: 'deploy-templates',
      url: 'https://gitlab.example.com/devops/deploy-templates.git',
      default_branch: 'main',
      purpose: 'template',
      created_at: '2026-12-01T00:00:00Z',
      updated_at: '2026-12-01T00:00:00Z',
    },
  ])
})

describe('GitLabRepoSettingsPage（GitOps 模板仓库）', () => {
  it('标题明确为 GitOps 模板仓库，提供直达「构建凭证 → Git Token」链接，且连通状态按真实测试展示而非写死绿色已配置', async () => {
    vi.mocked(testGitLabRepo).mockRejectedValueOnce(new Error('401 Unauthorized'))
    renderPage()
    expect(await screen.findByText('GitOps 模板仓库')).toBeInTheDocument()
    expect(await screen.findByText('未测试')).toBeInTheDocument()
    expect(screen.queryByText('已配置')).not.toBeInTheDocument()

    // 测试失败后展示红色「连接失败」而非绿色已配置
    fireEvent.click(screen.getByRole('button', { name: '测试连接' }))
    await waitFor(() => expect(screen.getByText('连接失败')).toBeInTheDocument())

    // 点击跳转链接直达构建凭证分区
    fireEvent.click(screen.getByRole('button', { name: /前往构建凭证 → Git Token/ }))
    expect(screen.getByTestId('loc-probe')).toHaveTextContent('/settings?tab=build-credentials')
  })
})
