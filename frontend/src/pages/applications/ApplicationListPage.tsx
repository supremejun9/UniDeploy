import { useEffect, useMemo, useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AppstoreOutlined,
  DeleteOutlined,
  FolderOutlined,
  MoreOutlined,
  PlusOutlined,
  ReloadOutlined,
  RightOutlined,
  RocketOutlined,
  SendOutlined,
  TagOutlined,
  UnorderedListOutlined,
} from '@ant-design/icons'
import { Alert, Button, Dropdown, Input, Popover, Segmented, Select, Skeleton, Space, Table, Tag, Tooltip, Typography } from 'antd'
import type { ColumnsType, TablePaginationConfig } from 'antd/es/table'
import {
  listApplications,
  listDeploymentLocationOptions,
} from '../../api/applications'
import { listEnvironments } from '../../api/environments'
import { listProjectGroups } from '../../api/projectGroups'
import { extractErrorMessage } from '../../api/client'
import { invalidateApplications, queryKeys } from '../../api/queryKeys'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm, isAdminUser } from '../../auth/permissions'
import EmptyState from '../../components/EmptyState'
import { useDeploymentActions } from '../../components/deployment/useDeploymentActions'
import PrimaryButton from '../../components/ui/PrimaryButton'
import GlassCard from '../../components/ui/GlassCard'
import PageHeader from '../../components/ui/PageHeader'
import RelativeTime from '../../components/ui/RelativeTime'
import { useIsMobile } from '../../theme/hooks'
import { ui } from '../../theme/tokens'
import { pageParam } from '../../utils/params'
import type { Application, ApplicationEnvVersion } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'
import CreateApplicationModal from './CreateApplicationModal'
import DeleteApplicationModal from './DeleteApplicationModal'
import ProjectGroupDrawer from './ProjectGroupDrawer'

const MAX_VISIBLE_ENV_PILLS = 3
const PROJECT_FILTER_STORAGE_KEY = 'unideploy-app-project-filter'
const LIST_VIEW_STORAGE_KEY = 'unideploy-app-list-view'
type AppListViewMode = 'list' | 'matrix'

function readSavedProjectFilter(): string | undefined {
  try {
    const val = window.localStorage.getItem(PROJECT_FILTER_STORAGE_KEY)
    return val || undefined
  } catch {
    return undefined
  }
}

function saveProjectFilter(val: string | undefined) {
  try {
    if (val) window.localStorage.setItem(PROJECT_FILTER_STORAGE_KEY, val)
    else window.localStorage.removeItem(PROJECT_FILTER_STORAGE_KEY)
  } catch {
    // ignore storage errors
  }
}

function readSavedViewMode(): AppListViewMode {
  try {
    const val = window.localStorage.getItem(LIST_VIEW_STORAGE_KEY)
    if (val === 'matrix' || val === 'list') return val
  } catch {
    // ignore storage errors
  }
  return 'list'
}

interface EnvPillItem {
  environment_id: string
  environment_name: string
  is_production: boolean
  is_host: boolean
  namespaces: string[]
  state: 'ok' | 'err' | 'idle'
  replicasText: string
}

function isHostOnlyApp(record: Application): boolean {
  const locs = record.deployment_locations ?? []
  return locs.length > 0 && locs.every((l) => l.env_type === 'host')
}

function buildEnvItems(record: Application): EnvPillItem[] {
  const locs = record.deployment_locations ?? []
  if (locs.length === 0) return []
  const rtByEnv = new Map<string, NonNullable<Application['runtime_status']>['locations']>()
  for (const rl of record.runtime_status?.locations ?? []) {
    const arr = rtByEnv.get(rl.environment_name) ?? []
    arr.push(rl)
    rtByEnv.set(rl.environment_name, arr)
  }

  const map = new Map<string, {
    environment_id: string
    environment_name: string
    is_production: boolean
    is_host: boolean
    namespaces: string[]
  }>()
  for (const l of locs) {
    const key = l.environment_id || l.environment_name
    const existing = map.get(key)
    if (existing) {
      if (l.namespace && !existing.namespaces.includes(l.namespace)) {
        existing.namespaces.push(l.namespace)
      }
      if (l.is_production) existing.is_production = true
      if (l.env_type === 'host') existing.is_host = true
    } else {
      map.set(key, {
        environment_id: l.environment_id,
        environment_name: l.environment_name,
        is_production: !!l.is_production,
        is_host: l.env_type === 'host',
        namespaces: l.namespace ? [l.namespace] : [],
      })
    }
  }

  return [...map.values()].map((item) => {
    const rts = rtByEnv.get(item.environment_name) ?? []
    if (rts.length === 0) {
      return { ...item, state: 'idle' as const, replicasText: '未部署' }
    }
    // 只有真实副本不足才标红；探测失败（如主机环境或集群暂不可达）按未知灰态处理，不误报红灯
    const hasUnhealthy = rts.some((r) => !r.error && !r.not_found && r.desired_replicas > 0 && r.ready_replicas < r.desired_replicas)
    const hasProbeError = rts.every((r) => !!r.error)
    const allNotFound = rts.every((r) => r.not_found && !r.error)
    const ready = rts.reduce((sum, r) => sum + (r.not_found || r.error ? 0 : r.ready_replicas), 0)
    const desired = rts.reduce((sum, r) => sum + (r.not_found || r.error ? 0 : r.desired_replicas), 0)
    if (hasUnhealthy) {
      return { ...item, state: 'err' as const, replicasText: `${ready}/${desired}` }
    }
    if (hasProbeError) {
      return { ...item, state: 'idle' as const, replicasText: '待检测' }
    }
    if (allNotFound) {
      return { ...item, state: 'idle' as const, replicasText: '未部署' }
    }
    return { ...item, state: 'ok' as const, replicasText: `${ready}/${desired}` }
  })
}

function EnvPopoverContent({
  appId,
  items,
  title,
}: {
  appId: string
  items: EnvPillItem[]
  title: string
}) {
  return (
    <div className="ud-env-pop">
      <div className="ud-env-pop-head">
        <span>{title}</span>
        <span>命名空间 · 实例</span>
      </div>
      {items.map((item) => (
        <Link
          key={item.environment_id || item.environment_name}
          to={`/applications/${appId}${item.environment_id ? `?env=${encodeURIComponent(item.environment_id)}` : ''}`}
          className="ud-env-pop-row"
        >
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontWeight: 500 }}>
            <span className={`ud-env-pill-dot is-${item.state}`} />
            <span>{item.environment_name}</span>
            {item.is_production ? <span className="ud-env-pop-prod">生产</span> : null}
          </span>
          <span className="ud-env-pop-meta">
            {item.namespaces.length > 0 ? item.namespaces.join(', ') : '—'} · {item.replicasText}
          </span>
        </Link>
      ))}
    </div>
  )
}

// 状态 Tab 快捷筛选：计数来自 with_runtime 装配的全量健康统计
const STATUS_TABS = [
  { key: '', label: '全部应用', countKey: 'total' as const, danger: false },
  { key: 'healthy', label: '运行正常', countKey: 'healthy' as const, danger: false },
  { key: 'unhealthy', label: '异常告警', countKey: 'unhealthy' as const, danger: true },
]

export default function ApplicationListPage() {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canDelete = hasPerm(user, permissions, PERM.ApplicationsDelete)
  const canCreate = hasPerm(user, permissions, PERM.ApplicationsCreate)
  const canEdit = hasPerm(user, permissions, PERM.ApplicationsEdit)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const { openPromote, modals: deployActionModals } = useDeploymentActions()

  // 筛选状态 URL 化：q/environment_id/namespace/project_id/status/page/page_size 写入地址栏，刷新/分享可还原
  const [searchParams, setSearchParams] = useSearchParams()
  const [savedProjectId, setSavedProjectId] = useState<string | undefined>(() =>
    searchParams.get('project_id') ?? readSavedProjectFilter(),
  )
  const [viewMode, setViewMode] = useState<AppListViewMode>(readSavedViewMode)
  const [projectDrawerOpen, setProjectDrawerOpen] = useState(false)

  const urlProjectId = searchParams.get('project_id') ?? undefined
  const activeProjectId = urlProjectId ?? savedProjectId

  const params = {
    q: searchParams.get('q') ?? '',
    environment_id: searchParams.get('environment_id') ?? undefined,
    namespace: searchParams.get('namespace') ?? undefined,
    project_id: activeProjectId,
    status: (searchParams.get('status') ?? '') as '' | 'healthy' | 'unhealthy',
    page: pageParam(searchParams, 'page', 1),
    page_size: pageParam(searchParams, 'page_size', 20),
  }
  const setParams = (updater: (p: typeof params) => typeof params) => {
    const next = updater(params)
    setSavedProjectId(next.project_id)
    saveProjectFilter(next.project_id)
    const sp = new URLSearchParams(searchParams)
    const entries: Record<string, string | undefined> = {
      q: next.q || undefined,
      environment_id: next.environment_id,
      namespace: next.namespace,
      project_id: next.project_id,
      status: next.status || undefined,
      page: next.page === 1 ? undefined : String(next.page),
      page_size: next.page_size === 20 ? undefined : String(next.page_size),
    }
    for (const [k, v] of Object.entries(entries)) {
      if (v) sp.set(k, v)
      else sp.delete(k)
    }
    setSearchParams(sp, { replace: true })
  }
  const [searchText, setSearchText] = useState(() => searchParams.get('q') ?? '')
  const [createOpen, setCreateOpen] = useState(false)
  const [deleting, setDeleting] = useState<Application | null>(null)
  const isMobile = useIsMobile()

  // 地址栏外部更新（如从漂移治理抽屉带 ?q= 跳转）时同步搜索输入框
  useEffect(() => {
    setSearchText(params.q)
  }, [params.q])

  // 搜索输入 300ms 防抖：输入即过滤，同时保留回车立即搜索能力
  useEffect(() => {
    const trimmed = searchText.trim()
    if (trimmed === params.q) return
    const timer = window.setTimeout(() => {
      setParams((p) => ({ ...p, q: trimmed, page: 1 }))
    }, 300)
    return () => window.clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchText])

  const { data, isFetching, error: listError, refetch } = useQuery({
    // queryKey 展开为原始值，避免 params 每次渲染生成新对象导致无谓 refetch
    queryKey: [
      'applications',
      params.q,
      params.environment_id,
      params.namespace,
      params.project_id,
      params.status,
      params.page,
      params.page_size,
      viewMode,
    ],
    queryFn: () =>
      listApplications({
        q: params.q || undefined,
        environment_id: params.environment_id,
        namespace: params.namespace,
        ...(params.project_id ? { project_id: params.project_id } : {}),
        status: params.status || undefined,
        page: params.page,
        page_size: params.page_size,
        with_runtime: true,
        ...(viewMode === 'matrix' ? { with_matrix: true } : {}),
      }),
    placeholderData: keepPreviousData,
  })
  const projectGroupsQuery = useQuery({
    queryKey: ['project-groups'],
    queryFn: listProjectGroups,
    staleTime: 60_000,
    retry: false,
  })
  const matrixEnvsQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    enabled: viewMode === 'matrix',
    staleTime: 60_000,
    retry: false,
  })
  // 部署位置选项：同一应用可部署在多个环境/命名空间，选项按位置维度去重；
  // 选定环境后命名空间选项只取该环境的部署位置（环境→命名空间级联）
  const { data: locationOptions } = useQuery({
    queryKey: ['application-deployment-locations', params.environment_id],
    queryFn: () => listDeploymentLocationOptions(params.environment_id),
    staleTime: 60_000,
  })

  const counts = data?.status_counts
  const filtered = !!(params.status || params.q || params.environment_id || params.namespace || params.project_id)
  const resetAllFilters = () => {
    setSearchText('')
    setParams((p) => ({
      ...p,
      q: '',
      environment_id: undefined,
      namespace: undefined,
      project_id: undefined,
      status: '',
      page: 1,
    }))
  }

  const matrixEnvs = useMemo(() => {
    const map = new Map<string, { id: string; name: string; is_production: boolean; sort_order: number }>()
    for (const env of matrixEnvsQuery.data ?? []) {
      map.set(env.id, {
        id: env.id,
        name: env.name,
        is_production: env.is_production,
        sort_order: env.sort_order ?? 0,
      })
    }
    for (const app of data?.items ?? []) {
      for (const ev of app.env_versions ?? []) {
        if (!map.has(ev.environment_id)) {
          map.set(ev.environment_id, {
            id: ev.environment_id,
            name: ev.environment_name,
            is_production: ev.is_production,
            sort_order: ev.sort_order ?? 0,
          })
        }
      }
    }
    return [...map.values()].sort((a, b) => {
      if (a.sort_order !== b.sort_order) return a.sort_order - b.sort_order
      return a.name.localeCompare(b.name)
    })
  }, [matrixEnvsQuery.data, data?.items])

  const buildQuickPromoteRecord = (app: Application, ev: ApplicationEnvVersion): DeploymentRecord => ({
    id: ev.deployment_id ?? '',
    application_id: app.id,
    environment_id: ev.environment_id,
    image_tag: ev.image_tag ?? '',
    image_digest: ev.image_digest,
    status: 'success',
    description: '',
    operator: '',
    started_at: ev.deployed_at ?? null,
    finished_at: ev.deployed_at ?? null,
    duration_seconds: null,
    argocd_application_name: '',
    namespace: ev.namespace ?? '',
    rollback_from: null,
    created_at: ev.deployed_at ?? app.updated_at,
    updated_at: ev.deployed_at ?? app.updated_at,
    application: { id: app.id, name: app.name },
    environment: { id: ev.environment_id, name: ev.environment_name },
  })

  const columns: ColumnsType<Application> = [
    {
      title: '应用',
      dataIndex: 'name',
      width: 224,
      minWidth: 210,
      render: (_, record) => {
        const repo = record.git_repo?.trim()
        const st = record.runtime_status?.status ?? 'unknown'
        const hostOnly = isHostOnlyApp(record)
        const initial = (record.name.trim()[0] ?? 'A').toUpperCase()
        const statusLabel = st === 'healthy' ? '健康' : st === 'unhealthy' ? '异常' : '未知'
        const runtimeTip =
          record.runtime_status?.locations?.map((l) => {
            const state = l.error
              ? `读取失败：${l.error}`
              : l.not_found
                ? '未部署'
                : `${l.ready_replicas}/${l.desired_replicas}`
            return `${l.environment_name} / ${l.namespace}：${state}`
          }) ?? []
        return (
          <div className="ud-applist-cell">
            <Tooltip title={runtimeTip.length > 0 ? runtimeTip.map((t) => <div key={t}>{t}</div>) : `运行状态：${statusLabel}`}>
              <div
                className={`ud-applist-avatar is-${st}${hostOnly && st === 'unknown' ? ' is-host' : ''}`}
                role="img"
                aria-label={`运行状态：${statusLabel}`}
              >
                <span>{initial}</span>
              </div>
            </Tooltip>
            <Tooltip title={repo ? `${record.name} · ${repo}` : record.name}>
              <Link to={`/applications/${record.id}`} className="ud-applist-name">
                {record.name}
              </Link>
            </Tooltip>
            {record.project_name && (
              <Tag style={{ marginInlineEnd: 0, fontSize: 12, lineHeight: '18px', paddingInline: 5 }}>
                {record.project_name}
              </Tag>
            )}
            {(record.deployment_locations?.length ?? 0) > 0 && (
              <span className={`ud-applist-kind${hostOnly ? ' is-host' : ''}`}>
                {hostOnly ? '主机' : 'K8s'}
              </span>
            )}
          </div>
        )
      },
    },
    {
      title: '部署环境',
      dataIndex: 'deployment_locations',
      width: 176,
      responsive: ['md'],
      render: (_, record) => {
        const envItems = buildEnvItems(record)
        if (envItems.length === 0) {
          return <span className="ud-applist-muted">未部署</span>
        }
        const shown = envItems.slice(0, MAX_VISIBLE_ENV_PILLS)
        const hiddenCount = envItems.length - shown.length
        return (
          <div className="ud-env-pills">
            {shown.map((item) => (
              <Popover
                key={item.environment_id || item.environment_name}
                placement="topLeft"
                trigger="hover"
                content={<EnvPopoverContent appId={record.id} items={[item]} title="点击直达该环境" />}
              >
                <Link
                  to={`/applications/${record.id}${item.environment_id ? `?env=${encodeURIComponent(item.environment_id)}` : ''}`}
                  className={`ud-env-pill${item.is_production ? ' is-prod' : ''}${item.is_host ? ' is-host' : ''}${item.state === 'err' ? ' is-err' : ''}`}
                  data-production={item.is_production ? 'true' : undefined}
                >
                  <span className={`ud-env-pill-dot is-${item.state}`} aria-hidden="true" />
                  <span>{item.environment_name}</span>
                </Link>
              </Popover>
            ))}
            {hiddenCount > 0 && (
              <Popover
                placement="topLeft"
                trigger="hover"
                content={
                  <EnvPopoverContent
                    appId={record.id}
                    items={envItems}
                    title={`全部 ${envItems.length} 个环境`}
                  />
                }
              >
                <button
                  type="button"
                  className="ud-env-pill-more"
                  aria-label={`查看全部 ${envItems.length} 个环境`}
                >
                  +{hiddenCount}
                </button>
              </Popover>
            )}
          </div>
        )
      },
    },
    {
      title: '命名空间',
      key: 'namespaces',
      width: 104,
      responsive: ['xl'],
      render: (_, record) => {
        if (isHostOnlyApp(record)) {
          return <span className="ud-applist-muted">—</span>
        }
        const namespaces = [
          ...new Set((record.deployment_locations ?? []).map((l) => l.namespace).filter(Boolean)),
        ]
        if (namespaces.length === 0) {
          return <span className="ud-applist-muted">—</span>
        }
        const extra = namespaces.length - 1
        return (
          <Tooltip title={namespaces.join(' / ')}>
            <span className="ud-applist-ns">
              <span className="ud-applist-ns-text">{namespaces[0]}</span>
              {extra > 0 ? <span className="ud-applist-ns-more">+{extra}</span> : null}
            </span>
          </Tooltip>
        )
      },
    },
    {
      title: '当前版本',
      key: 'latest_version',
      width: 150,
      responsive: ['md'],
      render: (_, record) => {
        const ld = record.latest_deployment
        if (!ld?.image_tag) {
          return <span className="ud-applist-muted">暂未发布</span>
        }
        const tipParts = [
          `版本：${ld.image_tag}`,
          ld.environment_name ? `目标环境：${ld.environment_name}` : '',
          ld.deployed_by ? `发布人：${ld.deployed_by}` : '',
        ].filter(Boolean)
        const targetHref =
          ld.source === 'pipeline'
            ? `/pipelines/dag-runs/${ld.id}`
            : `/deployments/${ld.id}`
        return (
          <Tooltip title={tipParts.join(' · ')}>
            <Link to={targetHref} className="ud-applist-ver">
              <TagOutlined className="ud-applist-ver-icon" />
              <span className="ud-applist-ver-text">{ld.image_tag}</span>
            </Link>
          </Tooltip>
        )
      },
    },
    {
      title: '运行状态',
      key: 'runtime_summary',
      width: 108,
      responsive: ['md'],
      render: (_, record) => {
        const rs = record.runtime_status
        const locs = record.deployment_locations ?? []
        if (rs?.status === 'unhealthy') {
          return (
            <span className="ud-applist-status is-err">
              <span className="ud-applist-status-dot" />
              <span>异常 {rs.ready_replicas}/{rs.desired_replicas}</span>
            </span>
          )
        }
        if (rs?.status === 'healthy') {
          return (
            <span className="ud-applist-status is-ok">
              <span className="ud-applist-status-dot" />
              <span>{rs.desired_replicas > 0 ? `正常 ${rs.ready_replicas}/${rs.desired_replicas}` : '运行正常'}</span>
            </span>
          )
        }
        if (locs.length === 0 || (rs?.locations && rs.locations.every((l) => l.not_found && !l.error))) {
          return (
            <span className="ud-applist-status is-idle">
              <span className="ud-applist-status-dot" />
              <span>未部署</span>
            </span>
          )
        }
        return (
          <span className="ud-applist-status is-idle">
            <span className="ud-applist-status-dot" />
            <span>待同步</span>
          </span>
        )
      },
    },
    {
      title: '最近发布',
      key: 'latest_deployed_at',
      width: 114,
      responsive: ['xl'],
      render: (_, record) => {
        const ld = record.latest_deployment
        if (!ld?.deployed_at) {
          return <span className="ud-applist-muted">—</span>
        }
        const meta = [ld.environment_name, ld.deployed_by].filter(Boolean).join(' · ')
        return (
          <div className="ud-applist-release">
            <span className="ud-applist-updated">
              <RelativeTime value={ld.deployed_at} />
            </span>
            {meta ? <span className="ud-applist-release-meta">{meta}</span> : null}
          </div>
        )
      },
    },
    {
      title: '创建人',
      dataIndex: 'created_by',
      width: 96,
      responsive: ['xxl'],
      render: (v: string) => <span style={{ color: ui.textSecondary }}>{v || '-'}</span>,
    },
    {
      title: '操作',
      key: 'action',
      width: canDelete ? 104 : 74,
      align: 'right' as const,
      fixed: isMobile ? undefined : ('right' as const),
      render: (_: unknown, record: Application) => (
        <Space size={4}>
          <Link to={`/applications/${record.id}`}>
            <Button type="text" size="small" className="ud-applist-enter-btn" icon={<RightOutlined />} iconPosition="end">
              详情
            </Button>
          </Link>
          {canDelete && (
            <Dropdown
              trigger={['click']}
              menu={{
                items: [
                  {
                    key: 'delete',
                    danger: true,
                    icon: <DeleteOutlined />,
                    label: '删除应用',
                  },
                ],
                onClick: () => setDeleting(record),
              }}
            >
              <Button type="text" size="small" className="ud-applist-more-btn" icon={<MoreOutlined />} aria-label="更多操作" />
            </Dropdown>
          )}
        </Space>
      ),
    },
  ]

  const matrixColumns: ColumnsType<Application> = [
    {
      title: '应用',
      dataIndex: 'name',
      width: 220,
      fixed: isMobile ? undefined : 'left',
      render: (_, record) => (
        <div className="ud-applist-cell">
          <Link to={`/applications/${record.id}`} className="ud-applist-name">
            {record.name}
          </Link>
          {record.project_name && (
            <Tag style={{ marginInlineEnd: 0, fontSize: 12, lineHeight: '18px', paddingInline: 5 }}>
              {record.project_name}
            </Tag>
          )}
        </div>
      ),
    },
    ...matrixEnvs.map((env) => ({
      title: (
        <Space size={4}>
          <span>{env.name}</span>
          {env.is_production && (
            <Tag color="red" style={{ marginInlineEnd: 0, fontSize: 12, lineHeight: '18px', paddingInline: 6 }}>
              生产
            </Tag>
          )}
        </Space>
      ),
      key: `matrix-env-${env.id}`,
      width: 196,
      render: (_: unknown, record: Application) => {
        const ev = (record.env_versions ?? []).find((v) => v.environment_id === env.id)
        if (!ev) {
          return <span className="ud-applist-muted">—</span>
        }
        const sleeping = Boolean(ev.is_sleeping || ev.health_status === 'sleeping')
        const dotColor = sleeping
          ? ui.neutral
          : ev.health_status === 'healthy'
            ? ui.successText
            : ev.health_status === 'unhealthy'
              ? ui.errorText
              : ui.textTertiary
        const statusText = sleeping
          ? '已休眠 0/0'
          : ev.health_status === 'healthy'
            ? ev.desired_replicas != null && ev.ready_replicas != null
              ? `健康 ${ev.ready_replicas}/${ev.desired_replicas}`
              : '健康'
            : ev.health_status === 'unhealthy'
              ? ev.desired_replicas != null && ev.ready_replicas != null
                ? `异常 ${ev.ready_replicas}/${ev.desired_replicas}`
                : '异常'
              : '未知'
        const isBrownfieldRunning =
          !ev.image_tag &&
          !sleeping &&
          (ev.health_status === 'healthy' ||
            ev.health_status === 'unhealthy' ||
            (ev.desired_replicas ?? 0) > 0 ||
            (ev.ready_replicas ?? 0) > 0)
        const versionLabel = ev.image_tag || (isBrownfieldRunning ? '存量运行中' : '未发布')
        const canQuickPromote = Boolean(
          canDeploy && ev.deployment_id && ev.deployment_status === 'success' && ev.env_type !== 'host',
        )
        return (
          <Popover
            trigger="hover"
            placement="topLeft"
            content={
              <Space direction="vertical" size={8} style={{ minWidth: 180 }}>
                <div>
                  <Typography.Text strong>{record.name}</Typography.Text>
                  <Typography.Text type="secondary"> @ {env.name}</Typography.Text>
                  <div style={{ fontSize: 12, color: ui.textSecondary, marginTop: 2 }}>
                    {ev.namespace ? `ns: ${ev.namespace} · ` : ''}
                    {statusText}
                  </div>
                </div>
                <Space size={6} wrap>
                  <Link to={`/applications/${record.id}?env=${encodeURIComponent(env.id)}`}>
                    <Button size="small">环境详情</Button>
                  </Link>
                  {canDeploy && (
                    <Link to={`/applications/${record.id}?env=${encodeURIComponent(env.id)}&deploy=1`}>
                      <Button size="small" type="primary" ghost icon={<RocketOutlined />}>
                        发布
                      </Button>
                    </Link>
                  )}
                  {canQuickPromote && (
                    <Button
                      size="small"
                      icon={<SendOutlined />}
                      onClick={() => openPromote(buildQuickPromoteRecord(record, ev))}
                    >
                      晋升
                    </Button>
                  )}
                </Space>
              </Space>
            }
          >
            <Link
              to={`/applications/${record.id}?env=${encodeURIComponent(env.id)}`}
              data-testid={`matrix-cell-${record.id}-${env.id}`}
              style={{
                display: 'flex',
                flexDirection: 'column',
                gap: 3,
                padding: '4px 6px',
                borderRadius: 6,
                textDecoration: 'none',
                color: 'inherit',
              }}
            >
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
                <span
                  aria-label={`状态：${statusText}`}
                  style={{
                    width: 8,
                    height: 8,
                    borderRadius: '50%',
                    background: dotColor,
                    flexShrink: 0,
                  }}
                />
                {isBrownfieldRunning ? (
                  <Tooltip title="尚未通过平台发版，当前展示集群实时运行态">
                    <span
                      style={{
                        fontSize: 12.5,
                        fontWeight: 500,
                        color: ui.textSecondary,
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        whiteSpace: 'nowrap',
                      }}
                    >
                      {versionLabel}
                    </span>
                  </Tooltip>
                ) : (
                  <span
                    className="ud-mono"
                    style={{
                      fontSize: 12.5,
                      fontWeight: 500,
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {versionLabel}
                  </span>
                )}
              </span>
              {sleeping ? (
                <Tag style={{ marginInlineEnd: 0, fontSize: 12, lineHeight: '18px', width: 'fit-content' }}>
                  已休眠 0/0
                </Tag>
              ) : (
                <span style={{ fontSize: 12, color: ui.textTertiary, fontVariantNumeric: 'tabular-nums' }}>{statusText}</span>
              )}
            </Link>
          </Popover>
        )
      },
    })),
  ]

  const pagination: TablePaginationConfig = {
    current: params.page,
    pageSize: params.page_size,
    total: data?.total ?? 0,
    showSizeChanger: true,
    showTotal: (total) => `共 ${total} 个应用`,
    onChange: (page, pageSize) => setParams((p) => ({ ...p, page, page_size: pageSize })),
  }

  return (
    <div>
      <PageHeader
        title="应用管理"
        subtitle="应用清单、部署环境与实时运行状态"
        extra={
          <Space>
            {canCreate || canEdit ? (
              <Button icon={<FolderOutlined />} onClick={() => setProjectDrawerOpen(true)}>
                管理项目组
              </Button>
            ) : null}
            {canCreate ? (
              <PrimaryButton icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
                新建应用
              </PrimaryButton>
            ) : null}
          </Space>
        }
      />
      {listError && (
        <Alert
          type="error"
          showIcon
          data-testid="applications-error"
          style={{ marginBottom: 12 }}
          message={`应用列表加载失败：${extractErrorMessage(listError)}`}
          action={(
            <Button size="small" loading={isFetching} onClick={() => void refetch()}>
              重新加载
            </Button>
          )}
        />
      )}
      <GlassCard styles={{ body: { padding: 0 } }} className="ud-applist-card">
        <div className="ud-applist-toolbar">
          <div className="ud-applist-toolbar-top">
            <div className="ud-applist-seg" role="group" aria-label="按状态筛选">
              {STATUS_TABS.map((tab) => {
                const active = params.status === tab.key
                const count = counts?.[tab.countKey]
                const hasAlert = tab.danger && (count ?? 0) > 0
                return (
                  <button
                    key={tab.key}
                    type="button"
                    aria-pressed={active}
                    className={`ud-applist-seg-btn${active ? ' is-active' : ''}${hasAlert ? ' is-alert' : ''}`}
                    onClick={() =>
                      setParams((p) => ({ ...p, status: tab.key as typeof p.status, page: 1 }))
                    }
                  >
                    {tab.label}
                    {count !== undefined ? ` (${count})` : ''}
                  </button>
                )
              })}
            </div>
            <div className="ud-applist-toolbar-right">
              <Segmented
                aria-label="应用列表视图切换"
                value={viewMode}
                onChange={(v) => {
                  const next = v as AppListViewMode
                  setViewMode(next)
                  try {
                    window.localStorage.setItem(LIST_VIEW_STORAGE_KEY, next)
                  } catch {
                    // ignore storage errors
                  }
                }}
                options={[
                  { label: '标准列表', value: 'list', icon: <UnorderedListOutlined /> },
                  { label: '多环境矩阵', value: 'matrix', icon: <AppstoreOutlined /> },
                ]}
              />
              <Button icon={<ReloadOutlined />} aria-label="刷新应用列表" onClick={() => refetch()}>
                刷新
              </Button>
            </div>
          </div>
          <div className="ud-applist-filters">
            <Input.Search
              aria-label="搜索应用"
              placeholder="搜索应用名称 / 仓库..."
              allowClear
              style={{ width: 224, flex: '1 1 200px', maxWidth: 280 }}
              value={searchText}
              onChange={(e) => {
                setSearchText(e.target.value)
                // allowClear 点 × 只触发 onChange：输入框清空时同步重置过滤条件
                if (!e.target.value) setParams((p) => ({ ...p, q: '', page: 1 }))
              }}
              onSearch={(q) => setParams((p) => ({ ...p, q, page: 1 }))}
            />
            <Select
              aria-label="按项目组筛选"
              placeholder="全部项目组"
              allowClear
              showSearch
              optionFilterProp="label"
              style={{ width: 152 }}
              value={params.project_id || undefined}
              onChange={(v) => setParams((p) => ({ ...p, project_id: v || undefined, page: 1 }))}
              options={[
                { label: '全部应用', value: '' },
                { label: '未分组', value: 'unassigned' },
                ...(projectGroupsQuery.data ?? []).map((g) => ({
                  label: g.name,
                  value: g.id,
                })),
              ]}
            />
            <Select
              aria-label="按环境筛选"
              placeholder="全部环境"
              allowClear
              showSearch
              optionFilterProp="label"
              style={{ width: 144 }}
              value={params.environment_id || undefined}
              onChange={(v) =>
                // 切环境后旧命名空间可能不属于新环境，命名空间选项已按环境级联，筛选值一并重置
                setParams((p) => ({ ...p, environment_id: v || undefined, namespace: undefined, page: 1 }))
              }
              options={(locationOptions?.environments ?? []).map((e) => ({ label: e.name, value: e.id }))}
            />
            <Select
              aria-label="按命名空间筛选"
              placeholder="全部命名空间"
              allowClear
              showSearch
              style={{ width: 152 }}
              value={params.namespace || undefined}
              onChange={(v) => setParams((p) => ({ ...p, namespace: v, page: 1 }))}
              options={(locationOptions?.namespaces ?? []).map((n) => ({ label: n, value: n }))}
            />
            {filtered && (
              <Button type="link" size="small" onClick={resetAllFilters} style={{ paddingInline: 6 }}>
                重置筛选
              </Button>
            )}
          </div>
        </div>
        <Table<Application>
          rowKey="id"
          tableLayout="fixed"
          columns={viewMode === 'matrix' ? matrixColumns : columns}
          dataSource={data?.items ?? []}
          loading={isFetching && !!data}
          pagination={pagination}
          scroll={
            viewMode === 'matrix'
              ? { x: Math.max(820, 220 + matrixEnvs.length * 196) }
              : isMobile
                ? { x: 'max-content' }
                : { x: 1020 }
          }
          rowClassName={(record) =>
            record.runtime_status?.status === 'unhealthy' ? 'ud-row-bad' : ''
          }
          locale={{
            emptyText:
              isFetching && !data ? (
                // 首次加载展示对齐表格密度的骨架屏，不闪现「还没有应用」空态
                <div style={{ padding: '20px 24px', textAlign: 'left' }}>
                  <Skeleton active paragraph={{ rows: 5 }} title={false} />
                </div>
              ) : listError ? (
                // 接口失败不能落成「还没有应用」空态，否则用户会误以为数据被清空
                <EmptyState description="应用列表暂时无法加载，请点击上方重新加载" />
              ) : !filtered && !isAdminUser(user) ? (
                <div style={{ padding: '24px 16px', maxWidth: 520, margin: '0 auto', textAlign: 'left' }}>
                  <Alert
                    type="info"
                    showIcon
                    data-testid="member-isolation-empty"
                    message="当前账号暂无可见应用"
                    description="平台已启用应用成员权限隔离，列表仅展示您参与的应用。如需访问团队已有应用，请联系管理员或对应应用负责人（owner）将您添加为成员；您也可以直接新建属于自己的应用。"
                    action={
                      canCreate ? (
                        <Button type="primary" size="small" onClick={() => setCreateOpen(true)}>
                          新建应用
                        </Button>
                      ) : undefined
                    }
                  />
                </div>
              ) : (
                <EmptyState
                  description={filtered ? '没有符合条件的应用' : '还没有应用，从新建第一个应用开始'}
                  action={
                    filtered || !canCreate
                      ? undefined
                      : { label: '新建应用', onClick: () => setCreateOpen(true) }
                  }
                />
              ),
          }}
        />
      </GlassCard>
      <CreateApplicationModal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        onSuccess={async () => {
          // 关闭动作交给向导的「去应用列表」；这里只刷新列表，保留创建结果页
          await invalidateApplications(queryClient)
        }}
      />
      <DeleteApplicationModal
        deleting={deleting}
        canDelete={canDelete}
        onClose={() => setDeleting(null)}
      />
      <ProjectGroupDrawer
        open={projectDrawerOpen}
        onClose={() => setProjectDrawerOpen(false)}
        onChanged={() => {
          void projectGroupsQuery.refetch()
          void refetch()
        }}
      />
      {deployActionModals}
    </div>
  )
}
