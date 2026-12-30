import { useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { Outlet, useLocation, useNavigate } from 'react-router-dom'
import {
  AppstoreOutlined,
  AuditOutlined,
  BookOutlined,
  CloudServerOutlined,
  CompressOutlined,
  DashboardOutlined,
  DeploymentUnitOutlined,
  DesktopOutlined,
  ExpandOutlined,
  HistoryOutlined,
  HomeOutlined,
  ImportOutlined,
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
  VerticalAlignTopOutlined,
} from '@ant-design/icons'
import { Avatar, Button, Drawer, Dropdown, Layout, Menu, Space, Tag, Typography } from 'antd'
import type { MenuProps } from 'antd'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useIsMobile } from '../theme/hooks'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'
import type { ThemeMode } from '../stores/themeStore'
import { PERM, hasPerm, isOpsOrAdminUser } from '../auth/permissions'
import { fetchProfile, logout as apiLogout } from '../api/auth'
import { registerOnUnauthorized } from '../api/client'
import { listDeployments } from '../api/deployments'
import { listPipelineApprovals } from '../api/pipelines'
import { getDashboardResources } from '../api/dashboard'
import type { ResourceUsage } from '../types/dashboard'
import { useSSEStatus } from '../api/useSSEStatus'
import { usePlatformFeatures } from '../api/features'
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
  qa: '测试人员',
}

interface MenuContext {
  user: Parameters<typeof hasPerm>[0]
  permissions: string[] | null
}

function can(ctx: MenuContext, perm: string): boolean {
  return hasPerm(ctx.user, ctx.permissions, perm)
}

interface RouteMetaItem {
  prefix: string
  title: string
  group?: string
}

// 路由 → 页面标题与分组单一事实源（Header 面包屑、document.title 与屏幕阅读器播报共用；更具体前缀排在前面）
const ROUTE_META: readonly RouteMetaItem[] = [
  { prefix: '/deployments/pending-approvals', title: '待审批', group: '治理与制品' },
  { prefix: '/pipelines/dag-runs', title: 'DAG 运行详情', group: '总览与交付' },
  { prefix: '/pipelines/dag', title: '流水线编排', group: '总览与交付' },
  { prefix: '/takeover/tasks', title: '纳管任务详情', group: '治理与制品' },
  { prefix: '/takeover/preview', title: '清单预览', group: '治理与制品' },
  { prefix: '/takeover', title: '存量纳管', group: '治理与制品' },
  { prefix: '/release-trains', title: '组合发版单', group: '总览与交付' },
  { prefix: '/dashboard', title: '仪表盘', group: '总览与交付' },
  { prefix: '/applications', title: '应用管理', group: '总览与交付' },
  { prefix: '/deployments', title: '部署控制台', group: '总览与交付' },
  { prefix: '/records', title: '发布记录', group: '总览与交付' },
  { prefix: '/builds', title: '构建详情', group: '总览与交付' },
  { prefix: '/artifacts', title: '制品管理', group: '治理与制品' },
  { prefix: '/environments', title: '环境管理', group: '基础设施与系统' },
  { prefix: '/settings', title: '系统设置', group: '基础设施与系统' },
]

function buildMenuItems(
  ctx: MenuContext,
  pendingApprovalCount?: number,
  artifactsEnabled = false,
): MenuProps['items'] {
  const isOpsOrAdmin = isOpsOrAdminUser(ctx.user)
  const deliveryChildren: NonNullable<MenuProps['items']> = []
  const govChildren: NonNullable<MenuProps['items']> = []
  const infraChildren: NonNullable<MenuProps['items']> = []

  if (can(ctx, PERM.DeploymentsView)) {
    deliveryChildren.push({
      key: '/dashboard',
      icon: <DashboardOutlined />,
      label: isOpsOrAdmin ? '仪表盘' : '工作台',
    })
  }
  if (can(ctx, PERM.ApplicationsView)) {
    deliveryChildren.push({ key: '/applications', icon: <AppstoreOutlined />, label: '应用管理' })
  }
  // 角色视图减法：普通研发直接从「工作台」或「应用详情 → 发布」发起部署，隐藏多余的独立部署控制台入口；
  // 运维/管理员保留部署控制台用于跨应用批量操作（/deployments 路由仍保持直达兼容）
  if (isOpsOrAdmin && can(ctx, PERM.DeploymentsView)) {
    deliveryChildren.push({ key: '/deployments', icon: <RocketOutlined />, label: '部署控制台' })
  }
  if (can(ctx, PERM.DeploymentsView)) {
    deliveryChildren.push({
      key: '/release-trains',
      icon: <DeploymentUnitOutlined />,
      label: '组合发版单',
    })
  }
  if (can(ctx, PERM.PipelinesView) || can(ctx, PERM.DeploymentsView)) {
    deliveryChildren.push({ key: '/records', icon: <HistoryOutlined />, label: '发布记录' })
  }

  if (can(ctx, PERM.ApprovalsView)) {
    const count = pendingApprovalCount ?? 0
    govChildren.push({
      key: '/deployments/pending-approvals',
      icon: <AuditOutlined />,
      // 折叠态 tooltip 用 string title 显示纯文本，避免浮层渲染整个 Badge 节点
      title: '待审批',
      label:
        count > 0 ? (
          // 原型：琥珀色圆角胶囊角标（深浅主题自适应）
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
                fontVariantNumeric: 'tabular-nums',
                background: 'color-mix(in srgb, var(--ud-warning) 18%, var(--ud-mix-base))',
                color: 'var(--ud-warning-text)',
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
  if (artifactsEnabled && can(ctx, PERM.ArtifactsView)) {
    govChildren.push({ key: '/artifacts', icon: <FileZipOutlined />, label: '制品管理' })
  }
  // 存量纳管（接管工作台）属运维操作，仅运维/管理员或具备环境管理权限者可见，不对普通研发暴露
  if ((isOpsOrAdmin || can(ctx, PERM.EnvironmentsManage)) && can(ctx, PERM.DeploymentsCreate)) {
    govChildren.push({ key: '/takeover', icon: <ImportOutlined />, label: '存量纳管' })
  }

  if ((isOpsOrAdmin || can(ctx, PERM.EnvironmentsManage)) && can(ctx, PERM.EnvironmentsView)) {
    infraChildren.push({ key: '/environments', icon: <CloudServerOutlined />, label: '环境管理' })
  }
  // 系统设置聚合入口：所有设置分区收敛到 /settings 单页（按权限显隐分区，含 settings:view 审计日志）
  if (can(ctx, PERM.SettingsManage) || can(ctx, PERM.UsersManage) || can(ctx, PERM.SettingsView)) {
    infraChildren.push({
      key: '/settings',
      icon: <SettingOutlined />,
      label: '系统设置',
    })
  }

  const groups: NonNullable<MenuProps['items']> = []
  if (deliveryChildren.length > 0) {
    groups.push({ type: 'group', key: 'grp-delivery', label: '总览与交付', children: deliveryChildren })
  }
  if (govChildren.length > 0) {
    groups.push({ type: 'group', key: 'grp-gov', label: '治理与制品', children: govChildren })
  }
  if (infraChildren.length > 0) {
    groups.push({ type: 'group', key: 'grp-infra', label: '基础设施与系统', children: infraChildren })
  }
  return groups
}

function resolveRouteMeta(pathname: string): RouteMetaItem | null {
  const normalized = pathname === '/' ? '/dashboard' : pathname
  if (isDeploymentDetailPath(normalized)) {
    return { prefix: '/deployments', title: '部署详情', group: '总览与交付' }
  }
  return (
    ROUTE_META.find(
      ({ prefix }) => normalized === prefix || normalized.startsWith(`${prefix}/`),
    ) ?? null
  )
}

function resolveRouteGroup(pathname: string): string | null {
  return resolveRouteMeta(pathname)?.group ?? null
}

const SIDER_COLLAPSE_KEY = 'ud.sider-collapsed'

// ⌘K 展示按平台区分（spec 4.6）：Mac 系显示 ⌘K，其余平台显示 Ctrl K
const PALETTE_KBD = /Mac|iPhone|iPad/.test(navigator.platform) ? '⌘K' : 'Ctrl K'

// 主题三档：浅色 / 暗色 / 跟随系统
const THEME_LABELS: Record<ThemeMode, string> = {
  light: '浅色',
  dark: '暗色',
  system: '跟随系统',
}
const THEME_ICONS: Record<ThemeMode, ReactNode> = {
  light: <SunOutlined />,
  dark: <MoonOutlined />,
  system: <DesktopOutlined />,
}
const THEME_MENU_ITEMS: MenuProps['items'] = [
  { key: 'light', icon: <SunOutlined />, label: '浅色' },
  { key: 'dark', icon: <MoonOutlined />, label: '暗色' },
  { key: 'system', icon: <DesktopOutlined />, label: '跟随系统' },
]

const isDeploymentDetailPath = (pathname: string) =>
  /^\/deployments\/(?!pending-approvals(?:\/|$)|history(?:\/|$))[^/]+$/.test(pathname)

// 路由 → 页面标题（Header 左侧展示）
function resolveTitle(pathname: string): string {
  return resolveRouteMeta(pathname)?.title ?? 'UniDeploy'
}

// 窄屏判定复用 theme/hooks 的全站唯一断点 hook（<992px）：
// 窄屏导航改由 Drawer 承载，宽屏保留可折叠 Sider（64px 图标栏）

// 画布类路由内容区不设 max-width（画布越大越好用），其余页面约束居中
const FULL_BLEED_PREFIXES = ['/pipelines/dag', '/pipelines/dag-runs', '/takeover/tasks']

function isFullBleedPath(pathname: string): boolean {
  return FULL_BLEED_PREFIXES.some((p) => pathname === p || pathname.startsWith(`${p}/`))
}

// DAG 编辑 / 运行页进入专注模式：隐藏全局顶栏，侧边栏收成图标栏（与工作台预览一致）
const FOCUS_PREFIXES = ['/pipelines/dag', '/pipelines/dag-runs']

function isFocusPath(pathname: string): boolean {
  return FOCUS_PREFIXES.some((p) => pathname === p || pathname.startsWith(`${p}/`))
}

const SSE_STATUS_META = {
  connected: { label: '实时已连接', tone: 'success' },
  reconnecting: { label: '重连中', tone: 'warning' },
  disconnected: { label: '离线', tone: 'neutral' },
} as const

// 侧边栏底部控制面状态：平台后端进程 CPU / RSS（15s 轮询，失败静默）。
// 从仪表盘迁出：资源是全局运行态，展示位置与导航同级更直觉（合并方案 D3）；
// 原型拍板：置于侧栏底部 foot（实例在线状态 + CPU/RSS 两行）
function ControlPlaneStatus() {
  const query = useQuery({
    queryKey: ['dashboard-resources'],
    queryFn: getDashboardResources,
    refetchInterval: 15000,
    refetchIntervalInBackground: false,
    staleTime: 10000,
  })
  const data: ResourceUsage | undefined = query.data
  const cpu = data?.cpu_percent != null ? `${data.cpu_percent.toFixed(1)}%` : '—'
  const rss =
    data?.memory_rss_bytes != null ? `${(data.memory_rss_bytes / 1024 / 1024).toFixed(0)}M` : '—'
  const statusLabel = query.data
    ? '● 在线'
    : query.isError
      ? '● 离线'
      : '● 连接中'
  return (
    <div className="ud-sider-cp" data-testid="sider-control-plane" title="平台后端进程资源（15s 采样）">
      <div className="ud-sider-cp-row">
        <span>控制面实例</span>
        <span className={`ud-sider-cp-state${query.data ? ' is-ok' : ''}`}>
          {statusLabel}
        </span>
      </div>
      <div className="ud-sider-cp-row">
        <span>CPU / RSS</span>
        <b>{cpu} · {rss}</b>
      </div>
    </div>
  )
}

function routeTitle(pathname: string): string {
  return resolveRouteMeta(pathname)?.title ?? ''
}

export default function MainLayout() {
  const navigate = useNavigate()
  const location = useLocation()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const setAuth = useAuthStore((s) => s.setAuth)
  const logout = useAuthStore((s) => s.logout)
  const hasSessionUser = Boolean(user?.id)

  useEffect(() => registerOnUnauthorized(() => queryClient.clear()), [queryClient])

  // 会话期内自动同步最新角色与权限（挂载时 + 切回前台节流 60s），避免管理员收权后前端长期停留在旧权限快照
  useEffect(() => {
    if (!hasSessionUser) return
    let disposed = false
    let lastSyncAt = 0
    const syncProfile = () => {
      const now = Date.now()
      if (now - lastSyncAt < 60_000) return
      lastSyncAt = now
      void fetchProfile()
        .then((res) => {
          if (!disposed && res?.user) {
            setAuth(res.user, res.permissions ?? null)
          }
        })
        .catch(() => {
          // 401 已由 client.ts 拦截器统一登出，瞬时网络抖动静默忽略
        })
    }
    syncProfile()
    const onVisible = () => {
      if (document.visibilityState === 'visible') syncProfile()
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      disposed = true
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [hasSessionUser, setAuth])
  const themeMode = useThemeStore((s) => s.mode)
  const setThemeMode = useThemeStore((s) => s.setMode)
  const density = useThemeStore((s) => s.density)
  const toggleDensity = useThemeStore((s) => s.toggleDensity)
  const sseStatus = useSSEStatus()
  const sseMeta = SSE_STATUS_META[sseStatus]
  const mainRef = useRef<HTMLElement | null>(null)
  const firstRender = useRef(true)
  const [announcement, setAnnouncement] = useState('')
  const [showBackTop, setShowBackTop] = useState(false)

  // 长页面滚动后显示「回到顶部」（兼容容器内滚动与 window 滚动）
  useEffect(() => {
    const el = mainRef.current
    const onScroll = () => {
      const top = Math.max(el?.scrollTop ?? 0, window.scrollY ?? 0)
      setShowBackTop(top > 480)
    }
    el?.addEventListener('scroll', onScroll, { passive: true })
    window.addEventListener('scroll', onScroll, { passive: true })
    onScroll()
    return () => {
      el?.removeEventListener('scroll', onScroll)
      window.removeEventListener('scroll', onScroll)
    }
  }, [])

  // 路由切换：更新浏览器标题、播报页面名，并把焦点移交主内容。
  // 首次加载只设标题，不抢焦点、不播报，保证 Tab 首站是跳转链接。
  useEffect(() => {
    const title = routeTitle(location.pathname)
    document.title = title ? `${title} · UniDeploy` : 'UniDeploy - 统一云原生交付平台'
    if (firstRender.current) {
      firstRender.current = false
      return
    }
    setAnnouncement(title ? `已导航到${title}` : '')
    // 切页重置滚动位置，避免新页面停在上一页的滚动位置
    window.scrollTo?.({ top: 0 })
    mainRef.current?.scrollTo?.({ top: 0 })
    mainRef.current?.focus({ preventScroll: true })
  }, [location.pathname])

  // 应用详情页面包屑（spec：顶栏 应用管理 / 应用名，可点击返回列表）；
  // 订阅式读取：详情数据到达时重渲染（getQueryData 非响应式，会一直显示 UUID）
  const detailAppId = /^\/applications\/([^/]+)$/.exec(location.pathname)?.[1]
  // 构建详情页面包屑（B3）：发布记录 / 构建详情，与其它模块「列表 / 详情」结构一致
  const buildDetailId = /^\/builds\/([^/]+)$/.exec(location.pathname)?.[1]
  const menuCtx: MenuContext = { user, permissions }
  const canViewApps = can(menuCtx, PERM.ApplicationsView)
  const detailAppQuery = useQuery({
    queryKey: ['application', detailAppId],
    queryFn: () => getApplication(detailAppId!),
    enabled: !!detailAppId && canViewApps,
    staleTime: 30_000,
  })
  const { data: detailAppData, isLoading: isLoadingDetail } = detailAppQuery

  // 应用详情标题跟随具体应用名（B7）：详情数据到达后覆盖路由级「应用管理」
  useEffect(() => {
    if (detailAppId && detailAppData) {
      document.title = `${detailAppData.name} · UniDeploy`
    }
  }, [detailAppId, detailAppData])

  // 接管工作台为独立导航入口；preview/tasks 子页经最长前缀归入其选中态
  // 待审批全局角标（S4 统一口径）：合并部署待审批 + DAG 流水线审批节点待审批，
  // deployment.* 与 pipeline.* SSE 事件即时失效，60s 轮询兜底。
  const canApprove = can(menuCtx, PERM.ApprovalsView)
  const pendingApprovalCount = useQuery({
    queryKey: ['pending-approvals-count'],
    queryFn: async () => {
      const [deploySettled, pipelineSettled] = await Promise.allSettled([
        listDeployments({ status: 'pending_approval', page: 1, page_size: 1 }),
        listPipelineApprovals({ status: 'pending', page: 1, page_size: 1 }),
      ])
      if (deploySettled.status === 'rejected' && pipelineSettled.status === 'rejected') {
        throw deploySettled.reason
      }
      const deployTotal = deploySettled.status === 'fulfilled' ? (deploySettled.value?.total ?? 0) : 0
      const pipelineTotal = pipelineSettled.status === 'fulfilled' ? (pipelineSettled.value?.total ?? 0) : 0
      return deployTotal + pipelineTotal
    },
    placeholderData: (prev) => prev,
    enabled: canApprove,
    refetchInterval: 60_000,
    refetchIntervalInBackground: false,
  })
  const features = usePlatformFeatures(!!user)
  const menuItems = buildMenuItems(menuCtx, pendingApprovalCount.data, features.artifacts_enabled)
  const menuKeys = (menuItems ?? []).flatMap((it) =>
    it && 'children' in it && Array.isArray(it.children)
      ? it.children.map((child) => String(child?.key ?? ''))
      : [String(it?.key ?? '')],
  )
  // 子页（如应用详情）按最长前缀归入列表页菜单选中态；
  // 部署详情（/deployments/:id）归属「发布记录」，避免误高亮「部署控制台」
  const resolveMenuKey = (pathname: string): string => {
    if (/^\/deployments\/(?!pending-approvals(?:\/|$)|history(?:\/|$))[^/]+$/.test(pathname)) {
      if (menuKeys.includes('/records')) return '/records'
    }
    const hit = [...menuKeys]
      .sort((a, b) => b.length - a.length)
      .find((k) => k && (pathname === k || pathname.startsWith(`${k}/`)))
    return hit ?? pathname
  }
  const selectedKey =
    location.pathname === '/' ? '/dashboard' : resolveMenuKey(location.pathname)
  const isMobile = useIsMobile()
  const isCompactSider = useIsMobile(1340)
  const siderWidth = isCompactSider ? 196 : 220
  const focusMode = isFocusPath(location.pathname)
  // 运行详情预览为整页沉浸式（无侧栏）：保留返回与「查看编排」作为导航出口
  const hideSider = focusMode && location.pathname.startsWith('/pipelines/dag-runs')

  const [collapsed, setCollapsed] = useState(() => localStorage.getItem(SIDER_COLLAPSE_KEY) === '1')
  // 专注模式只影响展示，不写回用户折叠偏好
  const collapsedView = focusMode || collapsed
  // 窄屏导航抽屉：与宽屏折叠偏好独立，避免移动端开关污染桌面记忆
  const [mobileNavOpen, setMobileNavOpen] = useState(false)
  // 折叠偏好持久化
  useEffect(() => {
    localStorage.setItem(SIDER_COLLAPSE_KEY, collapsed ? '1' : '0')
  }, [collapsed])
  // 路由变化后收起移动端抽屉
  useEffect(() => {
    setMobileNavOpen(false)
  }, [location.pathname])
  // 切回宽屏时同步关闭抽屉，避免残留打开态在下次变窄时意外弹出
  useEffect(() => {
    if (!isMobile) setMobileNavOpen(false)
  }, [isMobile])

  const [pwdOpen, setPwdOpen] = useState(false)
  const [tokensOpen, setTokensOpen] = useState(false)
  const [paletteOpen, setPaletteOpen] = useState(false)
  const [userMenuOpen, setUserMenuOpen] = useState(false)
  const showControlPlane = can(menuCtx, PERM.SettingsView) || can(menuCtx, PERM.EnvironmentsManage)
  const topLevelGroup = resolveRouteGroup(location.pathname)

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

  const effectiveRoles =
    user?.roles && user.roles.length > 0
      ? user.roles
      : user?.role
        ? [user.role]
        : []
  const userMenuItems: MenuProps['items'] = [
    {
      key: 'profile',
      label: (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
          <Typography.Text strong style={{ fontSize: 13 }}>
            {user?.username ?? '未知用户'}
          </Typography.Text>
          {effectiveRoles.length > 0 && (
            <Space size={4} wrap>
              {effectiveRoles.map((r) => (
                <Tag
                  key={r}
                  color={r === 'admin' ? 'gold' : r === 'ops' ? 'purple' : 'blue'}
                  style={{ marginInlineEnd: 0, fontSize: 12, lineHeight: '18px' }}
                >
                  {roleLabels[r] ?? r}
                </Tag>
              ))}
            </Space>
          )}
        </div>
      ),
      disabled: true,
    },
    { type: 'divider' },
    { key: 'change-password', icon: <LockOutlined />, label: '修改密码' },
    { key: 'api-tokens', icon: <KeyOutlined />, label: 'API Token' },
    { key: 'logout', icon: <LogoutOutlined />, label: '退出登录' },
  ]

  // 标题按真实 pathname 解析：takeover 子页（tasks/preview）须命中各自条目，
  // 根路径与菜单高亮一样归入仪表盘
  const pageTitle = resolveTitle(location.pathname === '/' ? '/dashboard' : location.pathname)

  const brandBlock = (collapsedView: boolean) => (
    <div
      className={`ud-sider-brand${collapsedView ? ' ud-sider-brand-collapsed' : ''}`}
      style={!collapsedView && isCompactSider ? { padding: '0 14px' } : undefined}
    >
      <span className="ud-brand-mark">U</span>
      {!collapsedView && (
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
  )

  const menuBlock = (inlineCollapsed: boolean) => (
    <Menu
      mode="inline"
      inlineCollapsed={inlineCollapsed}
      className="ud-sider"
      selectedKeys={[selectedKey]}
      items={menuItems}
      onClick={({ key }) => {
        navigate(key)
        setMobileNavOpen(false)
      }}
      style={{
        background: 'transparent',
        borderInlineEnd: 'none',
        paddingInline: !inlineCollapsed && isCompactSider ? 8 : 12,
      }}
    />
  )

  return (
    <Layout className="ud-page-bg ud-app-shell">
      {/* 键盘用户跳转链接：Tab 首次聚焦时浮出，直达主内容 */}
      <a className="ud-skip-link" href="#ud-main-content">
        跳到主内容
      </a>
      {/* 屏幕阅读器导航播报（视觉隐藏） */}
      <div className="ud-sr-only" role="status" aria-live="polite" aria-atomic="true">
        {announcement}
      </div>
      {isMobile ? (
        // 窄屏：导航收进抽屉，由 Header 汉堡键唤出（原实现恒为 0 宽且无法打开）
        <Drawer
          placement="left"
          width={256}
          open={mobileNavOpen}
          onClose={() => setMobileNavOpen(false)}
          closable={false}
          rootClassName="ud-sider-drawer"
          styles={{ header: { display: 'none' } }}
        >
          {brandBlock(false)}
          {menuBlock(false)}
          {showControlPlane && (
            <div className="ud-sider-foot">
              <ControlPlaneStatus />
            </div>
          )}
        </Drawer>
      ) : hideSider ? null : (
        <Sider
          width={siderWidth}
          collapsedWidth={64}
          collapsed={collapsedView}
          trigger={null}
          theme="light"
          className="ud-sider-shell"
          style={{
            height: '100%',
            overflow: 'auto',
          }}
        >
          {brandBlock(collapsedView)}
          {menuBlock(collapsedView)}
          {/* 折叠控制贴在侧栏底部：靠近导航、位置固定，比顶栏图标更易发现 */}
          {!focusMode && <div className={`ud-sider-foot${collapsed ? ' is-collapsed' : ''}`}>
            {showControlPlane && !collapsed && (
              <ControlPlaneStatus />
            )}
            <Button
              type="text"
              data-testid="sider-toggle"
              aria-pressed={collapsed}
              aria-label={collapsed ? '展开侧边栏' : '收起侧边栏'}
              title={collapsed ? '展开侧边栏' : '收起侧边栏'}
              icon={collapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
              onClick={() => setCollapsed((v) => !v)}
            >
              {!collapsed && '收起'}
            </Button>
          </div>}
        </Sider>
      )}
      <Layout className="ud-app-shell-body">
        {/* 专注模式（DAG 编辑 / 运行）：页面自带面包屑顶栏，隐藏全局 Header 与页面标题 */}
        {(!focusMode || isMobile) && (
        <Header
          className="ud-glass-strong ud-header"
          style={{
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            paddingInline: 16,
            flexShrink: 0,
            zIndex: 100,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0, flex: 1 }}>
            {/* 顶栏汉堡仅窄屏：打开导航抽屉；桌面折叠控制已移至侧栏底部 */}
            {isMobile && (
              <Button
                type="text"
                aria-pressed={mobileNavOpen}
                aria-label={mobileNavOpen ? '关闭导航菜单' : '打开导航菜单'}
                title={mobileNavOpen ? '关闭导航菜单' : '打开导航菜单'}
                data-testid="sider-toggle"
                icon={mobileNavOpen ? <MenuFoldOutlined /> : <MenuUnfoldOutlined />}
                onClick={() => setMobileNavOpen((v) => !v)}
              />
            )}
            {detailAppId ? (
              <nav className="ud-topbar-trail" aria-label="面包屑">
                <Typography.Link className="ud-topbar-link" onClick={() => navigate('/applications')}>
                  应用管理
                </Typography.Link>
                <span className="ud-topbar-sep" aria-hidden="true">/</span>
                <Typography.Text strong className="ud-topbar-title" data-testid="page-title" ellipsis style={{ maxWidth: 320 }}>
                  {detailAppData?.name ?? (isLoadingDetail ? '加载中…' : detailAppId.slice(0, 8))}
                </Typography.Text>
              </nav>
            ) : buildDetailId ? (
              <nav className="ud-topbar-trail" aria-label="面包屑">
                <Typography.Link className="ud-topbar-link" onClick={() => navigate('/records?tab=builds')}>
                  发布记录
                </Typography.Link>
                <span className="ud-topbar-sep" aria-hidden="true">/</span>
                <Typography.Text strong className="ud-topbar-title" data-testid="page-title">
                  构建详情
                </Typography.Text>
              </nav>
            ) : isDeploymentDetailPath(location.pathname) ? (
              <nav className="ud-topbar-trail" aria-label="面包屑">
                <Typography.Link className="ud-topbar-link" onClick={() => navigate('/records?tab=deploys')}>
                  发布记录
                </Typography.Link>
                <span className="ud-topbar-sep" aria-hidden="true">/</span>
                <Typography.Text strong className="ud-topbar-title" data-testid="page-title">
                  部署详情
                </Typography.Text>
              </nav>
            ) : location.pathname === '/takeover/preview' ? (
              <nav className="ud-topbar-trail" aria-label="面包屑">
                <Typography.Link className="ud-topbar-link" onClick={() => navigate('/takeover')}>
                  存量纳管
                </Typography.Link>
                <span className="ud-topbar-sep" aria-hidden="true">/</span>
                <Typography.Text strong className="ud-topbar-title" data-testid="page-title">
                  清单预览
                </Typography.Text>
              </nav>
            ) : location.pathname.startsWith('/takeover/tasks/') ? (
              <nav className="ud-topbar-trail" aria-label="面包屑">
                <Typography.Link className="ud-topbar-link" onClick={() => navigate('/takeover')}>
                  存量纳管
                </Typography.Link>
                <span className="ud-topbar-sep" aria-hidden="true">/</span>
                <Typography.Text strong className="ud-topbar-title" data-testid="page-title">
                  纳管任务详情
                </Typography.Text>
              </nav>
            ) : (
              <div className="ud-topbar-trail">
                {topLevelGroup && (
                  <>
                    <span className="ud-topbar-group">{topLevelGroup}</span>
                    <span className="ud-topbar-sep" aria-hidden="true">
                      /
                    </span>
                  </>
                )}
                <Typography.Text strong className="ud-topbar-title" data-testid="page-title">
                  {pageTitle}
                </Typography.Text>
              </div>
            )}
          </div>
          {/* Header 默认继承 56px 行高，会把纯文本按钮撑高溢出；此处收回正常行高 */}
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, lineHeight: 'normal', flexShrink: 0 }}>
            <button
              type="button"
              className="ud-cmd-trigger"
              data-testid="command-palette-trigger"
              onClick={() => setPaletteOpen(true)}
              title={`搜索（${PALETTE_KBD}）`}
              aria-label={`打开全局搜索（${PALETTE_KBD}）`}
            >
              <SearchOutlined />
              <span className="ud-cmd-trigger-text">
                <span className="ud-cmd-trigger-long">搜索或跳转…</span>
                <span className="ud-cmd-trigger-short">搜索…</span>
              </span>
              <kbd className="ud-cmd-trigger-kbd">{PALETTE_KBD}</kbd>
            </button>
            {/* 全局上下文：实时通道状态，窄屏只保留圆点 */}
            <span
              className="ud-conn-status"
              data-tone={sseMeta.tone}
              title={`实时通道：${sseMeta.label}`}
            >
              <span className="ud-conn-dot" aria-hidden="true" />
              <span className="ud-conn-label">{sseMeta.label}</span>
            </span>
            <span className="ud-header-divider" aria-hidden="true" />
            <Button
              type="text"
              data-testid="header-home-link"
              aria-label="产品主页"
              title="打开 UniDeploy 产品主页"
              icon={<HomeOutlined />}
              onClick={() => navigate('/home')}
              style={{ color: 'var(--ud-text-tertiary)' }}
            />
            <Button
              type="text"
              data-testid="header-docs-link"
              aria-label="使用文档"
              title="打开 UniDeploy 使用文档"
              icon={<BookOutlined />}
              onClick={() => navigate('/docs')}
              style={{ color: 'var(--ud-text-tertiary)' }}
            />
            <Button
              type="text"
              data-testid="density-toggle"
              aria-label="切换密度"
              title={density === 'compact' ? '切换为舒适密度' : '切换为紧凑密度'}
              icon={density === 'compact' ? <ExpandOutlined /> : <CompressOutlined />}
              onClick={toggleDensity}
              style={{ color: 'var(--ud-text-tertiary)' }}
            />
            <Dropdown
              trigger={['click']}
              placement="bottomRight"
              menu={{
                items: THEME_MENU_ITEMS,
                selectable: true,
                selectedKeys: [themeMode],
                onClick: ({ key }) => setThemeMode(key as ThemeMode),
              }}
            >
              <Button
                type="text"
                data-testid="theme-toggle"
                aria-label={`主题：${THEME_LABELS[themeMode]}`}
                title={`主题：${THEME_LABELS[themeMode]}`}
                icon={THEME_ICONS[themeMode]}
                style={{ color: 'var(--ud-text-tertiary)' }}
              />
            </Dropdown>
            <span className="ud-header-divider" aria-hidden="true" />
            <Dropdown
              open={userMenuOpen && !tokensOpen && !pwdOpen}
              onOpenChange={(open) => setUserMenuOpen(open && !tokensOpen && !pwdOpen)}
              trigger={['click']}
              placement="bottomRight"
              menu={{
                items: userMenuItems,
                onClick: ({ key }) => {
                  setUserMenuOpen(false)
                  if (key === 'logout') {
                    // 先清服务端会话 Cookie（失败不阻塞本地登出）
                    void apiLogout().catch(() => undefined)
                    logout()
                    queryClient.clear()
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
            <button
              type="button"
              aria-haspopup="menu"
              style={{
                cursor: 'pointer',
                display: 'flex',
                alignItems: 'center',
                gap: 8,
                padding: '4px 8px',
                borderRadius: 8,
                border: 'none',
                background: 'transparent',
                color: 'inherit',
                font: 'inherit',
              }}
            >
              {/* 渐变描边头像 */}
              <span className="ud-avatar-ring">
                <Avatar size={26} icon={<UserOutlined />} />
              </span>
              <span className="ud-header-username">{user?.username ?? '未知用户'}</span>
            </button>
          </Dropdown>
          </div>
        </Header>
        )}
        <Content
          id="ud-main-content"
          ref={mainRef}
          tabIndex={-1}
          className={`ud-main-content${isFullBleedPath(location.pathname) ? ' ud-main-content-bleed' : ''}${focusMode ? ' ud-main-content-focus' : ''}`}
        >
          <div className="ud-page-enter">
            <ErrorBoundary>
              <Outlet />
            </ErrorBoundary>
          </div>
          {showBackTop && (
            <Button
              className="ud-back-top"
              shape="circle"
              icon={<VerticalAlignTopOutlined />}
              aria-label="回到顶部"
              title="回到顶部"
              onClick={() => {
                const behavior: ScrollBehavior = window.matchMedia('(prefers-reduced-motion: reduce)').matches
                  ? 'auto'
                  : 'smooth'
                mainRef.current?.scrollTo?.({ top: 0, behavior })
                window.scrollTo?.({ top: 0, behavior })
              }}
            />
          )}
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
        width={isMobile ? '100%' : 'min(880px, 94vw)'}
        destroyOnHidden
      >
        <ApiTokenCard />
      </Drawer>
    </Layout>
  )
}
