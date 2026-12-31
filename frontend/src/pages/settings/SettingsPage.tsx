import { useEffect, useRef, useState } from 'react'
import { useBlocker, useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckCircleFilled, CompassOutlined } from '@ant-design/icons'
import { Button, Input, Modal, Select, Space, Tag, Typography } from 'antd'
import { listEnvironments } from '../../api/environments'
import { queryKeys } from '../../api/queryKeys'
import { listCredentialOptions } from '../../api/settings'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import GlassCard from '../../components/ui/GlassCard'
import PageHeader from '../../components/ui/PageHeader'
import NotificationSettingsPage from './NotificationSettings'
import LDAPSettingsPage from './LDAPSettings'
import JenkinsSettingsPage from './JenkinsSettings'
import SecurityScannerSettingsPage from './SecurityScannerSettings'
import PlatformSettingsPage from './PlatformSettings'
import CredentialSettingsPage from './CredentialSettings'
import BuildCredentialSettingsPage from './BuildCredentialSettings'
import BaseImageSettingsPage from './BaseImageSettings'
import BuildTemplateSettingsPage from './BuildTemplateSettings'
import PipelineTemplateSettingsPage from './PipelineTemplateSettings'
import GitLabRepoSettingsPage from './GitLabRepoSettings'
import RoleManagementPage from './RoleManagement'
import UserManagementPage from './UserManagement'
import AuditLogSettingsPage from './AuditLogSettings'

export default function SettingsPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canManage = hasPerm(user, permissions, PERM.SettingsManage)
  const canUsers = hasPerm(user, permissions, PERM.UsersManage)
  const canAudit = hasPerm(user, permissions, PERM.SettingsView)
  // 设置分区多达 10 个：桌面改左侧分区导航避免顶部拥挤，窄屏仍回退顶部标签
  // 折叠判定按设置卡内容实际宽度而非视口：1280px 视口展开侧栏时内容仍充足，
  // 按视口（useIsMobile <992px）虽不会误判，但内容宽度口径对侧栏折叠/聚焦模式等布局变化更稳健
  const rootRef = useRef<HTMLDivElement>(null)
  const [navNarrow, setNavNarrow] = useState(false)
  useEffect(() => {
    const el = rootRef.current
    if (!el) return
    const observer = new ResizeObserver(([entry]) => {
      // 左侧导航 196px + 面板留白，内容区宽 >= 740px（含 1120px+ 分屏与 1280px/1440px 桌面端）始终保留左侧分组导航，窄屏切顶部下拉
      setNavNarrow((entry?.contentRect.width ?? Number.POSITIVE_INFINITY) < 740)
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [])
  const isMobile = navNarrow
  const queryClient = useQueryClient()
  const [dirty, setDirty] = useState(false)
  // 脏表单跟踪：input/change 只增不清——弹窗表单取消卸载后若不清 dirty，
  // useBlocker 会带着已消失的「未保存改动」卡死切 Tab；按表单元素跟踪，
  // 卸载（含 antd Modal destroyOnHidden）后无在挂脏表单即重置
  const dirtyFormsRef = useRef<Set<Element>>(new Set())

  // 未保存改动检测：仅统计真实配置表单字段，严格忽略搜索框、筛选下拉及行内筛选表单（如审计日志/用户筛选）
  useEffect(() => {
    const el = rootRef.current
    if (!el) return
    const isFilterInput = (target: HTMLElement | null): boolean => {
      if (!target) return true
      if (target.getAttribute('type') === 'search') return true
      if (
        target.closest(
          '.ant-input-search, .ant-select-selection-search, .ud-settings-search, .ant-form-inline, [role="search"], [data-settings-filter="true"]',
        )
      ) {
        return true
      }
      return false
    }
    const onEdit = (e: Event) => {
      const target = e.target as HTMLElement | null
      if (isFilterInput(target)) return
      const form = target?.closest('.ant-form')
      if (!form || !el.contains(form)) return
      dirtyFormsRef.current.add(form)
      setDirty(true)
    }
    el.addEventListener('input', onEdit, true)
    el.addEventListener('change', onEdit, true)
    const observer = new MutationObserver(() => {
      const forms = dirtyFormsRef.current
      for (const form of forms) {
        if (!form.isConnected) forms.delete(form)
      }
      if (forms.size === 0) setDirty(false)
    })
    observer.observe(el, { childList: true, subtree: true })
    return () => {
      el.removeEventListener('input', onEdit, true)
      el.removeEventListener('change', onEdit, true)
      observer.disconnect()
    }
  }, [])

  // 保存成功后才清除 dirty：按 mutationKey 精确识别设置保存动作，
  // 保存失败 / 仅测试连接 / 删除等不会误清，避免带着未保存改动离开。
  useEffect(() => {
    return queryClient.getMutationCache().subscribe((event) => {
      const mutation = event.mutation
      if (
        event.type === 'updated' &&
        mutation?.state.status === 'success' &&
        mutation.options.mutationKey?.[0] === 'settings-save'
      ) {
        dirtyFormsRef.current.clear()
        setDirty(false)
      }
    })
  }, [queryClient])

  // 刷新/关页兜底
  useEffect(() => {
    if (!dirty) return
    const warn = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty])

  // 站内路由离开拦截（数据路由）
  const blocker = useBlocker(dirty)
  useEffect(() => {
    if (blocker.state === 'blocked' && !dirty) blocker.proceed()
  }, [blocker, dirty])

  const tabs = [
    ...(canManage
      ? [
          { key: 'notifications', label: '通知配置', group: '通用', children: <NotificationSettingsPage /> },
          { key: 'platform', label: '平台设置', group: '通用', children: <PlatformSettingsPage /> },
          { key: 'ldap', label: 'LDAP 配置', group: '认证与集成', children: <LDAPSettingsPage /> },
          { key: 'jenkins', label: 'Jenkins 配置', group: '认证与集成', children: <JenkinsSettingsPage /> },
          { key: 'security-scanners', label: '安全扫描集成', group: '认证与集成', children: <SecurityScannerSettingsPage /> },
          { key: 'gitlab', label: 'GitOps 配置仓库', group: '认证与集成', children: <GitLabRepoSettingsPage /> },
          { key: 'credentials', label: '镜像凭证', group: '构建与制品', children: <CredentialSettingsPage /> },
          { key: 'build-credentials', label: '构建凭证', group: '构建与制品', children: <BuildCredentialSettingsPage /> },
          { key: 'base-images', label: '基础镜像', group: '构建与制品', children: <BaseImageSettingsPage /> },
          { key: 'build-templates', label: '构建模板', group: '构建与制品', children: <BuildTemplateSettingsPage /> },
          { key: 'pipeline-templates', label: '流水线模板', group: '部署资源', children: <PipelineTemplateSettingsPage /> },
        ]
      : []),
    ...(canManage || canUsers
      ? [{ key: 'roles', label: '角色管理', group: '权限与成员', children: <RoleManagementPage /> }]
      : []),
    ...(canUsers
      ? [{ key: 'users', label: '用户管理', group: '权限与成员', children: <UserManagementPage /> }]
      : []),
    ...(canAudit
      ? [{ key: 'audit-logs', label: '审计日志', group: '权限与成员', children: <AuditLogSettingsPage /> }]
      : []),
  ]

  // 按职责分组：11 个分区平铺时难以定位，分组后导航更短；支持按名称过滤
  const [navQuery, setNavQuery] = useState('')
  const keyword = navQuery.trim().toLowerCase()
  const visibleTabs = keyword
    ? tabs.filter((tab) => tab.label.toLowerCase().includes(keyword))
    : tabs
  const groups = visibleTabs.reduce<{ name: string; items: typeof tabs }[]>((acc, tab) => {
    const group = acc.find((g) => g.name === tab.group)
    if (group) group.items.push(tab)
    else acc.push({ name: tab.group, items: [tab] })
    return acc
  }, [])

  // URL ?tab= 为唯一事实源：刷新/分享链接后停留在同一设置分区；
  // 无权限访问该分区或未指定时回退到第一个可见分区
  const tabParam = searchParams.get('tab') ?? ''
  const visibleKeys = tabs.map((t) => t.key)
  const activeKey: string = visibleKeys.includes(tabParam) ? tabParam : visibleKeys[0]

  // 旧深链收敛：?tab=takeover 迁出至 /takeover，?tab=deploy-hosts 归并至 /environments?tab=hosts
  const navigate = useNavigate()
  useEffect(() => {
    if (tabParam === 'takeover') navigate('/takeover', { replace: true })
    else if (tabParam === 'deploy-hosts') navigate('/environments?tab=hosts', { replace: true })
  }, [tabParam, navigate])

  const [guideDismissed, setGuideDismissed] = useState(() => {
    try {
      return window.localStorage.getItem('unideploy-settings-guide-dismissed') === '1'
    } catch {
      return false
    }
  })

  const guideCredsQuery = useQuery({
    queryKey: ['settings-guide-creds'],
    queryFn: () => listCredentialOptions().catch(() => []),
    enabled: canManage && !guideDismissed,
    staleTime: 60_000,
    retry: false,
  })
  const guideEnvsQuery = useQuery({
    queryKey: queryKeys.environments.all,
    queryFn: () => listEnvironments().catch(() => []),
    enabled: canManage && !guideDismissed,
    staleTime: 60_000,
    retry: false,
  })
  const hasCreds = (guideCredsQuery.data?.length ?? 0) > 0
  const hasEnvs = (guideEnvsQuery.data?.length ?? 0) > 0
  const showSetupGuide =
    canManage &&
    !guideDismissed &&
    guideCredsQuery.isSuccess &&
    guideEnvsQuery.isSuccess &&
    (!hasCreds || !hasEnvs)

  const dismissGuide = () => {
    setGuideDismissed(true)
    try {
      window.localStorage.setItem('unideploy-settings-guide-dismissed', '1')
    } catch {
      // ignore storage errors
    }
  }

  const setTab = (key: string) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        next.set('tab', key)
        return next
      },
      { replace: true },
    )
  }

  return (
    <div ref={rootRef}>
      <PageHeader title="系统设置" subtitle="通知、认证、流水线与访问控制" />
      {showSetupGuide && (
        <GlassCard
          style={{ marginBottom: 16 }}
          title={
            <Space size={8}>
              <CompassOutlined style={{ color: 'var(--ud-primary)' }} />
              <span>管理员 3 步快速初始化清单</span>
              <Typography.Text type="secondary" style={{ fontSize: 12, fontWeight: 400 }}>
                先完成前两项必填配置即可开始发版，其余高级项可按需再配
              </Typography.Text>
            </Space>
          }
          extra={
            <Button size="small" type="text" onClick={dismissGuide}>
              不再提示
            </Button>
          }
        >
          <Space wrap size={[12, 12]}>
            <Button
              type={hasCreds ? 'default' : 'primary'}
              ghost={!hasCreds}
              icon={hasCreds ? <CheckCircleFilled style={{ color: 'var(--ud-success)' }} /> : undefined}
              onClick={() => setTab('credentials')}
            >
              1. 配置镜像凭证 {hasCreds ? '（已完成）' : '（必填）'}
            </Button>
            <Button
              type={hasEnvs ? 'default' : 'primary'}
              ghost={!hasEnvs}
              icon={hasEnvs ? <CheckCircleFilled style={{ color: 'var(--ud-success)' }} /> : undefined}
              onClick={() => navigate('/environments')}
            >
              2. 接入发布环境 {hasEnvs ? '（已完成）' : '（必填）'}
            </Button>
            <Button onClick={() => setTab('notifications')}>
              3. 配置群通知渠道 <Tag style={{ marginInlineStart: 6, marginInlineEnd: 0 }}>可选</Tag>
            </Button>
          </Space>
        </GlassCard>
      )}
      <GlassCard>
        {isMobile ? (
          // 窄屏分区改用下拉导航：11 个分区在顶部 Tab 会收进无文字的「…」，
          // 点击不稳定且不可发现（B9 / 设计项 6）
          <div>
            <div style={{ display: 'flex', alignItems: 'center', gap: 12, marginBottom: 16 }}>
              <span style={{ fontSize: 13, color: 'var(--ud-text-secondary)', flexShrink: 0 }}>
                设置分区
              </span>
                  <Select
                    aria-label="设置分区"
                    style={{ flex: 1, minWidth: 0 }}
                    value={activeKey}
                    onChange={(val) => {
                      if (val === '__ext_deploy_hosts__') {
                        navigate('/environments?tab=hosts')
                        return
                      }
                      setTab(val)
                    }}
                    options={[
                      ...tabs.map((t) => ({ label: t.label, value: t.key })),
                      ...(canManage
                        ? [{ label: '部署主机（跳转环境管理 ↗）', value: '__ext_deploy_hosts__' }]
                        : []),
                    ]}
                  />
            </div>
            {tabs.find((t) => t.key === activeKey)?.children}
          </div>
        ) : (
          <div className="ud-settings-shell">
            <div
              className="ud-settings-nav"
              role="tablist"
              aria-orientation="vertical"
              aria-label="设置分区"
              onKeyDown={(event) => {
                const target = event.target as HTMLElement | null
                if (!target || target.getAttribute('role') !== 'tab') return
                if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
                if (visibleTabs.length === 0) return
                event.preventDefault()
                const curIdx = visibleTabs.findIndex((t) => t.key === activeKey)
                let nextIdx = 0
                if (event.key === 'ArrowDown') {
                  nextIdx = curIdx >= 0 ? (curIdx + 1) % visibleTabs.length : 0
                } else if (event.key === 'ArrowUp') {
                  nextIdx = curIdx > 0 ? curIdx - 1 : visibleTabs.length - 1
                } else if (event.key === 'Home') {
                  nextIdx = 0
                } else if (event.key === 'End') {
                  nextIdx = visibleTabs.length - 1
                }
                const nextTab = visibleTabs[nextIdx]
                if (!nextTab) return
                setTab(nextTab.key)
                const navEl = event.currentTarget
                window.requestAnimationFrame(() => {
                  const btn = navEl.querySelector<HTMLButtonElement>(
                    `button[role="tab"][data-tab-key="${nextTab.key}"]`,
                  )
                  btn?.focus()
                })
              }}
            >
              <div className="ud-settings-search">
                <Input.Search
                  allowClear
                  size="small"
                  placeholder="搜索设置项…"
                  aria-label="搜索设置项"
                  value={navQuery}
                  onChange={(event) => setNavQuery(event.target.value)}
                />
              </div>
              {groups.length === 0 && <div className="ud-settings-navempty">没有匹配的设置项</div>}
              {groups.map((group) => (
                <div key={group.name} className="ud-settings-group-wrap">
                  <div className="ud-settings-group">{group.name}</div>
                  {group.items.map((tab) => (
                    <button
                      key={tab.key}
                      type="button"
                      role="tab"
                      data-tab-key={tab.key}
                      aria-selected={tab.key === activeKey}
                      tabIndex={tab.key === activeKey ? 0 : -1}
                      className={`ud-settings-navitem${tab.key === activeKey ? ' is-active' : ''}`}
                      onClick={() => setTab(tab.key)}
                    >
                      {tab.label}
                    </button>
                  ))}
                  {group.name === '部署资源' &&
                    canManage &&
                    (!keyword || '部署主机'.includes(keyword)) && (
                      <button
                        type="button"
                        className="ud-settings-navlink"
                        onClick={() => navigate('/environments?tab=hosts')}
                      >
                        <span>部署主机</span>
                        <span className="ud-settings-navlink-badge">环境页 ↗</span>
                      </button>
                    )}
                </div>
              ))}
            </div>
            <div className="ud-settings-panel">
              {tabs.find((t) => t.key === activeKey)?.children}
            </div>
          </div>
        )}
      </GlassCard>
      <Modal
        open={blocker.state === 'blocked'}
        title="有未保存的修改"
        okText="放弃修改并离开"
        cancelText="继续编辑"
        closable={false}
        maskClosable={false}
        onOk={() => blocker.proceed?.()}
        onCancel={() => blocker.reset?.()}
      >
        离开后，当前设置分区中未保存的修改将丢失。
      </Modal>
    </div>
  )
}
