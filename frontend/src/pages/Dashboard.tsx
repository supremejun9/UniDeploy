import { useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ReloadOutlined } from '@ant-design/icons'
import { Alert, Button, Segmented, Space, message } from 'antd'
import dayjs from 'dayjs'
import {
  appendDriftIgnoreFields,
  commitDriftBackfill,
  getDashboardActivity,
  getDashboardDora,
  getDashboardDrift,
  getDashboardEnvironments,
  getDashboardFailureReasons,
  getDashboardHealth,
  getDashboardHeatmap,
  getDashboardOverview,
  getDashboardTrends,
  getDriftAttribution,
  previewDriftBackfill,
} from '../api/dashboard'
import { listDeployments } from '../api/deployments'
import { listPipelineApprovals } from '../api/pipelines'
import { listExpiringCredentials } from '../api/settings'
import { extractErrorMessage } from '../api/client'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm, isOpsOrAdminUser } from '../auth/permissions'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import Reveal from '../components/ui/Reveal'
import type {
  DriftAttributionResult,
  DriftBackfillPreview,
  DriftItem,
} from '../types/dashboard'
import { DriftAttributionModal, DriftBackfillDrawer, DriftDrawer } from './dashboard/DriftDrawers'
import DeveloperWorkspace from './dashboard/DeveloperWorkspace'
import { DoraInfo, HealthExtra, HealthPanel, PanelTitle, StatLine, TrendCard, TrendLegend } from './dashboard/HealthTrend'
import { DoraCard, HeatExtra, HeatPanel, RecentTable } from './dashboard/HeatDoraRecent'
import type { ActivityFilter } from './dashboard/HeatDoraRecent'
import { OnboardingGuide } from './dashboard/OnboardingGuide'
import { EnvMatrix, FailurePanel, QueueCard, QueueExtra } from './dashboard/QueueEnvFailure'
import { buildQueue } from './dashboard/utils'

const POLL_FALLBACK_MS = 60000
const TREND_DAYS = 14
const DASHBOARD_VIEW_KEY = 'unideploy-dashboard-view'
type DashboardViewMode = 'workspace' | 'ops'

function resolveInitialDashboardView(isOpsOrAdmin: boolean): DashboardViewMode {
  try {
    const saved = window.localStorage.getItem(DASHBOARD_VIEW_KEY)
    if (saved === 'workspace' || saved === 'ops') return saved
  } catch {
    // ignore storage errors
  }
  return isOpsOrAdmin ? 'ops' : 'workspace'
}

// ============================================================
// 主组件 —— 合并方案信息架构：
// statline → 交付健康度 / 交付趋势 / 需要你处理 / 环境状态 /
// 失败原因分布 / 发布时段 / 交付效能 / 最近部署
// ============================================================
export default function DashboardPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const isOpsOrAdmin = isOpsOrAdminUser(user)
  const [viewMode, setViewMode] = useState<DashboardViewMode>(() =>
    resolveInitialDashboardView(isOpsOrAdmin),
  )
  const isOpsView = viewMode === 'ops'
  const handleViewChange = (next: DashboardViewMode) => {
    setViewMode(next)
    try {
      window.localStorage.setItem(DASHBOARD_VIEW_KEY, next)
    } catch {
      // ignore storage errors
    }
  }
  // 自动刷新常开（60s 兜底轮询）；页头动作区保留视角切换 + 刷新 + 新建部署
  const poll: { refetchInterval: number | false } = { refetchInterval: POLL_FALLBACK_MS }

  const overviewQuery = useQuery({
    queryKey: ['dashboard-overview'],
    queryFn: getDashboardOverview,
    enabled: isOpsView,
    ...poll,
  })
  const trendsQuery = useQuery({
    queryKey: ['dashboard-trends-14d'],
    queryFn: () => getDashboardTrends(TREND_DAYS),
    enabled: isOpsView,
    ...poll,
  })
  const healthQuery = useQuery({
    queryKey: ['dashboard-health'],
    queryFn: getDashboardHealth,
    enabled: isOpsView,
    ...poll,
  })
  const environmentsQuery = useQuery({
    queryKey: ['dashboard-environments'],
    queryFn: getDashboardEnvironments,
    enabled: isOpsView,
    ...poll,
  })
  const activityQuery = useQuery({ queryKey: ['dashboard-activity'], queryFn: getDashboardActivity, ...poll })
  const doraQuery = useQuery({
    queryKey: ['dashboard-dora'],
    queryFn: () => getDashboardDora(30),
    enabled: isOpsView,
    ...poll,
  })
  const failureQuery = useQuery({
    queryKey: ['dashboard-failure-reasons'],
    queryFn: getDashboardFailureReasons,
    enabled: isOpsView,
    ...poll,
  })
  const heatmapQuery = useQuery({
    queryKey: ['dashboard-heatmap-14d'],
    queryFn: () => getDashboardHeatmap(TREND_DAYS),
    enabled: isOpsView,
    ...poll,
  })
  const driftEnabled = hasPerm(user, permissions, PERM.EnvironmentsView)
  const driftQuery = useQuery({
    queryKey: ['dashboard-drift'],
    queryFn: getDashboardDrift,
    enabled: isOpsView && driftEnabled,
    ...poll,
  })
  const runningCountQuery = useQuery({
    queryKey: ['deployments', { scope: 'hero-running-count' }],
    queryFn: async () => (await listDeployments({ status: 'running', page: 1, page_size: 1 })).total,
    enabled: isOpsView,
    ...poll,
  })
  const canViewApprovals = hasPerm(user, permissions, PERM.ApprovalsView)
  const pendingListQuery = useQuery({
    queryKey: ['pending-approvals-list'],
    queryFn: () => listDeployments({ status: 'pending_approval', page: 1, page_size: 20 }),
    enabled: canViewApprovals,
    ...poll,
  })
  const pendingPipelineApprovalsQuery = useQuery({
    queryKey: ['pending-pipeline-approvals-list'],
    queryFn: () => listPipelineApprovals({ status: 'pending', page: 1, page_size: 20 }),
    enabled: canViewApprovals,
    ...poll,
  })
  const canViewExpiring =
    hasPerm(user, permissions, PERM.SettingsView) ||
    hasPerm(user, permissions, PERM.EnvironmentsView)
  const expiringQuery = useQuery({
    queryKey: ['settings-expiring-credentials', 7],
    queryFn: () => listExpiringCredentials(7),
    enabled: canViewExpiring,
    staleTime: 60_000,
    retry: false,
  })
  const expiringItems = expiringQuery.data ?? []
  const expiredCount = expiringItems.filter(
    (item) => item.expired || dayjs(item.expires_at).isBefore(dayjs()),
  ).length
  const expiringSoonCount = expiringItems.length - expiredCount
  const firstExpiringRoute = (() => {
    const first = expiringItems[0]
    if (!first) return '/settings?tab=credentials'
    if (first.kind === 'gitlab_repo') return '/settings?tab=gitlab'
    if (first.kind === 'build_credential') return '/settings?tab=build-credentials'
    if (first.kind === 'environment_kubeconfig') return '/environments'
    return '/settings?tab=credentials'
  })()

  const [manualRefreshing, setManualRefreshing] = useState(false)
  const [activityFilter, setActivityFilter] = useState<ActivityFilter>('all')

  // ---- 漂移治理（一键回填 Git）----
  const [driftDrawerOpen, setDriftDrawerOpen] = useState(false)
  const [backfillDrawerOpen, setBackfillDrawerOpen] = useState(false)
  const [backfillPreview, setBackfillPreview] = useState<DriftBackfillPreview | null>(null)
  const [backfillLoading, setBackfillLoading] = useState(false)
  const [backfillCommitting, setBackfillCommitting] = useState(false)
  const [backfillIgnoring, setBackfillIgnoring] = useState(false)
  const backfillReqRef = useRef(0)
  const canBackfill =
    driftEnabled && hasPerm(user, permissions, PERM.ApplicationsEdit) && hasPerm(user, permissions, PERM.DeploymentsCreate)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const openBackfillPreview = async (item: DriftItem) => {
    const reqId = ++backfillReqRef.current
    setBackfillDrawerOpen(true)
    setBackfillLoading(true)
    setBackfillPreview(null)
    try {
      const data = await previewDriftBackfill({ environment: item.environment, application: item.application })
      if (backfillReqRef.current !== reqId) return
      setBackfillPreview(data)
    } catch (err) {
      if (backfillReqRef.current !== reqId) return
      message.error(extractErrorMessage(err))
      setBackfillDrawerOpen(false)
    } finally {
      if (backfillReqRef.current === reqId) setBackfillLoading(false)
    }
  }

  const closeBackfillDrawer = () => {
    backfillReqRef.current += 1
    setBackfillDrawerOpen(false)
    setBackfillLoading(false)
    setBackfillPreview(null)
  }

  const commitBackfill = async (ignoreFields?: string[]) => {
    if (!backfillPreview || backfillPreview.status !== 'ready' || !backfillPreview.target_content) return
    setBackfillCommitting(true)
    try {
      const res = await commitDriftBackfill({
        environment: backfillPreview.environment,
        application: backfillPreview.application,
        target_content: backfillPreview.target_content,
        ignore_fields: ignoreFields && ignoreFields.length > 0 ? ignoreFields : undefined,
      })
      if (res.pending_approval || (!res.commit_id && res.deployment_id)) {
        message.success('漂移回填已提交审批，批准后将自动写入 Git 并触发 ArgoCD 收敛')
        void Promise.all([
          queryClient.invalidateQueries({ queryKey: ['approvals'] }),
          queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] }),
          queryClient.invalidateQueries({ queryKey: ['pending-approvals-list'] }),
        ])
        closeBackfillDrawer()
        if (driftEnabled) void driftQuery.refetch()
        return
      }
      const extraNote = ignoreFields && ignoreFields.length > 0 ? `，并同步免管 ${ignoreFields.length} 个元数据字段` : ''
      const commitPart = res.commit_id ? ` commit ${res.commit_id}` : ''
      message.success(`已提交回填${commitPart}${extraNote}，已触发 ArgoCD 刷新收敛`)
      closeBackfillDrawer()
      // 保持漂移列表抽屉打开并立即刷新，便于连续处置多项漂移
      if (driftEnabled) void driftQuery.refetch()
    } catch (err) {
      // 含集群再变化护栏（409）：集群或仓库在预览后再次变化，需重新预览
      message.error(extractErrorMessage(err))
    } finally {
      setBackfillCommitting(false)
    }
  }

  const ignoreDriftFields = async (fields: string[]) => {
    if (!backfillPreview || fields.length === 0) return
    setBackfillIgnoring(true)
    try {
      await appendDriftIgnoreFields({
        environment: backfillPreview.environment,
        application: backfillPreview.application,
        fields,
      })
      message.success(`已将 ${fields.length} 个字段加入 ArgoCD 免管并触发刷新`)
      closeBackfillDrawer()
      if (driftEnabled) void driftQuery.refetch()
    } catch (err) {
      message.error(extractErrorMessage(err))
    } finally {
      setBackfillIgnoring(false)
    }
  }

  // ---- 漂移归因（谁改的）----
  const [attributionModalOpen, setAttributionModalOpen] = useState(false)
  const [attribution, setAttribution] = useState<DriftAttributionResult | null>(null)
  const [attributionLoading, setAttributionLoading] = useState(false)
  const attributionReqRef = useRef(0)

  const openDriftAttribution = async (item: DriftItem) => {
    const reqId = ++attributionReqRef.current
    setAttributionModalOpen(true)
    setAttributionLoading(true)
    setAttribution(null)
    try {
      const data = await getDriftAttribution({ environment: item.environment, application: item.application })
      if (attributionReqRef.current !== reqId) return
      setAttribution(data)
    } catch (err) {
      if (attributionReqRef.current !== reqId) return
      message.error(extractErrorMessage(err))
      setAttributionModalOpen(false)
    } finally {
      if (attributionReqRef.current === reqId) setAttributionLoading(false)
    }
  }

  const closeAttributionModal = () => {
    attributionReqRef.current += 1
    setAttributionModalOpen(false)
    setAttributionLoading(false)
    setAttribution(null)
  }

  const refreshAll = async () => {
    setManualRefreshing(true)
    try {
      const tasks: Promise<unknown>[] = [activityQuery.refetch()]
      if (isOpsView) {
        tasks.push(
          overviewQuery.refetch(),
          trendsQuery.refetch(),
          healthQuery.refetch(),
          environmentsQuery.refetch(),
          doraQuery.refetch(),
          failureQuery.refetch(),
          heatmapQuery.refetch(),
          runningCountQuery.refetch(),
        )
        if (driftEnabled) tasks.push(driftQuery.refetch())
      } else {
        tasks.push(
          queryClient.invalidateQueries({ queryKey: ['workspace-my-apps'] }),
          queryClient.invalidateQueries({ queryKey: ['workspace-running-deploys'] }),
        )
      }
      if (canViewApprovals) {
        tasks.push(pendingListQuery.refetch(), pendingPipelineApprovalsQuery.refetch())
      }
      await Promise.all(tasks)
    } finally {
      setManualRefreshing(false)
    }
  }

  const envs = useMemo(() => environmentsQuery.data ?? [], [environmentsQuery.data])
  const queue = useMemo(
    () =>
      buildQueue(
        envs,
        failureQuery.data,
        driftQuery.data,
        pendingListQuery.data,
        canViewApprovals,
        pendingPipelineApprovalsQuery.data,
      ),
    [
      envs,
      failureQuery.data,
      driftQuery.data,
      pendingListQuery.data,
      canViewApprovals,
      pendingPipelineApprovalsQuery.data,
    ],
  )
  const hasQueryError = overviewQuery.isError || environmentsQuery.isError

  // 空平台判定：概览与环境均已加载、且尚无任何应用时进入引导态；
  // 若已存在环境（有集群无应用），引导与常规面板并存，不丢弃环境健康信息。
  const overviewLoaded = !!overviewQuery.data && !overviewQuery.isLoading
  const hasApp = (overviewQuery.data?.total_applications ?? 0) > 0
  const hasEnv = envs.length > 0
  const showOnboard = overviewLoaded && !environmentsQuery.isLoading && !hasApp
  const fullyFresh = showOnboard && !hasEnv

  const pendingApprovalsTotal =
    (pendingListQuery.data?.total ?? 0) + (pendingPipelineApprovalsQuery.data?.total ?? 0)

  return (
    <div className="ud-dashboard">
      <PageHeader
        eyebrow={isOpsView ? 'DELIVERY OVERVIEW' : 'MY WORKSPACE'}
        title={isOpsView ? '运营仪表盘' : '我的工作台'}
        subtitle={isOpsView ? '交付健康、待办与今日节奏' : '常用应用快捷发布、进行中任务与最近动态'}
        extra={
          <div className="ud-dashboard-refresh">
            <Segmented
              size="small"
              aria-label="视图切换"
              value={viewMode}
              onChange={(val) => handleViewChange(val as DashboardViewMode)}
              options={[
                { label: '我的工作台', value: 'workspace' },
                { label: '运营大盘', value: 'ops' },
              ]}
            />
            <Button
              aria-label="刷新仪表盘"
              icon={<ReloadOutlined />}
              loading={manualRefreshing}
              disabled={manualRefreshing}
              onClick={refreshAll}
            >
              刷新
            </Button>
            {canDeploy && (
              <Button type="primary" onClick={() => navigate('/deployments')}>
                + 新建部署
              </Button>
            )}
          </div>
        }
      />

      {expiringItems.length > 0 && (
        <Alert
          type={expiredCount > 0 ? 'error' : 'warning'}
          showIcon
          data-testid="expiring-credentials-banner"
          style={{ marginBottom: 14 }}
          message={`基础设施凭证到期预警：${
            expiredCount > 0 ? `${expiredCount} 项已过期` : ''
          }${expiredCount > 0 && expiringSoonCount > 0 ? '，' : ''}${
            expiringSoonCount > 0 ? `${expiringSoonCount} 项将在 7 天内到期` : ''
          }`}
          description={
            <Space size={6} wrap>
              <span>
                涉及：{expiringItems.slice(0, 4).map((i) => i.name).join('、')}
                {expiringItems.length > 4 ? ` 等 ${expiringItems.length} 项` : ''}
              </span>
            </Space>
          }
          action={
            <Button size="small" type="primary" ghost onClick={() => navigate(firstExpiringRoute)}>
              立即前往处理
            </Button>
          }
        />
      )}

      {!isOpsView ? (
        <DeveloperWorkspace
          activityItems={activityQuery.data}
          activityLoading={activityQuery.isLoading}
          activityError={activityQuery.isError}
          onRetryActivity={() => void activityQuery.refetch()}
          pendingApprovalsCount={pendingApprovalsTotal}
          canViewApprovals={canViewApprovals}
        />
      ) : (
        <>
          {hasQueryError && (
        <div className="ud-dash-error" role="alert">
          <span className="ud-dash-error-text">部分数据加载失败，请检查后端连接后重试。</span>
          <Button size="small" loading={manualRefreshing} onClick={refreshAll}>
            重试
          </Button>
        </div>
      )}

      {showOnboard && <OnboardingGuide hasEnv={hasEnv} onNavigate={navigate} />}

      {!fullyFresh && (
        <>
          <StatLine
            overview={overviewQuery.data}
            runningCount={runningCountQuery.data}
          />

          <div className="ud-dash-grid">
            <Reveal delay={80} className="ud-dash-span4">
              <GlassCard title={<PanelTitle>交付健康度</PanelTitle>} extra={<HealthExtra health={healthQuery.data} />}>
                <HealthPanel query={healthQuery} loading={healthQuery.isLoading} />
              </GlassCard>
            </Reveal>
            <Reveal delay={120} className="ud-dash-span8">
              <GlassCard
                title={<PanelTitle>交付趋势</PanelTitle>}
                extra={<TrendLegend />}
              >
                <TrendCard trendsQuery={trendsQuery} dora={doraQuery.data} />
              </GlassCard>
            </Reveal>
            <Reveal delay={160} className="ud-dash-span4">
              <GlassCard
                title={<PanelTitle>需要你处理</PanelTitle>}
                extra={<QueueExtra queue={queue} />}
              >
                <QueueCard
                  queue={queue}
                  canViewApprovals={canViewApprovals}
                  onNavigate={(to) => {
                    if (to === 'drift-governance') {
                      setDriftDrawerOpen(true)
                      return
                    }
                    navigate(to)
                  }}
                />
              </GlassCard>
            </Reveal>
            <Reveal delay={200} className="ud-dash-span4">
              <GlassCard
                title={<PanelTitle>环境状态</PanelTitle>}
                extra={
                  driftEnabled ? (
                    <a className="ud-panel-extra" onClick={() => navigate('/environments')}>
                      环境管理 →
                    </a>
                  ) : undefined
                }
              >
                <EnvMatrix
                  query={environmentsQuery}
                  drift={driftQuery.data}
                  driftUnavailable={driftQuery.isError}
                  syncVisible={driftEnabled}
                  onOpenDrift={() => setDriftDrawerOpen(true)}
                />
              </GlassCard>
            </Reveal>
            <Reveal delay={240} className="ud-dash-span4">
              <GlassCard title={<PanelTitle>失败原因分布</PanelTitle>} extra={<span className="ud-panel-note">近 24h</span>}>
                <FailurePanel query={failureQuery} />
              </GlassCard>
            </Reveal>
            <Reveal delay={280} className="ud-dash-span8">
              <GlassCard title={<PanelTitle>发布时段</PanelTitle>} extra={<HeatExtra heat={heatmapQuery.data} />}>
                <HeatPanel query={heatmapQuery} />
              </GlassCard>
            </Reveal>
            <Reveal delay={320} className="ud-dash-span4 ud-dash-dora">
              <GlassCard
                title={
                  <PanelTitle>
                    交付效能
                    {doraQuery.data?.methodology && (
                      <DoraInfo text={doraQuery.data.methodology} />
                    )}
                  </PanelTitle>
                }
                extra={<span className="ud-panel-note">近 30 天</span>}
              >
                <DoraCard dora={doraQuery.data} overview={overviewQuery.data} isError={doraQuery.isError} />
              </GlassCard>
            </Reveal>
            <Reveal delay={360} className="ud-dash-span12">
              <GlassCard
                title={
                  <span className="ud-recent-head-title">
                    <PanelTitle>最近活动</PanelTitle>
                    {(activityQuery.data?.length ?? 0) > 0 && (() => {
                      const recentSlice = (activityQuery.data ?? []).slice(0, 8)
                      const failedCount = recentSlice.filter((a) => a.status === 'failed' || a.status === 'error').length
                      const opts: { key: ActivityFilter; label: string; isFail?: boolean }[] = [
                        { key: 'all', label: '全部' },
                        { key: 'deployment', label: '部署' },
                        { key: 'build', label: '构建' },
                        { key: 'failed', label: failedCount > 0 ? `仅失败 (${failedCount})` : '仅失败', isFail: true },
                      ]
                      return (
                        <span className="ud-recent-filters" role="group" aria-label="最近活动筛选">
                          {opts.map((o) => (
                            <button
                              key={o.key}
                              type="button"
                              className={`ud-recent-fbtn${activityFilter === o.key ? ' is-active' : ''}${o.isFail ? ' is-fail' : ''}`}
                              onClick={() => setActivityFilter(o.key)}
                            >
                              {o.label}
                            </button>
                          ))}
                        </span>
                      )
                    })()}
                  </span>
                }
                extra={
                  <a className="ud-panel-extra" onClick={() => navigate('/records?tab=deploys')}>
                    查看全部 →
                  </a>
                }
              >
                <RecentTable
                  items={activityQuery.data}
                  loading={activityQuery.isLoading}
                  filter={activityFilter}
                  onNavigate={navigate}
                />
              </GlassCard>
            </Reveal>
          </div>
        </>
      )}

      <DriftDrawer
        open={driftDrawerOpen}
        items={driftQuery.data?.items ?? []}
        unavailableEnvs={driftQuery.data?.unavailable_envs ?? []}
        canBackfill={canBackfill}
        refreshing={driftQuery.isFetching}
        onRefresh={() => {
          if (driftEnabled) void driftQuery.refetch()
        }}
        onClose={() => setDriftDrawerOpen(false)}
        onBackfill={openBackfillPreview}
        onAttribution={openDriftAttribution}
      />

      <DriftBackfillDrawer
        open={backfillDrawerOpen}
        preview={backfillPreview}
        loading={backfillLoading}
        committing={backfillCommitting}
        ignoring={backfillIgnoring}
        canCommit={canBackfill}
        onClose={closeBackfillDrawer}
        onCommit={commitBackfill}
        onIgnoreFields={ignoreDriftFields}
      />

      <DriftAttributionModal
        open={attributionModalOpen}
        result={attribution}
        loading={attributionLoading}
        onClose={closeAttributionModal}
      />
        </>
      )}
    </div>
  )
}

// ============================================================
// 漂移治理 —— 漂移列表抽屉 + 一键回填预览抽屉
// 回填方向恒为「以集群为准回填 Git」，绝不反向 sync（防版本回滚/缩副本/删负载）
// ============================================================
