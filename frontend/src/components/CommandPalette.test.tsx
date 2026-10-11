import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const navigateMock = vi.fn()
vi.mock('react-router-dom', async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  useNavigate: () => navigateMock,
}))

vi.mock('../stores/authStore', () => ({
  useAuthStore: (sel: (s: unknown) => unknown) =>
    sel({ user: { username: 'admin', role: 'admin' }, permissions: null }),
}))

vi.mock('../api/applications', () => ({
  listAllApplications: vi.fn().mockResolvedValue([
    { id: 'app-1', name: 'order-service' },
    { id: 'app-2', name: 'user-center' },
  ]),
}))

vi.mock('../api/environments', () => ({
  listEnvironments: vi.fn().mockResolvedValue([
    { id: 'env-1', name: 'prod' },
    { id: 'env-2', name: 'staging' },
  ]),
}))

import CommandPalette from './CommandPalette'

describe('CommandPalette', () => {
  let queryClient: QueryClient

  beforeEach(() => {
    navigateMock.mockClear()
    queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  })

  function renderWithClient(ui: React.ReactElement) {
    return render(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>)
  }

  it('关闭态不渲染面板内容', () => {
    renderWithClient(<CommandPalette open={false} onOpen={vi.fn()} onClose={vi.fn()} />)
    expect(screen.queryByPlaceholderText(/搜索页面、应用、环境/)).toBeNull()
  })

  it('打开后展示分组命令（页面/应用/环境）', async () => {
    renderWithClient(<CommandPalette open onOpen={vi.fn()} onClose={vi.fn()} />)
    expect(screen.getByPlaceholderText(/搜索页面、应用、环境/)).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.getByText('order-service')).toBeInTheDocument()
      expect(screen.getByText('prod')).toBeInTheDocument()
    })
    expect(screen.getByText('仪表盘')).toBeInTheDocument()
  })

  it('输入关键词即时过滤分组结果', async () => {
    renderWithClient(<CommandPalette open onOpen={vi.fn()} onClose={vi.fn()} />)
    await waitFor(() => screen.getByText('order-service'))
    fireEvent.change(screen.getByPlaceholderText(/搜索页面、应用、环境/), {
      target: { value: 'order' },
    })
    expect(screen.getByText('order-service')).toBeInTheDocument()
    expect(screen.queryByText('user-center')).toBeNull()
    expect(screen.queryByText('仪表盘')).toBeNull()
  })

  it('Enter 跳转当前高亮项并关闭', async () => {
    const onClose = vi.fn()
    renderWithClient(<CommandPalette open onOpen={vi.fn()} onClose={onClose} />)
    await waitFor(() => screen.getByText('order-service'))
    fireEvent.change(screen.getByPlaceholderText(/搜索页面、应用、环境/), {
      target: { value: 'prod' },
    })
    fireEvent.keyDown(screen.getByPlaceholderText(/搜索页面、应用、环境/), {
      key: 'Enter',
    })
    await waitFor(() => {
      expect(navigateMock).toHaveBeenCalledWith('/environments')
      expect(onClose).toHaveBeenCalled()
    })
  })

  it('点击应用项跳应用详情并关闭', async () => {
    const onClose = vi.fn()
    renderWithClient(<CommandPalette open onOpen={vi.fn()} onClose={onClose} />)
    await waitFor(() => screen.getByText('order-service'))
    fireEvent.click(screen.getByText('order-service'))
    expect(navigateMock).toHaveBeenCalledWith('/applications/app-1')
    expect(onClose).toHaveBeenCalled()
  })
})
