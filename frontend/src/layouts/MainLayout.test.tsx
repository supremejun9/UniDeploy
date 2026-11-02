import { render, screen } from '@testing-library/react'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import MainLayout from './MainLayout'
import { useAuthStore } from '../stores/authStore'
import * as deploymentsApi from '../api/deployments'

// MainLayout 还渲染 Outlet/CommandPalette/ChangePasswordModal/ApiTokenCard——
// mock 掉子组件与各自 api 避免噪音（按运行时报错逐个补 mock）
vi.mock('../api/auth', () => ({
  logout: vi.fn().mockResolvedValue(undefined),
  changePassword: vi.fn().mockResolvedValue(undefined),
}))
vi.mock('../api/deployments', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/deployments')>()),
  listDeployments: vi.fn().mockResolvedValue({ items: [], total: 3, page: 1, page_size: 1 }),
}))

const renderLayout = () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/dashboard']}>
        <MainLayout />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  useAuthStore.setState({
    user: { username: 'ops1', role: 'ops' } as never,
    permissions: null,
    logout: vi.fn(),
  })
  vi.mocked(deploymentsApi.listDeployments).mockClear()
})

describe('待审批角标', () => {
  it('有待审批单时侧栏「待审批」菜单项显示角标数字', async () => {
    renderLayout()
    const badge = await screen.findByText('3')
    const menuItem = screen.getByText('待审批').closest('li')
    expect(menuItem).toContainElement(badge)
    expect(deploymentsApi.listDeployments).toHaveBeenCalledWith({
      status: 'pending_approval',
      page: 1,
      page_size: 1,
    })
  })
})
