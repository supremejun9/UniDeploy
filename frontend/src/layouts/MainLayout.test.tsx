import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import MainLayout from './MainLayout'
import { useAuthStore } from '../stores/authStore'
import { logout as apiLogout } from '../api/auth'

vi.mock('../api/auth', () => ({ logout: vi.fn().mockResolvedValue(undefined) }))
vi.mock('../components/ChangePasswordModal', () => ({
  default: () => <div data-testid="pwd-modal" />,
}))
vi.mock('../components/ApiTokenCard', () => ({ default: () => <div /> }))

function renderLayout(path = '/dashboard') {
  // CommandPalette 内部 useQuery 需要 Provider（enabled: open，不发起请求）
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[path]}>
        <MainLayout />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('MainLayout', () => {
  beforeEach(() => {
    useAuthStore.setState({
      user: { id: 'u1', username: 'admin', email: 'admin@example.com', role: 'admin' },
      permissions: null,
    })
  })

  it('渲染品牌区与全部基础菜单', () => {
    renderLayout()
    expect(screen.getByText('UniDeploy')).toBeInTheDocument()
    // /dashboard 下 Header 页面标题与菜单项文本相同，需用 All 变体
    expect(screen.getAllByText('仪表盘').length).toBeGreaterThan(0)
    expect(screen.getByText('部署控制台')).toBeInTheDocument()
    expect(screen.getByText('发布记录')).toBeInTheDocument()
  })

  it('Header 显示当前页面标题', () => {
    renderLayout('/records')
    expect(screen.getByTestId('page-title')).toHaveTextContent('发布记录')
  })

  it('用户图标内展示账户信息和原有菜单，退出仍清除会话', async () => {
    renderLayout()
    expect(screen.queryByText('admin')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: '用户菜单' }))
    await waitFor(() => expect(screen.getByText('admin')).toBeVisible())
    expect(screen.getByText('adm****@example.com')).toBeVisible()
    expect(screen.getByRole('menuitem', { name: '修改密码' })).toBeVisible()
    expect(screen.getByRole('menuitem', { name: 'API Token' })).toBeVisible()
    await userEvent.click(screen.getByRole('menuitem', { name: '退出登录' }))
    expect(apiLogout).toHaveBeenCalled()
    expect(useAuthStore.getState().user).toBeNull()
  })

  it('参数路由标题归入列表页（最长前缀匹配）', () => {
    renderLayout('/applications/abc')
    expect(screen.getByTestId('page-title')).toHaveTextContent('应用管理')
  })

  it('窄屏下 Sider 强制折叠（响应式收起保留）', () => {
    const spy = vi.spyOn(window, 'matchMedia').mockImplementation((query: string) => ({
      matches: query.includes('max-width'),
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }))
    try {
      const { container } = renderLayout()
      expect(container.querySelector('.ant-layout-sider-collapsed')).toBeInTheDocument()
    } finally {
      spy.mockRestore()
    }
  })

  it('窄屏下 Menu 同步折叠态（inlineCollapsed 与 Sider 一致）', () => {
    const spy = vi.spyOn(window, 'matchMedia').mockImplementation((query: string) => ({
      matches: query.includes('max-width'),
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }))
    try {
      const { container } = renderLayout()
      expect(container.querySelector('.ant-menu-inline-collapsed')).toBeInTheDocument()
    } finally {
      spy.mockRestore()
    }
  })

  it('折叠按钮切换并写入 localStorage', async () => {
    renderLayout()
    const toggle = screen.getByTestId('sider-toggle')
    await userEvent.click(toggle)
    expect(localStorage.getItem('ud.sider-collapsed')).toBe('1')
    await userEvent.click(toggle)
    expect(localStorage.getItem('ud.sider-collapsed')).toBe('0')
  })

  it('折叠偏好持久化：初始化时读取', () => {
    localStorage.setItem('ud.sider-collapsed', '1')
    renderLayout()
    expect(screen.getByTestId('sider-toggle')).toHaveAttribute('aria-pressed', 'true')
  })
})
