import { useEffect, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ApiOutlined,
  AuditOutlined,
  CheckCircleOutlined,
  CloseCircleOutlined,
  CopyOutlined,
  DeleteOutlined,
  EditOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import { Alert, Button, Modal, Popconfirm, Segmented, Select, Space, Table, Tag, Tooltip, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { deleteEnvironment, listEnvironments, testEnvironmentConnection } from '../api/environments'
import { invalidateEnvironments } from '../api/queryKeys'
import { extractErrorMessage } from '../api/client'
import { getDashboardEnvironments } from '../api/dashboard'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import DisabledWithReason from '../components/DisabledWithReason'
import EmptyState from '../components/EmptyState'
import { CreateEnvironmentModal, EditEnvironmentModal } from './environmentForms'
import DeployHostSettingsPage from './settings/DeployHostSettings'
import PrimaryButton from '../components/ui/PrimaryButton'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import RelativeTime from '../components/ui/RelativeTime'
import StatusPill from '../components/ui/StatusPill'
import { envRateTone } from './dashboard/utils'
import type { ConnectionTestResult, Environment } from '../types/environment'

type ConnState = { status: 'ok' | 'failed'; result: ConnectionTestResult }

/** 环境地址只展示主机名，完整值在复制/Tooltip 中保留，避免长串截断无法辨识 */function hostOf(value?: string) {
  if (!value) return '-'
  try {
    return new URL(value).host
  } catch {
    return value.replace(/^https?:\/\//, '').split('/')[0]
  }
}

/** 删除阻断原因：存在关联应用、接管绑定或在途部署时禁止删除环境 */
function deleteBlockReason(env: Environment): string | null {
  const c = env.counts
  if (!c) return null
  if (c.applications > 0 || c.registered_takeovers > 0) {
    const parts: string[] = []
    if (c.applications > 0) parts.push(`${c.applications} 个关联应用`)
    if (c.registered_takeovers > 0) parts.push(`${c.registered_takeovers} 个接管绑定`)
    if (c.active_deployments > 0) parts.push(`${c.active_deployments} 条在途部署`)
    return `该环境存在 ${parts.join('、')}，请先删除或迁移关联应用后再删除环境`
  }
  if (c.active_deployments > 0) {
    return `该环境存在 ${c.active_deployments} 条在途部署，请先取消或等待完成后再删除环境`
  }
  return null
}

/** 删除确认描述：无关联应用时允许软删除并提示保留历史部署记录 */
function deleteDescription(env: Environment): string {
  const c = env.counts
  if (c && c.deployments > 0) {
    return `软删除，历史 ${c.deployments} 条部署记录将保留`
  }
  return '软删除，历史部署记录将保留'
}

export default function EnvironmentsPage() {
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()
  const user = useAuthStore((s) => s.user)
  const storedPermissions = useAuthStore((s) => s.permissions)
  const [activeFilter, setActiveFilter] = useState<boolean | undefined>(undefined)
  const [createOpen, setCreateOpen] = useState(false)
  const [editingEnv, setEditingEnv] = useState<Environment | null>(null)
  const [connStates, setConnStates] = useState<Record<string, ConnState>>({})
  const [testingId, setTestingId] = useState<string | null>(null)
  const [highlightId, setHighlightId] = useState<string | null>(null)
  const canManage = hasPerm(user, storedPermissions, PERM.EnvironmentsManage)
  const canManageHosts = hasPerm(user, storedPermissions, PERM.SettingsManage)
  const activeSection = canManageHosts && searchParams.get('tab') === 'hosts' ? 'hosts' : 'envs'
  const setActiveSection = (next: 'envs' | 'hosts') => {
    setSearchParams(
      (prev) => {
        const sp = new URLSearchParams(prev)
        if (next === 'hosts') sp.set('tab', 'hosts')
        else sp.delete('tab')
        return sp
      },
      { replace: true },
    )
  }

  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['environments', activeFilter],
    queryFn: () =>
      listEnvironments(activeFilter === undefined ? undefined : { is_active: activeFilter }),
  })

  useEffect(() => {
    const param = searchParams.get('highlight')
    if (!param) return
    setHighlightId(param)
    const next = new URLSearchParams(searchParams)
    next.delete('highlight')
    setSearchParams(next, { replace: true })
  }, [searchParams, setSearchParams])

  useEffect(() => {
    if (!highlightId || !data?.some((e) => e.id === highlightId)) return
    const escaped =
      typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
        ? CSS.escape(highlightId)
        : highlightId.replace(/"/g, '\\"')
    const row = document.querySelector<HTMLElement>(`tr[data-row-key="${escaped}"]`)
    row?.scrollIntoView?.({ behavior: 'smooth', block: 'center' })
    const timer = window.setTimeout(() => setHighlightId(null), 4000)
    return () => window.clearTimeout(timer)
  }, [highlightId, data])

  // 连通状态主动检测：复用仪表盘环境健康的 cluster_status（后端探活结果），
  // 120s 轮询兜底；手动「测试连通」的细粒度结果优先展示
  const healthQuery = useQuery({
    queryKey: ['dashboard-environments'],
    queryFn: getDashboardEnvironments,
    staleTime: 60_000,
    refetchInterval: 120_000,
    refetchIntervalInBackground: false,
  })
  const healthByName = useMemo(
    () => new Map((healthQuery.data ?? []).map((h) => [h.environment, h])),
    [healthQuery.data],
  )

  const envSummary = useMemo(() => {
    const list = data ?? []
    const hostCount = list.filter((e) => e.env_type === 'host').length
    const k8sCount = list.length - hostCount
    const healthyCount = list.filter((e) => {
      const conn = connStates[e.id]
      if (conn) return conn.status === 'ok'
      return healthByName.get(e.name)?.cluster_status === 'healthy'
    }).length
    const totalPods = (healthQuery.data ?? []).reduce((sum, h) => sum + (h.total_pods ?? 0), 0)
    const gatedCount = list.filter((e) => e.require_approval || e.rollback_require_approval).length
    const prodEnvs = list.filter((e) => e.is_production)
    const prodGated = prodEnvs.filter((e) => e.require_approval).length
    return {
      total: list.length,
      k8sCount,
      hostCount,
      healthyCount,
      totalPods,
      hasPodMetrics: !!healthQuery.data,
      gatedCount,
      prodCount: prodEnvs.length,
      prodGated,
    }
  }, [data, connStates, healthByName, healthQuery.data])

  const deleteMutation = useMutation({
    mutationFn: deleteEnvironment,
    onSuccess: async () => {
      message.success('环境已删除（软删除，历史数据保留）')
      await invalidateEnvironments(queryClient)
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const handleTest = async (env: Environment) => {
    setTestingId(env.id)
    try {
      const result = await testEnvironmentConnection(env.id)
      const isHostEnv = env.env_type === 'host'
      const isOK = isHostEnv ? !!result.hosts?.ok : result.k8s.ok && result.argocd.ok
      setConnStates((prev) => ({
        ...prev,
        [env.id]: { status: isOK ? 'ok' : 'failed', result },
      }))
      void queryClient.invalidateQueries({ queryKey: ['environments'] })
      // 失败信息（如 kubeconfig 报错）是长英文串，Tag 不换行会撑破弹窗，改块级红字
      const errMsg = (msg: string) => (
        <div
          style={{ display: 'inline', color: 'var(--ud-error)', wordBreak: 'break-word' }}
          role="alert"
        >
          <CloseCircleOutlined style={{ marginRight: 6 }} />
          {msg}
        </div>
      )
      Modal.info({
        title: `连通性测试 - ${env.name}`,
        width: 'min(520px, 92vw)',
        content: isHostEnv ? (
          <div style={{ lineHeight: 2 }}>
            <div>
              部署主机池：
              {result.hosts?.ok ? (
                <Tag icon={<CheckCircleOutlined />} color="success">
                  {result.hosts.message}
                </Tag>
              ) : (
                errMsg(result.hosts?.message ?? '主机池不可达')
              )}
            </div>
          </div>
        ) : (
          <div style={{ lineHeight: 2 }}>
            <div>
              K8s 集群：
              {result.k8s.ok ? (
                <Tag icon={<CheckCircleOutlined />} color="success">
                  正常（{result.k8s.version}）
                </Tag>
              ) : (
                errMsg(result.k8s.message)
              )}
            </div>
            <div>
              ArgoCD：
              {result.argocd.ok ? (
                <Tag icon={<CheckCircleOutlined />} color="success">
                  正常（{result.argocd.version}）
                </Tag>
              ) : (
                errMsg(result.argocd.message)
              )}
            </div>
          </div>
        ),
      })
    } catch (error) {
      message.error(extractErrorMessage(error))
    } finally {
      setTestingId(null)
    }
  }

  const copyHost = async (value: string) => {
    try {
      await navigator.clipboard.writeText(hostOf(value))
      message.success('已复制环境地址')
    } catch {
      message.error('复制失败，请手动选择地址')
    }
  }

  const columns: ColumnsType<Environment> = [
    {
      title: '环境',
      dataIndex: 'name',
      width: 170,
      render: (name: string, record) => (
        <div>
          <Space size={4} wrap>
            <Tag color="geekblue">{name}</Tag>
            {record.env_type === 'host' ? <Tag color="purple">Docker 主机</Tag> : null}
            {record.is_frozen ? (
              <Tooltip title={record.freeze_reason || '环境变更封网中'}>
                <Tag color="warning">已封网</Tag>
              </Tooltip>
            ) : null}
            {!record.is_active && <Tag>停用</Tag>}
            {record.counts?.active_deployments ? (
              <StatusPill tone="warning">{record.counts.active_deployments} 在途</StatusPill>
            ) : null}
          </Space>
          {record.env_type === 'host' ? (
            <div style={{ fontSize: 12, color: 'var(--ud-text-secondary)', marginTop: 4 }}>
              {record.host_tags?.length ? `标签：${record.host_tags.join(', ')}` : '全部主机池'}
            </div>
          ) : record.k8s_cluster_url ? (
            <div className="ud-env-host">
              <span className="ud-mono" title={record.k8s_cluster_url}>
                {hostOf(record.k8s_cluster_url)}
              </span>
              <Tooltip title="复制地址">
                <Button
                  size="small"
                  type="text"
                  icon={<CopyOutlined />}
                  aria-label="复制集群地址"
                  onClick={() => void copyHost(record.k8s_cluster_url!)}
                />
              </Tooltip>
            </div>
          ) : null}
        </div>
      ),
    },
    {
      title: '类型',
      dataIndex: 'is_production',
      width: 78,
      render: (isProduction: boolean) =>
        isProduction ? <Tag color="red">生产</Tag> : <Tag>非生产</Tag>,
    },
    {
      title: '连接',
      key: 'conn',
      width: 92,
      render: (_, record) => {
        const conn = connStates[record.id]
        if (conn) {
          if (conn.status === 'ok') return <StatusPill tone="success">正常</StatusPill>
          const failTip =
            record.env_type === 'host'
              ? conn.result.hosts?.message || '主机池连接异常'
              : [conn.result.k8s.message, conn.result.argocd.message].filter(Boolean).join(' / ')
          return (
            <Tooltip title={failTip}>
              <StatusPill tone="error">异常</StatusPill>
            </Tooltip>
          )
        }
        const health = healthByName.get(record.name)
        if (health?.cluster_status === 'healthy')
          return <StatusPill tone="success">正常</StatusPill>
        if (health?.cluster_status === 'unhealthy')
          return <StatusPill tone="error">异常</StatusPill>
        return <StatusPill tone="neutral">未测试</StatusPill>
      },
    },
    {
      title: '实例 / 24h 成功率',
      key: 'runtime_rate',
      width: 176,
      responsive: ['lg'],
      render: (_, record) => {
        if (record.env_type === 'host') {
          return (
            <span style={{ fontSize: 12, color: 'var(--ud-text-tertiary)' }}>
              SSH 容器池
            </span>
          )
        }
        const h = healthByName.get(record.name)
        if (!h) {
          return <span style={{ color: 'var(--ud-text-tertiary)' }}>—</span>
        }
        const rawRate = h.deployment_success_rate
        const pct =
          rawRate != null ? Math.round(Math.min(100, Math.max(0, rawRate))) : null
        const tone = pct != null ? envRateTone(pct) : 'ok'
        const filled = pct != null ? Math.round(pct / 10) : 0
        return (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
            <span className="ud-envmat-num">
              {h.total_pods ?? 0} <small>Pods</small>
            </span>
            {pct != null ? (
              <div className="ud-envmat-rate">
                <Tooltip title={`近 24h 部署成功率 ${pct}%`}>
                  <div className="ud-envmat-rate-inline">
                    <span className="ud-envmat-segs" aria-hidden="true">
                      {Array.from({ length: 10 }, (_, idx) => (
                        <i
                          key={idx}
                          className={`ud-envmat-seg${idx < filled ? ` is-on is-${tone}` : ''}`}
                        />
                      ))}
                    </span>
                    <em className={`is-${tone}`}>{pct}%</em>
                  </div>
                </Tooltip>
              </div>
            ) : (
              <span style={{ fontSize: 11, color: 'var(--ud-text-tertiary)' }}>近 24h 无样本</span>
            )}
          </div>
        )
      },
    },
    {
      title: '应用 / 部署',
      dataIndex: 'counts',
      width: 146,
      render: (_, record) => {
        const c = record.counts
        if (!c) return '-'
        return (
          <span className="ud-mono" style={{ whiteSpace: 'nowrap' }}>
            {`${c.applications} 应用 · ${c.deployments} 部署`}
          </span>
        )
      },
    },
    {
      title: '审批',
      dataIndex: 'require_approval',
      width: 100,
      render: (requireApproval: boolean, record) => {
        if (!requireApproval) return <Tag>无需审批</Tag>
        const chain = record.approval_steps_config ?? []
        if (chain.length > 0) {
          const chainText = chain
            .map(
              (s, i) =>
                `第${i + 1}步: ${(s.userIds ?? []).concat(s.roles ?? []).join('、') || '未配置'}（${s.mode === 'all' ? '全员' : '任一'}）`,
            )
            .join('\n')
          return (
            <Tooltip title={`审批链:\n${chainText}`}>
              <Tag color="purple" icon={<AuditOutlined />}>
                {chain.length} 级审批链
              </Tag>
            </Tooltip>
          )
        }
        return (
          <Tooltip title={`审批人: ${(record.default_approvers ?? []).join('、') || '未配置'}`}>
            <Tag color="purple" icon={<AuditOutlined />}>
              {(record.default_approvers ?? []).length} 人审批
            </Tag>
          </Tooltip>
        )
      },
    },
    {
      title: '最近检测',
      dataIndex: 'last_connection_at',
      width: 96,
      render: (value: string | null) =>
        value ? <RelativeTime value={value} /> : <span style={{ color: 'var(--ud-text-tertiary)' }}>—</span>,
    },
    {
      title: '操作',
      key: 'action',
      width: 176,
      fixed: (data?.length ?? 0) > 0 ? ('right' as const) : undefined,
      render: (_, record) => (
        <Space size={4}>
          {canManage ? (
            <Button
              size="small"
              icon={<ApiOutlined />}
              loading={testingId === record.id}
              onClick={() => handleTest(record)}
            >
              测试连通
            </Button>
          ) : (
            <DisabledWithReason reason="需要 environments:manage 权限">
              <Button size="small" icon={<ApiOutlined />} disabled>
                测试连通
              </Button>
            </DisabledWithReason>
          )}
          {canManage ? (
            <Tooltip title="编辑">
              <Button
                size="small"
                icon={<EditOutlined />}
                aria-label="编辑"
                onClick={() => setEditingEnv(record)}
              />
            </Tooltip>
          ) : (
            <DisabledWithReason reason="需要 environments:manage 权限">
              <Button size="small" icon={<EditOutlined />} disabled aria-label="编辑" />
            </DisabledWithReason>
          )}
          {(() => {
            if (!canManage) {
              return (
                <DisabledWithReason reason="需要 environments:manage 权限">
                  <Button danger size="small" icon={<DeleteOutlined />} disabled aria-label="删除" />
                </DisabledWithReason>
              )
            }
            const blockReason = deleteBlockReason(record)
            if (blockReason) {
              return (
                <DisabledWithReason reason={blockReason}>
                  <Button danger size="small" icon={<DeleteOutlined />} disabled aria-label="删除" />
                </DisabledWithReason>
              )
            }
            return (
              <Popconfirm
                title="确认删除该环境？"
                description={deleteDescription(record)}
                okText="删除"
                okButtonProps={{
                  danger: true,
                  loading: deleteMutation.isPending && deleteMutation.variables === record.id,
                }}
                onConfirm={() => deleteMutation.mutateAsync(record.id).catch(() => undefined)}
              >
                <Tooltip title="删除">
                  <Button
                    danger
                    size="small"
                    icon={<DeleteOutlined />}
                    aria-label="删除"
                    loading={deleteMutation.isPending && deleteMutation.variables === record.id}
                  />
                </Tooltip>
              </Popconfirm>
            )
          })()}
        </Space>
      ),
    },
  ]

  return (
    <div>
      <PageHeader
        title="环境管理"
        subtitle="集群接入、主机资源池、审批策略与连通性"
        extra={
          <Space wrap>
            {canManageHosts && (
              <Segmented
                aria-label="环境管理视图切换"
                value={activeSection}
                onChange={(v) => setActiveSection(v as 'envs' | 'hosts')}
                options={[
                  { label: '发布环境', value: 'envs' },
                  { label: '主机资源池', value: 'hosts' },
                ]}
              />
            )}
            {activeSection === 'envs' && (
              <>
                <Select
                  style={{ width: 120 }}
                  aria-label="按启用状态筛选"
                  value={activeFilter === undefined ? 'all' : activeFilter}
                  onChange={(v) => setActiveFilter(v === 'all' ? undefined : (v as boolean))}
                  options={[
                    { label: '全部环境', value: 'all' },
                    { label: '仅启用', value: true },
                    { label: '仅停用', value: false },
                  ]}
                />
                <Button icon={<ReloadOutlined />} aria-label="刷新环境列表" onClick={() => refetch()} />
                {canManage ? (
                  <PrimaryButton icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
                    新建环境
                  </PrimaryButton>
                ) : (
                  <DisabledWithReason reason="需要 environments:manage 权限">
                    <PrimaryButton icon={<PlusOutlined />} disabled>
                      新建环境
                    </PrimaryButton>
                  </DisabledWithReason>
                )}
              </>
            )}
          </Space>
        }
      />
      {activeSection === 'hosts' ? (
        <GlassCard>
          <DeployHostSettingsPage />
        </GlassCard>
      ) : (
        <>
          {envSummary.total > 0 && (
            <div className="ud-statline">
              <div className="ud-stat-item">
                <span className="ud-stat-label">纳管环境</span>
                <div className="ud-stat-row">
                  <b>{envSummary.total}</b>
                  <span className="ud-stat-sub">
                    {envSummary.hostCount > 0
                      ? `${envSummary.k8sCount} K8s · ${envSummary.hostCount} 主机`
                      : `${envSummary.k8sCount} 个 K8s 集群`}
                  </span>
                </div>
              </div>
              <div className="ud-stat-item">
                <span className="ud-stat-label">连通健康</span>
                <div className="ud-stat-row">
                  <b className={envSummary.healthyCount === envSummary.total ? 'is-ok' : undefined}>
                    {envSummary.healthyCount} / {envSummary.total}
                  </b>
                  <span className="ud-stat-sub">已探活正常</span>
                </div>
              </div>
              <div className="ud-stat-item">
                <span className="ud-stat-label">集群实时 Pods</span>
                <div className="ud-stat-row">
                  <b>{envSummary.hasPodMetrics ? envSummary.totalPods : '--'}</b>
                  <span className="ud-stat-sub">跨集群工作负载</span>
                </div>
              </div>
              <div className="ud-stat-item">
                <span className="ud-stat-label">发布门禁</span>
                <div className="ud-stat-row">
                  <b>{envSummary.gatedCount}</b>
                  <span className="ud-stat-sub">
                    {envSummary.prodCount > 0
                      ? `生产门禁 ${envSummary.prodGated}/${envSummary.prodCount}`
                      : '已启用审批环境'}
                  </span>
                </div>
              </div>
            </div>
          )}
          {isError && (
        <Alert
          type="error"
          showIcon
          style={{ marginBottom: 12 }}
          message="环境列表加载失败"
          description={extractErrorMessage(error)}
          action={
            <Button size="small" onClick={() => void refetch()}>
              重试
            </Button>
          }
        />
      )}
      <GlassCard>
        <Table<Environment>
          rowKey="id"
          columns={columns}
          dataSource={data ?? []}
          loading={isFetching}
          pagination={false}
          scroll={{ x: (data?.length ?? 0) > 0 ? 940 : undefined }}
          rowClassName={(record) => (record.id === highlightId ? 'deployment-row-highlight' : '')}
          locale={{
            emptyText: isError ? (
              <EmptyState description="环境列表加载失败，请稍后重试" />
            ) : (
              <EmptyState
                description="还没有环境，先接入一个 K8s 集群才能部署"
                action={
                  canManage ? { label: '新建环境', onClick: () => setCreateOpen(true) } : undefined
                }
              />
            ),
          }}
        />
      </GlassCard>
      <CreateEnvironmentModal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        onSuccess={async () => {
          setCreateOpen(false)
          await invalidateEnvironments(queryClient)
        }}
      />
      <EditEnvironmentModal
        env={editingEnv}
        onClose={() => setEditingEnv(null)}
        onSuccess={async () => {
          setEditingEnv(null)
          await invalidateEnvironments(queryClient)
        }}
      />
        </>
      )}
    </div>
  )
}

