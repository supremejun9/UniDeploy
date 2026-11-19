import { useEffect, useState } from 'react'
import { Outlet, useLocation, useNavigate } from 'react-router-dom'
import {
  AppstoreOutlined,
  AuditOutlined,
  CloudServerOutlined,
  DashboardOutlined,
  HistoryOutlined,
  KeyOutlined,
  LogoutOutlined,
  MenuFoldOutlined,
  MenuUnfoldOutlined,
  MoonOutlined,
  RocketOutlined,
  SearchOutlined,
  SettingOutlined,
  SunOutlined,
  UserOutlined,
  FileZipOutlined,
  LockOutlined,
} from '@ant-design/icons'
import { Avatar, Button, Drawer, Dropdown, Layout, Menu, Typography } from 'antd'
import type { MenuProps } from 'antd'
import { useQuery } from '@tanstack/react-query'
import { useIsMobile } from '../theme/hooks'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'
import { PERM, hasPerm } from '../auth/permissions'
import { logout as apiLogout } from '../api/auth'
import { listDeployments } from '../api/deployments'
import { getApplication } from '../api/applications'
import ChangePasswordModal from '../components/ChangePasswordModal'
import ApiTokenCard from '../components/ApiTokenCard'
import CommandPalette from '../components/CommandPalette'
import ErrorBoundary from '../components/ErrorBoundary'

const { Header, Sider, Content } = Layout

const roleLabels: Record<string, string> = {
  admin: '管理员',
  developer: '开发人员',
  ops: '运维人员',
}

interface MenuContext {
  user: Parameters<typeof hasPerm>[0]
  permissions: string[] | null
}

function can(ctx: MenuContext, perm: string): boolean {
  return hasPerm(ctx.user, ctx.permissions, perm)
}

// 路由 → 页面标题（Header 左侧展示）
const pageTitles: Record<string, string> = {
  '/dashboard': '仪表盘',
  '/applications': '应用管理',
  '/deployments': '部署控制台',
  '/records': '发布记录',
  '/deployments/pending-approvals': '待审批',
  // DAG 流水线详情族：/dag 前缀只命中编排页，不误吞 /dag-runs（后续以 - 相连）
  '/pipelines/dag': '流水线编排',
  '/pipelines/dag-runs': 'DAG 运行详情',
  '/takeover/tasks': '接管任务详情',
  '/takeover/preview': '反推结果预览',
  '/artifacts': '制品管理',
  '/environments': '环境管理',
  '/settings': '系统设置',
}

function buildMenuItems(ctx: MenuContext, pendingApprovalCount?: number): MenuProps['items'] {
  const items: MenuProps['items'] = []
  if (can(ctx, PERM.DeploymentsView)) {
    items.push({ key: '/dashboard', icon: <DashboardOutlined />, label: '仪表盘' })
  }
  items.push({ key: '/applications', icon: <AppstoreOutlined />, label: '应用管理' })
  items.push({ key: '/deployments', icon: <RocketOutlined />, label: '部署控制台' })
  items.push({ key: '/records', icon: <HistoryOutlined />, label: '发布记录' })
  if (can(ctx, PERM.ApprovalsView)) {
    const count = pendingApprovalCount ?? 0
    items.push({
      key: '/deployments/pending-approvals',
      icon: <AuditOutlined />,
      // 折叠态 tooltip 用 string title 显示纯文本，避免浮层渲染整个 Badge 节点
      title: '待审批',
      label:
        count > 0 ? (
          // 原型：琥珀色圆角胶囊角标（w-5 h-5 bg-amber-100 text-amber-700 rounded-full）
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
            <span>待审批</span>
            <span
              data-testid="pending-approval-badge"
              style={{
                minWidth: 20,
                height: 20,
                padding: '0 6px',
                display: 'inline-flex',
                alignItems: 'center',
                justifyContent: 'center',
                fontSize: 12,
                fontWeight: 700,
                background: '#FEF3C7',
                color: '#B45309',
                borderRadius: 999,
              }}
            >
              {count}
            </span>
          </span>
        ) : (
          '待审批'
        ),
    })
  }
  items.push({ key: '/artifacts', icon: <FileZipOutlined />, label: '制品管理' })
  if (can(ctx, PERM.EnvironmentsView)) {
    items.push({ key: '/environments', icon: <CloudServerOutlined />, label: '环境管理' })
  }
  // 系统设置聚合入口：所有设置分区收敛到 /settings 单页（按权限显隐分区）
  if (can(ctx, PERM.SettingsManage) || can(ctx, PERM.UsersManage)) {
    items.push({
      key: '/settings',
      icon: <SettingOutlined />,
      label: '系统设置',
    })
  }
  return items
}

const SIDER_COLLAPSE_KEY = 'ud.sider-collapsed'

// ⌘K 展示按平台区分（spec 4.6）：Mac 系显示 ⌘K，其余平台显示 Ctrl K
const PALETTE_KBD = /Mac|iPhone|iPad/.test(navigator.platform) ? '⌘K' : 'Ctrl K'

// 路由 → 页面标题（Header 左侧展示）；取最长前缀匹配，详情页归入其列表页标题
function resolveTitle(pathname: string): string {
  let best = ''
  for (const key of Object.keys(pageTitles)) {
    if ((pathname === key || pathname.startsWith(`${key}/`)) && key.length > best.length) {
      best = key
    }
  }
  return pageTitles[best] ?? 'UniDeploy'
}

// 窄屏判定复用 theme/hooks 的全站唯一断点 hook（<992px，与 Sider breakpoint="lg" 对齐）；
// 受控 Sider 的响应式触发只回调 onCollapse，需 collapsed={collapsed || isMobile} 才能窄屏强制收起

// 画布类路由内容区不设 max-width（画布越大越好用），其余页面约束居中
const FULL_BLEED_PREFIXES = ['/pipelines/dag', '/takeover/tasks']

function isFullBleedPath(pathname: string): boolean {
  return FULL_BLEED_PREFIXES.some((p) => pathname === p || pathname.startsWith(`${p}/`))
}

export default function MainLayout() {
  const navigate = useNavigate()
  const location = useLocation()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const logout = useAuthStore((s) => s.logout)
  const themeMode = useThemeStore((s) => s.mode)
  const toggleTheme = useThemeStore((s) => s.toggle)

  // 应用详情页面包屑（spec：顶栏 应用管理 / 应用名，可点击返回列表）；
  // 订阅式读取：详情数据到达时重渲染（getQueryData 非响应式，会一直显示 UUID）
  const detailAppId = /^\/applications\/([^/]+)$/.exec(location.pathname)?.[1]
  const detailAppName = useQuery({
    queryKey: ['application', detailAppId],
    queryFn: () => getApplication(detailAppId!),
    enabled: !!detailAppId,
    staleTime: 30_000,
  }).data?.name

  // 接管存量已收敛进系统设置（?tab=takeover），其子页面（preview/tasks）保持设置菜单高亮
  const menuCtx: MenuContext = { user, permissions }
  // 待审批全局角标：deployment.* SSE 事件即时失效，60s 轮询兜底
  // （断线、多副本丢推送时的补偿路径）。
  const canApprove = can(menuCtx, PERM.ApprovalsView)
  const pendingApprovalCount = useQuery({
    queryKey: ['pending-approvals-count'],
    queryFn: async () => {
      const res = await listDeployments({ status: 'pending_approval', page: 1, page_size: 1 })
      return res.total
    },
    enabled: canApprove,
    refetchInterval: 60_000,
  })
  const menuItems = buildMenuItems(menuCtx, pendingApprovalCount.data)
  const menuKeys = (menuItems ?? []).map((it) => String(it?.key ?? ''))
  // 子页（如应用详情）按最长前缀归入列表页菜单选中态
  const resolveMenuKey = (pathname: string): string => {
    const hit = [...menuKeys]
      .sort((a, b) => b.length - a.length)
      .find((k) => k && (pathname === k || pathname.startsWith(`${k}/`)))
    return hit ?? pathname
  }
  const selectedKey =
    location.pathname === '/'
      ? '/dashboard'
      : location.pathname.startsWith('/takeover')
        ? '/settings'
        : resolveMenuKey(location.pathname)
  const isMobile = useIsMobile()

  const [collapsed, setCollapsed] = useState(() => localStorage.getItem(SIDER_COLLAPSE_KEY) === '1')
  // 折叠偏好持久化
  useEffect(() => {
    localStorage.setItem(SIDER_COLLAPSE_KEY, collapsed ? '1' : '0')
  }, [collapsed])

  const [pwdOpen, setPwdOpen] = useState(false)
  const [tokensOpen, setTokensOpen] = useState(false)
  const [paletteOpen, setPaletteOpen] = useState(false)

  // ⌘K / Ctrl+K 全局 toggle（spec 4.6）：open 状态源唯一在此，再按一次关闭
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setPaletteOpen((v) => !v)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  const userMenuItems: MenuProps['items'] = [
    {
      key: 'profile',
      label: `${user?.username ?? ''}（${roleLabels[user?.role ?? 'developer'] ?? user?.role ?? ''}）`,
      disabled: true,
    },
    { type: 'divider' },
    { key: 'change-password', icon: <LockOutlined />, label: '修改密码' },
    { key: 'api-tokens', icon: <KeyOutlined />, label: 'API Token' },
    { key: 'logout', icon: <LogoutOutlined />, label: '退出登录' },
  ]

  // 标题按真实 pathname 解析：takeover 子页（tasks/preview）不走 selectedKey 的设置折叠，
  // 才能命中各自条目；根路径与菜单高亮一样归入仪表盘
  const pageTitle = resolveTitle(location.pathname === '/' ? '/dashboard' : location.pathname)

  return (
    <Layout style={{ minHeight: '100vh' }} className="ud-page-bg">
      <Sider
        /* 原型：w-64（256px） */
        width={256}
        // 窄屏收起时完全隐藏（保留原 breakpoint 行为）；宽屏折叠为 64px 图标栏
        collapsedWidth={isMobile ? 0 : 64}
        collapsed={collapsed || isMobile}
        breakpoint="lg"
        onCollapse={(value, type) => {
          // 窄屏响应式收起不写偏好（避免污染宽屏记忆），手动切换才持久化
          if (type === 'clickTrigger') setCollapsed(value)
        }}
        trigger={null}
        theme="light"
        className="ud-sider-shell"
        style={{
          position: 'sticky',
          top: 0,
          height: '100vh',
          overflow: 'auto',
        }}
      >
        <div className={`ud-sider-brand${collapsed ? ' ud-sider-brand-collapsed' : ''}`}>
          <span className="ud-brand-mark">U</span>
          {!collapsed && (
            <div style={{ minWidth: 0 }}>
              <Typography.Title
                level={5}
                className="ud-sider-wordmark"
                style={{ margin: 0 }}
                ellipsis
              >
                UniDeploy
              </Typography.Title>
              <div className="ud-sider-subtitle">CLOUD NATIVE PLATFORM</div>
            </div>
          )}
        </div>
        <Menu
          mode="inline"
          inlineCollapsed={collapsed || isMobile}
          className="ud-sider"
          selectedKeys={[selectedKey]}
          items={menuItems}
          onClick={({ key }) => navigate(key)}
          style={{ background: 'transparent', borderInlineEnd: 'none', paddingInline: 12 }}
        />
      </Sider>
      <Layout style={{ background: 'transparent' }}>
        <Header
          className="ud-glass-strong ud-header"
          style={{
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            paddingInline: 16,
            position: 'sticky',
            top: 0,
            zIndex: 10,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Button
              type="text"
              aria-pressed={collapsed}
              data-testid="sider-toggle"
              icon={collapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
              onClick={() => setCollapsed((v) => !v)}
            />
            {detailAppId ? (
              <nav
                style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}
                aria-label="面包屑"
              >
                <Typography.Link style={{ fontSize: 14 }} onClick={() => navigate('/applications')}>
                  应用管理
                </Typography.Link>
                <Typography.Text type="secondary">/</Typography.Text>
                <Typography.Text strong data-testid="page-title" ellipsis style={{ maxWidth: 320 }}>
                  {detailAppName ?? detailAppId}
                </Typography.Text>
              </nav>
            ) : (
              <Typography.Text strong data-testid="page-title">
                {pageTitle}
              </Typography.Text>
            )}
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
            <Button
              type="text"
              data-testid="theme-toggle"
              aria-label="切换主题"
              title={themeMode === 'light' ? '切换暗色主题' : '切换浅色主题'}
              icon={themeMode === 'light' ? <MoonOutlined /> : <SunOutlined />}
              onClick={toggleTheme}
              style={{ color: 'var(--ud-text-tertiary)' }}
            />
            <Button
              type="text"
              data-testid="command-palette-trigger"
              onClick={() => setPaletteOpen(true)}
              title={`搜索（${PALETTE_KBD}）`}
              style={{ color: 'var(--ud-text-tertiary)' }}
              icon={
                <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
                  <SearchOutlined />
                  <kbd
                    style={{
                      fontFamily: 'inherit',
                      fontSize: 10,
                      padding: '0 5px',
                      borderRadius: 5,
                      border: '1px solid var(--ud-glass-border)',
                      background: 'rgba(0, 0, 0, 0.03)',
                      color: 'var(--ud-text-tertiary)',
                      lineHeight: '16px',
                    }}
                  >
                    {PALETTE_KBD}
                  </kbd>
                </span>
              }
            />
            <Dropdown
            menu={{
              items: userMenuItems,
              onClick: ({ key }) => {
                if (key === 'logout') {
                  // 先清服务端会话 Cookie（失败不阻塞本地登出）
                  void apiLogout().catch(() => undefined)
                  logout()
                  navigate('/login', { replace: true })
                }
                if (key === 'change-password') {
                  setPwdOpen(true)
                }
                if (key === 'api-tokens') {
                  setTokensOpen(true)
                }
              },
            }}
          >
            <span
              style={{
                cursor: 'pointer',
                display: 'flex',
                alignItems: 'center',
                gap: 8,
                padding: '4px 8px',
                borderRadius: 8,
              }}
            >
              {/* 渐变描边头像 */}
              <span className="ud-avatar-ring">
                <Avatar size={26} icon={<UserOutlined />} />
              </span>
              {user?.username ?? '未知用户'}
            </span>
          </Dropdown>
          </div>
        </Header>
        <Content className={`ud-main-content${isFullBleedPath(location.pathname) ? ' ud-main-content-bleed' : ''}`}>
          <div className="ud-page-enter" key={location.pathname}>
            <ErrorBoundary>
              <Outlet />
            </ErrorBoundary>
          </div>
        </Content>
      </Layout>
      <CommandPalette open={paletteOpen} onClose={() => setPaletteOpen(false)} />
      <ChangePasswordModal
        open={pwdOpen}
        onClose={() => setPwdOpen(false)}
        // 新凭证经 HttpOnly Cookie 下发，前端无需更新任何状态
        onSuccess={() => undefined}
      />
      {/* 个人 API Token（R21）：与修改密码同处用户菜单的个人中心入口 */}
      <Drawer
        title="个人中心 · API Token"
        open={tokensOpen}
        onClose={() => setTokensOpen(false)}
        width={isMobile ? '100%' : 880}
        destroyOnHidden
      >
        <ApiTokenCard />
      </Drawer>
    </Layout>
  )
}
