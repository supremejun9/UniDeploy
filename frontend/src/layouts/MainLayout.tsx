import { useState } from 'react'
import { Outlet, useLocation, useNavigate } from 'react-router-dom'
import {
  AppstoreOutlined,
  AuditOutlined,
  CloudServerOutlined,
  CodeOutlined,
  DashboardOutlined,
  DeploymentUnitOutlined,
  HistoryOutlined,
  ImportOutlined,
  KeyOutlined,
  LogoutOutlined,
  RocketOutlined,
  SettingOutlined,
  UserOutlined,
  FileZipOutlined,
  LockOutlined,
} from '@ant-design/icons'
import { Avatar, Drawer, Dropdown, Layout, Menu, theme, Typography } from 'antd'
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

function buildMenuItems(ctx: MenuContext): MenuProps['items'] {
  const items: MenuProps['items'] = [
    { key: '/dashboard', icon: <DashboardOutlined />, label: '仪表盘' },
    { key: '/applications', icon: <AppstoreOutlined />, label: '应用管理' },
    { key: '/deployments', icon: <RocketOutlined />, label: '部署控制台' },
    { key: '/deployments/history', icon: <HistoryOutlined />, label: '部署历史' },
  ]
  if (can(ctx, PERM.DeploymentsCreate)) {
    items.push({
      key: '/takeover',
      icon: <ImportOutlined />,
      label: '接管存量应用',
    })
  }
  if (can(ctx, PERM.ApprovalsView)) {
    items.push({
      key: '/deployments/pending-approvals',
      icon: <AuditOutlined />,
      label: '待审批',
    })
  }
  items.push({ key: '/pipelines', icon: <CodeOutlined />, label: '构建记录' })
  items.push({ key: '/artifacts', icon: <FileZipOutlined />, label: '制品管理' })
  if (can(ctx, PERM.EnvironmentsManage)) {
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

export default function MainLayout() {
  const navigate = useNavigate()
  const location = useLocation()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const logout = useAuthStore((s) => s.logout)
  const { token: themeToken } = theme.useToken()

  // 接管子页面（preview/tasks）保持父菜单高亮
  const selectedKey =
    location.pathname === '/'
      ? '/dashboard'
      : location.pathname.startsWith('/takeover')
        ? '/takeover'
        : location.pathname
  const menuCtx: MenuContext = { user, permissions }
  const menuItems = buildMenuItems(menuCtx)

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

  const [pwdOpen, setPwdOpen] = useState(false)
  const [tokensOpen, setTokensOpen] = useState(false)

  return (
    <Layout style={{ minHeight: '100vh' }}>
      <Sider breakpoint="lg" collapsedWidth="0" theme="light">
        <div
          style={{
            height: 48,
            margin: 12,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
            gap: 8,
            color: themeToken.colorPrimary,
          }}
        >
          <DeploymentUnitOutlined style={{ fontSize: 22 }} />
          <Typography.Title level={5} style={{ margin: 0 }} ellipsis>
            UniDeploy
          </Typography.Title>
        </div>
        <Menu
          mode="inline"
          selectedKeys={[selectedKey]}
          items={menuItems}
          onClick={({ key }) => navigate(key)}
        />
      </Sider>
      <Layout>
        <Header
          style={{
            background: themeToken.colorBgContainer,
            display: 'flex',
            justifyContent: 'flex-end',
            alignItems: 'center',
            paddingInline: 24,
            borderBottom: `1px solid ${themeToken.colorBorderSecondary}`,
          }}
        >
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
            <span style={{ cursor: 'pointer', display: 'flex', alignItems: 'center', gap: 8 }}>
              <Avatar size="small" icon={<UserOutlined />} />
              {user?.username ?? '未知用户'}
            </span>
          </Dropdown>
        </Header>
        <Content style={{ padding: 24, overflow: 'auto' }}>
          <ErrorBoundary>
            <Outlet />
          </ErrorBoundary>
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
