import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import MainLayout from './MainLayout'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'
import * as deploymentsApi from '../api/deployments'
import * as pipelinesApi from '../api/pipelines'

vi.mock('../api/auth', () => ({
  logout: vi.fn().mockResolvedValue(undefined),
  fetchProfile: vi.fn().mockResolvedValue(null),
}))
vi.mock('../api/applications', () => ({
  getApplication: vi.fn().mockRejectedValue(new Error('应用不存在')),
  listApplicationOptions: vi.fn().mockResolvedValue([]),
}))
vi.mock('../api/environments', () => ({ listEnvironments: vi.fn().mockResolvedValue([]) }))
vi.mock('../components/ChangePasswordModal', () => ({
  default: () => <div data-testid="pwd-modal" />,
}))
vi.mock('../components/ApiTokenCard', () => ({ default: () => <div /> }))
// ControlPlaneStatus 打真接口；本机 80/8080 若有 Compose 栈会返回真 401，
// 触发 client.ts 统一登出清空 authStore，权限门控菜单（待审批角标）随之消失
vi.mock('../api/dashboard', () => ({
  getDashboardResources: vi.fn().mockResolvedValue({ cpu_percent: 1.5, memory_rss_bytes: 1024 }),
}))
vi.mock('../api/features', () => ({
  usePlatformFeatures: vi.fn().mockReturnValue({ ssh_deploy_enabled: false, artifacts_enabled: false }),
}))
// 待审批角标轮询源：默认 mock pending total=3（部署 3 + 流水线 0）
vi.mock('../api/deployments', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/deployments')>()),
  listDeployments: vi.fn().mockResolvedValue({ items: [], total: 3, page: 1, page_size: 1 }),
}))
vi.mock('../api/pipelines', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/pipelines')>()),
  listPipelineApprovals: vi.fn().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 1 }),
}))

function renderLayout(path = '/dashboard') {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[path]}>
        <MainLayout />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { ...view, queryClient }
}

describe('MainLayout', () => {
  beforeEach(() => {
    useAuthStore.setState({
      user: { id: 'u1', username: 'admin', email: 'admin@example.com', role: 'admin' },
      permissions: null,
    })
    useThemeStore.setState({ mode: 'light' })
    document.documentElement.removeAttribute('data-theme')
    localStorage.clear()
  })

  it('主题菜单：可切换暗色/浅色/跟随系统，html 标记同步', async () => {
    renderLayout()
    const openAndPick = async (label: string) => {
      await userEvent.click(screen.getByTestId('theme-toggle'))
      // 菜单项前面有图标（aria-label 为英文），用正则匹配文字部分
      await userEvent.click(await screen.findByRole('menuitem', { name: new RegExp(label) }))
    }

    await openAndPick('暗色')
    expect(useThemeStore.getState().mode).toBe('dark')
    expect(document.documentElement.getAttribute('data-theme')).toBe('dark')

    await openAndPick('浅色')
    expect(useThemeStore.getState().mode).toBe('light')
    expect(document.documentElement.getAttribute('data-theme')).toBe('light')

    // 测试环境 prefers-color-scheme 默认非深色 → 跟随系统解析为浅色
    await openAndPick('跟随系统')
    expect(useThemeStore.getState().mode).toBe('system')
    expect(document.documentElement.getAttribute('data-theme')).toBe('light')
  })

  it('渲染品牌区与全部基础菜单（默认隐藏实验性制品管理）', () => {
    renderLayout()
    expect(screen.getByText('UniDeploy')).toBeInTheDocument()
    // /dashboard 下 Header 页面标题与菜单项文本相同，需用 All 变体
    expect(screen.getAllByText('仪表盘').length).toBeGreaterThan(0)
    expect(screen.getByText('部署控制台')).toBeInTheDocument()
    expect(screen.getByText('发布记录')).toBeInTheDocument()
    expect(screen.queryByText('制品管理')).not.toBeInTheDocument()
  })

  it('S14：普通研发角色侧边栏精简为工作台/应用/发布记录/待审批，隐藏部署控制台与存量纳管', () => {
    useAuthStore.setState({
      user: { id: 'u2', username: 'dev1', email: 'dev1@example.com', role: 'developer' },
      permissions: [
        'deployments:view',
        'deployments:create',
        'applications:view',
        'pipelines:view',
        'approvals:view',
        'environments:view',
      ],
    })
    renderLayout()
    expect(screen.getByText('工作台')).toBeInTheDocument()
    expect(screen.getByText('应用管理')).toBeInTheDocument()
    expect(screen.getByText('发布记录')).toBeInTheDocument()
    expect(screen.getByText('待审批')).toBeInTheDocument()
    expect(screen.queryByText('部署控制台')).not.toBeInTheDocument()
    expect(screen.queryByText('存量纳管')).not.toBeInTheDocument()
    expect(screen.queryByText('环境管理')).not.toBeInTheDocument()
  })

  it('Header 显示当前页面标题', () => {
    renderLayout('/records')
    expect(screen.getByTestId('page-title')).toHaveTextContent('发布记录')
  })

  it('应用详情页顶栏渲染面包屑（应用管理可返回列表）', () => {
    renderLayout('/applications/abc')
    // 无应用缓存时面包屑加载期显示占位、失败回退短 id；「应用管理」链接可点击返回
    expect(screen.getByRole('navigation', { name: '面包屑' })).toHaveTextContent('应用管理')
    expect(screen.getByTestId('page-title')).toHaveTextContent(/加载中|abc/)
  })

  it('窄屏下导航收进抽屉，汉堡键可打开并展示菜单', async () => {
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
      // 窄屏不再渲染恒为 0 宽的常驻 Sider，导航改由抽屉承载
      expect(container.querySelector('.ant-layout-sider')).toBeNull()
      await userEvent.click(screen.getByTestId('sider-toggle'))
      await waitFor(() => expect(document.querySelector('.ant-drawer-open')).toBeInTheDocument())
      expect((await screen.findAllByText('部署控制台')).length).toBeGreaterThan(0)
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

  it('⌘K 打开命令面板，再按一次关闭（toggle，spec 4.6）', async () => {
    renderLayout()
    // 未打开过：面板不渲染
    expect(screen.queryByPlaceholderText(/搜索动作、页面/)).toBeNull()
    const pressK = (mods: { metaKey?: boolean; ctrlKey?: boolean }) =>
      fireEvent.keyDown(window, { key: 'k', ...mods })
    pressK({ metaKey: true })
    expect(screen.getByPlaceholderText(/搜索动作、页面/)).toBeInTheDocument()
    // 已开时再按关闭：Modal 关闭动画结束后 wrap 隐藏
    pressK({ metaKey: true })
    const getWrap = () => document.querySelector<HTMLElement>('.ant-modal-wrap')
    await waitFor(() => expect(getWrap()).toHaveStyle({ display: 'none' }))
    // 关闭态下 Ctrl+K（Windows/Linux 语义）可再次打开
    pressK({ ctrlKey: true })
    await waitFor(() => expect(getWrap()!.style.display).not.toBe('none'))
    expect(screen.getByPlaceholderText(/搜索动作、页面/)).toBeInTheDocument()
  })
})

describe('待审批角标', () => {
  beforeEach(() => {
    localStorage.removeItem('ud.sider-collapsed')
    vi.mocked(deploymentsApi.listDeployments).mockReset().mockResolvedValue({
      items: [], total: 3, page: 1, page_size: 1,
    })
    vi.mocked(pipelinesApi.listPipelineApprovals).mockReset().mockResolvedValue({
      items: [], total: 0, page: 1, page_size: 1,
    })
    useAuthStore.setState({
      user: { id: 'u1', username: 'ops1', email: 'ops1@example.com', role: 'ops' },
      permissions: null,
    })
  })

  it('有待审批单时侧栏「待审批」菜单项显示角标数字', async () => {
    renderLayout()
    const badge = await screen.findByText('3')
    const menuItem = screen.getByText('待审批').closest('li')
    expect(menuItem).toContainElement(badge)
    // 仅按 total 计数探测：page_size=1 最小分页拉取
    expect(deploymentsApi.listDeployments).toHaveBeenCalledWith({
      status: 'pending_approval',
      page: 1,
      page_size: 1,
    })
  })

  it('无 ApprovalsView 权限时不渲染待审批项且不发起查询', async () => {
    // 非空 permissions 走后端下发列表；空数组会回退内置角色映射（developer 仍含 approvals:view）
    useAuthStore.setState({
      user: { id: 'u2', username: 'dev1', email: 'dev1@example.com', role: 'developer' },
      permissions: ['deployments:view'],
    })
    renderLayout()
    await Promise.resolve()
    expect(screen.queryByText('待审批')).toBeNull()
    expect(deploymentsApi.listDeployments).not.toHaveBeenCalled()
  })

  it('无待审批单时渲染纯文本菜单项，不出现角标数字', async () => {
    vi.mocked(deploymentsApi.listDeployments).mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 1,
    })
    const { queryClient } = renderLayout()
    await waitFor(() => expect(queryClient.getQueryData(['pending-approvals-count'])).toBe(0))
    expect(await screen.findByRole('menuitem', { name: /待审批/ })).toBeInTheDocument()
    expect(screen.queryByTestId('pending-approval-badge')).not.toBeInTheDocument()
  })

  it('S4：侧栏待审批角标合并部署审批与 DAG 流水线审批总数', async () => {
    vi.mocked(deploymentsApi.listDeployments).mockResolvedValue({
      items: [], total: 3, page: 1, page_size: 1,
    })
    vi.mocked(pipelinesApi.listPipelineApprovals).mockResolvedValue({
      items: [], total: 2, page: 1, page_size: 1,
    })
    renderLayout()
    const badge = await screen.findByText('5')
    expect(screen.getByText('待审批').closest('li')).toContainElement(badge)
  })

  it('/deployments/:id 显示「部署详情」标题，且菜单项按路由权限严格门控', () => {
    useAuthStore.setState({
      user: { id: 'u3', username: 'viewer', email: 'v@a.b', role: 'developer' },
      permissions: ['deployments:view'],
    })
    renderLayout('/deployments/dep-123')
    expect(screen.getByTestId('page-title')).toHaveTextContent('部署详情')
    // 无 applications:view 权限时不渲染「应用管理」菜单
    expect(screen.queryByRole('menuitem', { name: /应用管理/ })).not.toBeInTheDocument()
    // 无 settings:view / environments:manage 权限时不渲染控制面资源状态
    expect(screen.queryByTestId('sider-control-plane')).not.toBeInTheDocument()
  })

  it('S13：/deployments/:id、/takeover/preview、/takeover/tasks/:id 顶栏渲染完整面包屑，用户下拉展示多角色标签', async () => {
    useAuthStore.setState({
      user: {
        id: 'u-multi',
        username: 'alice',
        email: 'a@b.c',
        role: 'ops',
        roles: ['ops', 'developer'],
      },
      permissions: ['deployments:view', 'settings:view'],
    })

    const { unmount: u1 } = renderLayout('/takeover/preview')
    expect(screen.getByRole('navigation', { name: '面包屑' })).toHaveTextContent('存量纳管')
    expect(screen.getByTestId('page-title')).toHaveTextContent('清单预览')
    u1()

    const { unmount: u2 } = renderLayout('/takeover/tasks/task-1')
    expect(screen.getByRole('navigation', { name: '面包屑' })).toHaveTextContent('存量纳管')
    expect(screen.getByTestId('page-title')).toHaveTextContent('纳管任务详情')
    u2()

    renderLayout('/deployments/dep-99')
    expect(screen.getByRole('navigation', { name: '面包屑' })).toHaveTextContent('发布记录')
    expect(screen.getByTestId('page-title')).toHaveTextContent('部署详情')
    expect(screen.getByTestId('sider-control-plane')).toBeInTheDocument()

    // 打开用户菜单验证多角色标签
    await userEvent.click(screen.getByRole('button', { name: /alice/ }))
    expect(await screen.findByText('运维人员')).toBeInTheDocument()
    expect(await screen.findByText('开发人员')).toBeInTheDocument()
  })

  it('登出清空 React Query 缓存，支持 /release-trains 标题与 qa 角色中文展示', async () => {
    useAuthStore.setState({
      user: {
        id: 'u-qa',
        username: 'qa-user',
        email: 'qa@example.com',
        role: 'qa',
        roles: ['qa'],
      },
      permissions: ['deployments:view'],
    })

    const { queryClient } = renderLayout('/release-trains')
    expect(screen.getByTestId('page-title')).toHaveTextContent('组合发版单')
    expect(document.title).toContain('组合发版单')

    queryClient.setQueryData(['sensitive-cache'], { secret: 'cached' })
    const clearSpy = vi.spyOn(queryClient, 'clear')

    await userEvent.click(screen.getByRole('button', { name: /qa-user/ }))
    expect(await screen.findByText('测试人员')).toBeInTheDocument()
    await userEvent.click(await screen.findByRole('menuitem', { name: /退出登录/ }))

    expect(clearSpy).toHaveBeenCalledTimes(1)
    expect(queryClient.getQueryData(['sensitive-cache'])).toBeUndefined()
  })
})
