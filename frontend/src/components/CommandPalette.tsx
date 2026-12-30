import { useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { Input, Modal } from 'antd'
import type { InputRef } from 'antd'
import {
  AlertOutlined,
  AppstoreOutlined,
  AuditOutlined,
  BlockOutlined,
  BookOutlined,
  BranchesOutlined,
  CaretRightOutlined,
  CloudOutlined,
  CloudServerOutlined,
  DashboardOutlined,
  DeploymentUnitOutlined,
  EnvironmentOutlined,
  FileZipOutlined,
  HistoryOutlined,
  HomeOutlined,
  ImportOutlined,
  KeyOutlined,
  NotificationOutlined,
  RocketOutlined,
  SafetyOutlined,
  SearchOutlined,
  SettingOutlined,
  TeamOutlined,
  ToolOutlined,
  UserOutlined,
} from '@ant-design/icons'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm, isOpsOrAdminUser } from '../auth/permissions'
import { listApplicationOptions } from '../api/applications'
import { listEnvironments } from '../api/environments'
import { usePlatformFeatures } from '../api/features'

interface CommandItem {
  key: string
  group: '动作' | '页面' | '应用' | '环境' | '设置'
  icon: ReactNode
  label: string
  path: string
  /** 任一权限命中即展示；不填则始终展示 */
  permAny?: string[]
  /** 仅运维/管理员或具备环境管理权限者可见（与侧边栏可见性严格对齐） */
  opsOrEnvManageOnly?: boolean
}

const PAGE_ITEMS: CommandItem[] = [
  { key: 'nav-home', group: '页面', icon: <HomeOutlined />, label: '产品主页（官网）', path: '/home' },
  { key: 'nav-docs', group: '页面', icon: <BookOutlined />, label: '使用文档中心', path: '/docs' },
  { key: 'nav-dashboard', group: '页面', icon: <DashboardOutlined />, label: '仪表盘', path: '/dashboard', permAny: [PERM.DeploymentsView] },
  { key: 'nav-apps', group: '页面', icon: <AppstoreOutlined />, label: '应用管理', path: '/applications', permAny: [PERM.ApplicationsView] },
  { key: 'nav-deploy', group: '页面', icon: <RocketOutlined />, label: '部署控制台', path: '/deployments', permAny: [PERM.DeploymentsView], opsOrEnvManageOnly: true },
  { key: 'nav-release-trains', group: '页面', icon: <DeploymentUnitOutlined />, label: '组合发版单', path: '/release-trains', permAny: [PERM.DeploymentsView] },
  { key: 'nav-records', group: '页面', icon: <HistoryOutlined />, label: '发布记录', path: '/records', permAny: [PERM.PipelinesView, PERM.DeploymentsView] },
  { key: 'nav-approvals', group: '页面', icon: <AuditOutlined />, label: '待审批', path: '/deployments/pending-approvals', permAny: [PERM.ApprovalsView] },
  { key: 'nav-artifacts', group: '页面', icon: <FileZipOutlined />, label: '制品管理', path: '/artifacts', permAny: [PERM.ArtifactsView] },
  { key: 'nav-takeover', group: '页面', icon: <ImportOutlined />, label: '接管工作台（存量纳管）', path: '/takeover', permAny: [PERM.DeploymentsCreate], opsOrEnvManageOnly: true },
  { key: 'nav-envs', group: '页面', icon: <CloudServerOutlined />, label: '环境管理', path: '/environments', permAny: [PERM.EnvironmentsView], opsOrEnvManageOnly: true },
  { key: 'nav-deploy-hosts', group: '页面', icon: <CloudServerOutlined />, label: '部署主机', path: '/environments?tab=hosts', permAny: [PERM.EnvironmentsView, PERM.SettingsManage], opsOrEnvManageOnly: true },
  {
    key: 'nav-settings',
    group: '页面',
    icon: <SettingOutlined />,
    label: '系统设置',
    path: '/settings',
    permAny: [PERM.SettingsManage, PERM.UsersManage, PERM.SettingsView],
  },
  { key: 'act-deploy', group: '动作', icon: <RocketOutlined />, label: '发起部署', path: '/deployments', permAny: [PERM.DeploymentsCreate] },
  // S6：触发构建归属应用级流水线，不再跳转只读构建历史页 /pipelines（→ /records?tab=builds）
  { key: 'act-build', group: '动作', icon: <CaretRightOutlined />, label: '触发构建（选择应用）', path: '/applications', permAny: [PERM.PipelinesTrigger] },
  { key: 'set-notifications', group: '设置', icon: <NotificationOutlined />, label: '通知配置', path: '/settings?tab=notifications', permAny: [PERM.SettingsManage] },
  { key: 'set-platform', group: '设置', icon: <SettingOutlined />, label: '平台设置', path: '/settings?tab=platform', permAny: [PERM.SettingsManage] },
  { key: 'set-users', group: '设置', icon: <UserOutlined />, label: '用户管理', path: '/settings?tab=users', permAny: [PERM.UsersManage] },
  { key: 'set-roles', group: '设置', icon: <TeamOutlined />, label: '角色管理', path: '/settings?tab=roles', permAny: [PERM.SettingsManage] },
  { key: 'set-ldap', group: '设置', icon: <CloudOutlined />, label: 'LDAP 配置', path: '/settings?tab=ldap', permAny: [PERM.SettingsManage] },
  { key: 'set-jenkins', group: '设置', icon: <ToolOutlined />, label: 'Jenkins 配置', path: '/settings?tab=jenkins', permAny: [PERM.SettingsManage] },
  { key: 'set-gitlab', group: '设置', icon: <BranchesOutlined />, label: 'GitOps 配置仓库', path: '/settings?tab=gitlab', permAny: [PERM.SettingsManage] },
  { key: 'set-credentials', group: '设置', icon: <KeyOutlined />, label: '镜像凭证', path: '/settings?tab=credentials', permAny: [PERM.SettingsManage] },
  { key: 'set-build-cred', group: '设置', icon: <SafetyOutlined />, label: '构建凭证', path: '/settings?tab=build-credentials', permAny: [PERM.SettingsManage] },
  { key: 'set-base-images', group: '设置', icon: <BlockOutlined />, label: '基础镜像', path: '/settings?tab=base-images', permAny: [PERM.SettingsManage] },
  { key: 'set-build-templates', group: '设置', icon: <CaretRightOutlined />, label: '构建模板', path: '/settings?tab=build-templates', permAny: [PERM.SettingsManage] },
  { key: 'set-pipeline-templates', group: '设置', icon: <DeploymentUnitOutlined />, label: '流水线模板', path: '/settings?tab=pipeline-templates', permAny: [PERM.SettingsManage] },
  { key: 'set-alerts', group: '设置', icon: <AlertOutlined />, label: '告警事件', path: '/settings?tab=notifications', permAny: [PERM.SettingsView, PERM.SettingsManage] },
  { key: 'set-audit-logs', group: '设置', icon: <AuditOutlined />, label: '审计日志', path: '/settings?tab=audit-logs', permAny: [PERM.SettingsView] },
]

const GROUP_ORDER: CommandItem['group'][] = ['动作', '页面', '应用', '环境', '设置']

interface CommandPaletteProps {
  open: boolean
  onClose: () => void
}

// 全局 ⌘K / Ctrl+K 监听在 MainLayout（open 状态源，spec 4.6）：本组件只消费 open/onClose，无二义
export default function CommandPalette({ open, onClose }: CommandPaletteProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const features = usePlatformFeatures(open)
  const [keyword, setKeyword] = useState('')
  const [active, setActive] = useState(0)
  const inputRef = useRef<InputRef>(null)
  const activeRef = useRef<HTMLDivElement>(null)

  const canViewApps = hasPerm(user, permissions, PERM.ApplicationsView)
  const canViewEnvs = hasPerm(user, permissions, PERM.EnvironmentsView)

  const apps = useQuery({
    queryKey: ['palette-applications'],
    queryFn: listApplicationOptions,
    enabled: open && canViewApps,
  })
  const envs = useQuery({
    queryKey: ['palette-environments'],
    queryFn: () => listEnvironments(),
    enabled: open && canViewEnvs,
  })

  const items = useMemo<CommandItem[]>(() => {
    const ctx = { user, permissions }
    const isOpsOrEnvMgr = isOpsOrAdminUser(ctx.user) || hasPerm(ctx.user, ctx.permissions, PERM.EnvironmentsManage)
    const visiblePages = PAGE_ITEMS.filter(
      (it) =>
        (it.key !== 'nav-artifacts' || features.artifacts_enabled) &&
        (!it.opsOrEnvManageOnly || isOpsOrEnvMgr) &&
        (!it.permAny || it.permAny.some((p) => hasPerm(ctx.user, ctx.permissions, p))),
    )
    const appItems: CommandItem[] = canViewApps
      ? (apps.data ?? []).map((a) => ({
          key: `app-${a.id}`,
          group: '应用',
          icon: <AppstoreOutlined />,
          label: a.name,
          path: `/applications/${a.id}`,
        }))
      : []
    const envItems: CommandItem[] = canViewEnvs
      ? (envs.data ?? []).map((e) => ({
          key: `env-${e.id}`,
          group: '环境',
          icon: <EnvironmentOutlined />,
          label: e.name,
          path: `/environments?highlight=${e.id}`,
        }))
      : []
    return [...visiblePages, ...appItems, ...envItems]
  }, [user, permissions, features.artifacts_enabled, canViewApps, canViewEnvs, apps.data, envs.data])

  const filtered = useMemo(() => {
    const kw = keyword.trim().toLowerCase()
    if (!kw) return items
    return items.filter((it) => it.label.toLowerCase().includes(kw))
  }, [items, keyword])

  // 分组渲染与键盘上下选择共享同一有序序列（动作 → 页面 → 应用 → 环境 → 设置）
  const groups = useMemo(
    () =>
      GROUP_ORDER.map((g) => ({
        group: g,
        list: filtered.filter((it) => it.group === g),
      })).filter((g) => g.list.length > 0),
    [filtered],
  )
  const orderedFiltered = useMemo(() => groups.flatMap((g) => g.list), [groups])

  // 关键词变化后高亮复位；面板重开时清关键词
  useEffect(() => setActive(0), [keyword])
  useEffect(() => {
    if (open) {
      setKeyword('')
      setActive(0)
    }
  }, [open])
  useEffect(() => {
    activeRef.current?.scrollIntoView({ block: 'nearest' })
  }, [active, orderedFiltered.length])

  const run = (item: CommandItem | undefined) => {
    if (!item) return
    onClose()
    navigate(item.path)
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActive((i) => (orderedFiltered.length ? (i + 1) % orderedFiltered.length : 0))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActive((i) =>
        orderedFiltered.length ? (i - 1 + orderedFiltered.length) % orderedFiltered.length : 0,
      )
    } else if (e.key === 'Enter') {
      e.preventDefault()
      run(orderedFiltered[active])
    }
  }

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      closable={false}
      width="min(560px, 92vw)"
      styles={{ body: { padding: 0 } }}
      style={{ top: 96 }}
    >
      <div style={{ padding: '12px 16px 0' }}>
        <Input
          ref={inputRef}
          size="large"
          variant="borderless"
          autoFocus
          role="combobox"
          aria-expanded={open}
          aria-controls="ud-cmd-listbox"
          aria-autocomplete="list"
          aria-activedescendant={
            orderedFiltered[active] ? `ud-cmd-opt-${orderedFiltered[active].key}` : undefined
          }
          prefix={<SearchOutlined style={{ color: 'var(--ud-text-tertiary)' }} />}
          placeholder="搜索动作、页面、应用、环境…（↑↓ 选择，Enter 跳转）"
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          onKeyDown={onKeyDown}
        />
      </div>
      <div
        id="ud-cmd-listbox"
        role="listbox"
        aria-label="命令列表"
        style={{ maxHeight: 360, overflowY: 'auto', padding: '8px 8px 12px' }}
      >
        {groups.length === 0 && (
          <div className="ud-cmd-empty" style={{ padding: '24px 0', textAlign: 'center', fontSize: 13 }}>
            无匹配结果
          </div>
        )}
        {groups.map(({ group, list }) => (
          <div key={group} role="group" aria-labelledby={`ud-cmd-grp-${group}`}>
            <div
              id={`ud-cmd-grp-${group}`}
              className="ud-cmd-group"
              style={{ padding: '8px 12px 4px', fontSize: 12, fontWeight: 500 }}
            >
              {group}
            </div>
            {list.map((item) => {
              const idx = orderedFiltered.indexOf(item)
              const isActive = idx === active
              return (
                <div
                  key={item.key}
                  id={`ud-cmd-opt-${item.key}`}
                  role="option"
                  aria-selected={isActive}
                  ref={isActive ? activeRef : undefined}
                  className={`ud-cmd-item${isActive ? ' is-active' : ''}`}
                  onClick={() => run(item)}
                  onMouseEnter={() => setActive(idx)}
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: 10,
                    padding: '8px 12px',
                    borderRadius: 8,
                    fontSize: 13,
                  }}
                >
                  <span className="ud-cmd-icon">{item.icon}</span>
                  <span data-testid="command-label">{item.label}</span>
                </div>
              )
            })}
          </div>
        ))}
      </div>
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 12,
          padding: '8px 16px',
          borderTop: '1px solid var(--ud-border)',
          fontSize: 11.5,
          color: 'var(--ud-text-tertiary)',
        }}
      >
        <span>↑↓ 选择项 · Enter 跳转 · Esc 关闭</span>
        <span>全局命令面板</span>
      </div>
    </Modal>
  )
}
