import { describe, expect, it, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import ArtifactsPage from './Artifacts'
import { listArtifactRepositories } from '../api/artifacts'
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

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ArtifactsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  vi.clearAllMocks()
  vi.mocked(listApplicationOptions).mockResolvedValue([])
  vi.mocked(listArtifactRepositories).mockResolvedValue([repo])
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
})
