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
  listApplicationOptions: vi.fn().mockResolvedValue([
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
    renderWithClient(<CommandPalette open={false} onClose={vi.fn()} />)
    expect(screen.queryByPlaceholderText(/搜索动作、页面/)).toBeNull()
  })

  it('打开后展示分组命令（动作/页面/应用/环境/设置）', async () => {
    renderWithClient(<CommandPalette open onClose={vi.fn()} />)
    expect(screen.getByPlaceholderText(/搜索动作、页面/)).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.getByText('order-service')).toBeInTheDocument()
      expect(screen.getByText('prod')).toBeInTheDocument()
    })
    expect(screen.getByText('仪表盘')).toBeInTheDocument()
  })

  it('输入关键词即时过滤分组结果', async () => {
    renderWithClient(<CommandPalette open onClose={vi.fn()} />)
    await waitFor(() => screen.getByText('order-service'))
    fireEvent.change(screen.getByPlaceholderText(/搜索动作、页面/), {
      target: { value: 'order' },
    })
    expect(screen.getByText('order-service')).toBeInTheDocument()
    expect(screen.queryByText('user-center')).toBeNull()
    expect(screen.queryByText('仪表盘')).toBeNull()
  })

  it('Enter 跳转当前高亮项并关闭', async () => {
    const onClose = vi.fn()
    renderWithClient(<CommandPalette open onClose={onClose} />)
    await waitFor(() => screen.getByText('order-service'))
    fireEvent.change(screen.getByPlaceholderText(/搜索动作、页面/), {
      target: { value: 'prod' },
    })
    fireEvent.keyDown(screen.getByPlaceholderText(/搜索动作、页面/), {
      key: 'Enter',
    })
    await waitFor(() => {
      expect(navigateMock).toHaveBeenCalledWith('/environments?highlight=env-1')
      expect(onClose).toHaveBeenCalled()
    })
  })

  it('点击应用项跳应用详情并关闭', async () => {
    const onClose = vi.fn()
    renderWithClient(<CommandPalette open onClose={onClose} />)
    await waitFor(() => screen.getByText('order-service'))
    fireEvent.click(screen.getByText('order-service'))
    expect(navigateMock).toHaveBeenCalledWith('/applications/app-1')
    expect(onClose).toHaveBeenCalled()
  })

  it('支持动作与设置子分区直达', async () => {
    renderWithClient(<CommandPalette open onClose={vi.fn()} />)
    await waitFor(() => screen.getByText('order-service'))
    const input = screen.getByPlaceholderText(/搜索动作、页面/)
    // 搜「发起部署」→ 动作组直达部署控制台
    fireEvent.change(input, { target: { value: '发起部署' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/deployments'))
    // 搜「用户管理」→ 设置组子分区（页面组无同名项）
    fireEvent.change(input, { target: { value: '用户管理' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/settings?tab=users'))
    // 搜「接管」→ 接管工作台独立页
    fireEvent.change(input, { target: { value: '接管' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/takeover'))
    // S6：搜「触发构建」→ 应用列表（不再误跳只读构建历史页 /pipelines）
    fireEvent.change(input, { target: { value: '触发构建' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/applications'))
    // 搜「告警事件」→ 跳转到真实存在的 /settings?tab=notifications
    fireEvent.change(input, { target: { value: '告警事件' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/settings?tab=notifications'))
    // 搜「组合发版单」与「部署主机」直达对应页面
    fireEvent.change(input, { target: { value: '组合发版单' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/release-trains'))
    fireEvent.change(input, { target: { value: '部署主机' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/environments?tab=hosts'))
    expect(screen.getByRole('listbox', { name: '命令列表' })).toBeInTheDocument()
  })

  it('键盘上下导航严格遵循 GROUP_ORDER（动作组优先于页面组）', async () => {
    renderWithClient(<CommandPalette open onClose={vi.fn()} />)
    await waitFor(() => screen.getByText('order-service'))
    const input = screen.getByPlaceholderText(/搜索动作、页面/)
    // 默认 active=0 应命中动作组第一项「发起部署」，而非页面组「仪表盘」
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/deployments'))
    navigateMock.mockClear()

    // ArrowDown 一次命中动作组第二项「触发构建（选择应用）」
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(navigateMock).toHaveBeenCalledWith('/applications'))
  })
})
