import { useEffect, useState } from 'react'
import { Outlet, useLocation, useNavigate } from 'react-router-dom'
import {
  AppstoreOutlined,
  AuditOutlined,
  CloudServerOutlined,
  CodeOutlined,
  DashboardOutlined,
  HistoryOutlined,
  KeyOutlined,
  LogoutOutlined,
  MenuFoldOutlined,
  MenuUnfoldOutlined,
  RocketOutlined,
  SettingOutlined,
  UserOutlined,
  FileZipOutlined,
  LockOutlined,
} from '@ant-design/icons'
import { Avatar, Button, Drawer, Dropdown, Layout, Menu, Typography } from 'antd'
import type { MenuProps } from 'antd'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm } from '../auth/permissions'
import { logout as apiLogout } from '../api/auth'
import ChangePasswordModal from '../components/ChangePasswordModal'
import ApiTokenCard from '../components/ApiTokenCard'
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
  '/deployments/history': '部署历史',
  '/deployments/pending-approvals': '待审批',
  '/pipelines': '构建记录',
  '/artifacts': '制品管理',
  '/environments': '环境管理',
  '/settings': '系统设置',
}

function buildMenuItems(ctx: MenuContext): MenuProps['items'] {
  const items: MenuProps['items'] = []
  if (can(ctx, PERM.DeploymentsView)) {
    items.push({ key: '/dashboard', icon: <DashboardOutlined />, label: '仪表盘' })
  }
  items.push({ key: '/applications', icon: <AppstoreOutlined />, label: '应用管理' })
  items.push({ key: '/deployments', icon: <RocketOutlined />, label: '部署控制台' })
  items.push({ key: '/deployments/history', icon: <HistoryOutlined />, label: '部署历史' })
  if (can(ctx, PERM.ApprovalsView)) {
    items.push({
      key: '/deployments/pending-approvals',
      icon: <AuditOutlined />,
      label: '待审批',
    })
  }
  items.push({ key: '/pipelines', icon: <CodeOutlined />, label: '构建记录' })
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

// 窄屏（<992px）判定：与 antd Sider breakpoint="lg" 对齐；
// collapsedWidth 依赖它区分「窄屏隐藏（0）」与「宽屏折叠图标栏（64）」
function useIsMobile(): boolean {
  const [mobile, setMobile] = useState(() => window.matchMedia('(max-width: 991px)').matches)
  useEffect(() => {
    const mq = window.matchMedia('(max-width: 991px)')
    const onChange = () => setMobile(mq.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])
  return mobile
}

export default function MainLayout() {
  const navigate = useNavigate()
  const location = useLocation()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const logout = useAuthStore((s) => s.logout)

  // 接管存量已收敛进系统设置（?tab=takeover），其子页面（preview/tasks）保持设置菜单高亮
  const selectedKey =
    location.pathname === '/'
      ? '/dashboard'
      : location.pathname.startsWith('/takeover')
        ? '/settings'
        : location.pathname
  const menuCtx: MenuContext = { user, permissions }
  const menuItems = buildMenuItems(menuCtx)
  const isMobile = useIsMobile()

  const [collapsed, setCollapsed] = useState(
    () => localStorage.getItem(SIDER_COLLAPSE_KEY) === '1',
  )
  // 折叠偏好持久化
  useEffect(() => {
    localStorage.setItem(SIDER_COLLAPSE_KEY, collapsed ? '1' : '0')
  }, [collapsed])

  const [pwdOpen, setPwdOpen] = useState(false)
  const [tokensOpen, setTokensOpen] = useState(false)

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

  const pageTitle =
    selectedKey === '/settings' && location.pathname.startsWith('/takeover')
      ? pageTitles['/settings']
      : (pageTitles[selectedKey] ?? 'UniDeploy')

  return (
    <Layout style={{ minHeight: '100vh' }} className="ud-page-bg">
      <Sider
        width={216}
        // 窄屏收起时完全隐藏（保留原 breakpoint 行为）；宽屏折叠为 64px 图标栏
        collapsedWidth={isMobile ? 0 : 64}
        collapsed={collapsed}
        breakpoint="lg"
        onCollapse={(value, type) => {
          // 窄屏响应式收起不写偏好（避免污染宽屏记忆），手动切换才持久化
          if (type === 'clickTrigger') setCollapsed(value)
        }}
        trigger={null}
        theme="light"
        className="ud-glass"
        style={{
          // Sider 覆盖玻璃底：更实一些保证菜单可读性
          background: 'rgba(255, 255, 255, 0.55)',
          backdropFilter: 'blur(12px)',
          WebkitBackdropFilter: 'blur(12px)',
          borderRight: '1px solid rgba(255, 255, 255, 0.85)',
          position: 'sticky',
          top: 0,
          height: '100vh',
          overflow: 'auto',
        }}
      >
        <div
          style={{
            height: 56,
            margin: 12,
            display: 'flex',
            alignItems: 'center',
            justifyContent: collapsed ? 'center' : 'flex-start',
            gap: 8,
            paddingInline: collapsed ? 0 : 8,
          }}
        >
          <span className="ud-brand-mark" style={{ fontSize: 15 }}>
            U
          </span>
          {!collapsed && (
            <Typography.Title level={5} style={{ margin: 0 }} ellipsis>
              UniDeploy
            </Typography.Title>
          )}
        </div>
        <Menu
          mode="inline"
          inlineCollapsed={collapsed}
          className="ud-sider"
          selectedKeys={[selectedKey]}
          items={menuItems}
          onClick={({ key }) => navigate(key)}
          style={{ background: 'transparent', borderInlineEnd: 'none', paddingInline: 8 }}
        />
      </Sider>
      <Layout style={{ background: 'transparent' }}>
        <Header
          style={{
            background: 'rgba(255, 255, 255, 0.55)',
            backdropFilter: 'blur(12px)',
            WebkitBackdropFilter: 'blur(12px)',
            borderBottom: '1px solid rgba(255, 255, 255, 0.85)',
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
            <Typography.Text strong data-testid="page-title">
              {pageTitle}
            </Typography.Text>
          </div>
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
              <span
                style={{
                  display: 'inline-flex',
                  borderRadius: '50%',
                  padding: 1.5,
                  background: 'linear-gradient(135deg, #6366F1, #22D3EE)',
                }}
              >
                <Avatar size={26} icon={<UserOutlined />} />
              </span>
              {user?.username ?? '未知用户'}
            </span>
          </Dropdown>
        </Header>
        <Content style={{ padding: 24, overflow: 'auto' }}>
          <div className="ud-page-enter" key={location.pathname}>
            <ErrorBoundary>
              <Outlet />
            </ErrorBoundary>
          </div>
        </Content>
      </Layout>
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
        width={880}
        destroyOnHidden
      >
        <ApiTokenCard />
      </Drawer>
    </Layout>
  )
}
