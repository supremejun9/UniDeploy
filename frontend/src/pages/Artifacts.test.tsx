import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import ArtifactsPage from './Artifacts'
import { listArtifactRepositories, listArtifacts } from '../api/artifacts'
import { listApplicationOptions } from '../api/applications'
import { useAuthStore } from '../stores/authStore'
import type { ArtifactRepository } from '../types/artifact'

vi.mock('../api/artifacts', () => ({
  createArtifactRepository: vi.fn(),
  deleteArtifact: vi.fn(),
  deleteArtifactRepository: vi.fn(),
  downloadArtifact: vi.fn(),
  listArtifactRepositories: vi.fn(),
  listArtifacts: vi.fn(),
  uploadArtifact: vi.fn(),
}))
vi.mock('../api/applications', () => ({ listApplicationOptions: vi.fn() }))

const developer = { id: 'u2', username: 'dev', email: 'd@a.b', role: 'developer' as const }

const repo: ArtifactRepository = {
  id: 'r1',
  name: 'release-packages',
  description: '发布制品',
  storage_path: '',
  created_by: 'admin',
  created_at: '2026-09-11T00:00:00Z',
  updated_at: '2026-09-11T00:00:00Z',
}

function renderPage(initialEntry = '/artifacts') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <Routes>
          <Route path="/artifacts" element={<ArtifactsPage />} />
          <Route path="/applications/:id" element={<div>APP-DETAIL-ROUTE</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  vi.clearAllMocks()
  vi.mocked(listApplicationOptions).mockResolvedValue([])
  vi.mocked(listArtifactRepositories).mockResolvedValue([repo])
  vi.mocked(listArtifacts).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
})

// F-11：制品库「删除/上传/新建」按钮消费后端 permissions（artifacts:delete / artifacts:upload）
describe('制品库写操作按钮权限显隐', () => {
  it('无 artifacts:delete / artifacts:upload 权限时写按钮全部禁用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['artifacts:view'])
    renderPage()
    expect(await screen.findByRole('button', { name: /上传制品/ })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: /管理仓库/ }))
    expect(await screen.findByRole('button', { name: /新建仓库/ })).toBeDisabled()
    await waitFor(() => expect(screen.getByRole('button', { name: /删除仓库/ })).toBeDisabled())
  })

  it('有对应权限时写按钮可用', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore
      .getState()
      .setPermissions(['artifacts:view', 'artifacts:upload', 'artifacts:delete'])
    renderPage()
    // 仓库列表加载后自动选中首个仓库，上传按钮才可用
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /上传制品/ })).not.toBeDisabled(),
    )
    fireEvent.click(screen.getByRole('button', { name: /管理仓库/ }))
    expect(await screen.findByRole('button', { name: /新建仓库/ })).not.toBeDisabled()
    await waitFor(() => expect(screen.getByRole('button', { name: /删除仓库/ })).not.toBeDisabled())
  })

  it('支持 URL ?repo=&q= 状态同步且关联应用可点击跳转应用详情', async () => {
    const repo2: ArtifactRepository = { ...repo, id: 'r2', name: 'host-bundles' }
    vi.mocked(listArtifactRepositories).mockResolvedValue([repo, repo2])
    vi.mocked(listArtifacts).mockResolvedValue({
      items: [
        {
          id: 'a1',
          repository_id: 'r2',
          application_id: 'app-99',
          application: { id: 'app-99', name: 'pay-core' },
          file_name: 'release-bundle.tar.gz',
          version: 'v2.1.0',
          size: 2048,
          sha256: '8f9c2a1e44bb99001122',
          content_type: 'application/gzip',
          uploaded_by: 'admin',
          created_at: '2026-12-24T06:00:00Z',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    })
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['artifacts:view'])
    renderPage('/artifacts?repo=r2&q=pay')

    await waitFor(() =>
      expect(listArtifacts).toHaveBeenCalledWith('r2', { page: 1, page_size: 20, search: 'pay' }),
    )
    const appLink = await screen.findByText(/pay-core/)
    fireEvent.click(appLink)
    expect(await screen.findByText('APP-DETAIL-ROUTE')).toBeInTheDocument()
  })
})
