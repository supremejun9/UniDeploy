import { useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { echarts, ensureUdChartTheme } from '../theme/echartsTheme'
import {
  BarChartOutlined,
  BuildOutlined,
  CloseCircleOutlined,
  CloudServerOutlined,
  DownOutlined,
  FileTextOutlined,
  FundOutlined,
  HistoryOutlined,
  InfoCircleOutlined,
  ReloadOutlined,
  RocketOutlined,
} from '@ant-design/icons'
import {
  Button,
  Pagination,
  Popover,
  Segmented,
  Skeleton,
  Spin,
  Switch,
  Tooltip,
  Typography,
} from 'antd'
import dayjs from 'dayjs'
import {
  getDashboardActivity,
  getDashboardDora,
  getDashboardEnvironments,
  getDashboardOverview,
  getDashboardTrends,
  getDashboardResources,
} from '../api/dashboard'
import { listApplications } from '../api/applications'
import { listDeployments } from '../api/deployments'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm } from '../auth/permissions'
import ResourceUsageCard from '../components/dashboard/ResourceUsageCard'
import { formatDuration } from '../utils/format'
import GlassCard from '../components/ui/GlassCard'
import EmptyState from '../components/EmptyState'
import RelativeTime from '../components/ui/RelativeTime'
import Reveal from '../components/ui/Reveal'
import StatusPill from '../components/ui/StatusPill'
import type { PillTone } from '../components/ui/StatusPill'
import { colors, hexToRgba, ui } from '../theme/tokens'
import type {
  DashboardActivity,
  DashboardOverview,
  DashboardTrends,
  DoraSummary,
  EnvironmentHealth,
  ResourceUsage,
  TrendPoint,
} from '../types/dashboard'

ensureUdChartTheme()
// SSE 推送常态驱动刷新（useSSEInvalidation），轮询仅作断线/丢推送的 60s 兜底
const POLL_FALLBACK_MS = 60000
// 变更失败率预警阈值：超过 15% 视为不健康（ industry 基准线的宽松档）
const FAILURE_RATE_ALERT = 0.15

const activityStatusMeta: Record<string, { tone: PillTone; text: string }> = {
  success: { tone: 'success', text: '成功' },
  failed: { tone: 'error', text: '失败' },
  aborted: { tone: 'warning', text: '中止' },
  rollback: { tone: 'warning', text: '回滚' },
  running: { tone: 'running', text: '进行中' },
  pending: { tone: 'running', text: '排队中' },
  pending_approval: { tone: 'warning', text: '待审批' },
  approved: { tone: 'running', text: '已批准' },
  rejected: { tone: 'neutral', text: '已拒绝' },
}

const toneHex: Record<PillTone, string> = {
  success: colors.success,
  running: colors.running,
  warning: colors.warning,
  error: colors.error,
  neutral: ui.neutral,
}

export default function DashboardPage() {
  const navigate = useNavigate()
  const [autoRefresh, setAutoRefresh] = useState(true)
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)

  const overviewQuery = useQuery({
    queryKey: ['dashboard-overview'],
    queryFn: getDashboardOverview,
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })
  const trendsQuery = useQuery({
    queryKey: ['dashboard-trends-14d'],
    queryFn: () => getDashboardTrends(14),
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })
  const environmentsQuery = useQuery({
    queryKey: ['dashboard-environments'],
    queryFn: getDashboardEnvironments,
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })
  const activityQuery = useQuery({
    queryKey: ['dashboard-activity'],
    queryFn: getDashboardActivity,
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })
  const resourcesQuery = useQuery({
    queryKey: ['dashboard-resources'],
    queryFn: getDashboardResources,
    refetchInterval: autoRefresh ? 10000 : false,
  })
  // DORA（30 天窗口）：4 盒指标 + 成功/失败部署复合图
  const doraQuery = useQuery({
    queryKey: ['dashboard-dora'],
    queryFn: () => getDashboardDora(30),
  })
  // 异常应用计数：与"应用管理"同口径（with_runtime 装配的 K8s 副本健康统计），
  // 不用环境的 ArgoCD degraded_apps（副本未就绪但 ArgoCD 仍在 Progressing 时两边不一致）
  const canViewApplications = hasPerm(user, permissions, PERM.ApplicationsView)
  const runtimeCountsQuery = useQuery({
    queryKey: ['applications', { scope: 'hero-runtime-counts' }],
    queryFn: () =>
      listApplications({ page: 1, page_size: 1, with_runtime: true }).then(
        (r) => r.status_counts,
      ),
    enabled: canViewApplications,
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })
  // 态势条：进行中部署 / 待审批即时计数（SSE 经 ['deployments'] 前缀失效 + 60s 轮询兜底）
  const runningCountQuery = useQuery({
    queryKey: ['deployments', { scope: 'hero-running-count' }],
    queryFn: async () => (await listDeployments({ status: 'running', page: 1, page_size: 1 })).total,
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })
  const canViewApprovals = hasPerm(user, permissions, PERM.ApprovalsView)
  const pendingCountQuery = useQuery({
    queryKey: ['pending-approvals-count'],
    queryFn: async () =>
      (await listDeployments({ status: 'pending_approval', page: 1, page_size: 1 })).total,
    enabled: canViewApprovals,
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })

  const refreshAll = () => {
    void overviewQuery.refetch()
    void trendsQuery.refetch()
    void environmentsQuery.refetch()
    void activityQuery.refetch()
    void resourcesQuery.refetch()
    void doraQuery.refetch()
  }

  return (
    <div className="ud-dashboard">
      <div className="ud-dashboard-heading">
        <div>
          <Typography.Title level={1}>仪表盘</Typography.Title>
          <Typography.Text type="secondary">全环境发布状态与交付效能一览</Typography.Text>
        </div>
        <div className="ud-dashboard-refresh">
          <span>自动刷新</span>
          <Switch
            size="small"
            aria-label="自动刷新"
            checked={autoRefresh}
            onChange={setAutoRefresh}
          />
          <Button
            aria-label="刷新仪表盘"
            icon={<ReloadOutlined />}
            onClick={refreshAll}
          />
        </div>
      </div>

      <StatusHero
        environments={environmentsQuery.data}
        runningCount={runningCountQuery.data}
        pendingCount={canViewApprovals ? pendingCountQuery.data : null}
        latestActivityAt={activityQuery.data
          ?.map((i) => i.created_at)
          .sort((a, b) => (a < b ? -1 : 1))
          .pop()}
        unhealthyApps={canViewApplications ? runtimeCountsQuery.data?.unhealthy ?? null : 0}
      />

      <OverviewGroups overview={overviewQuery.data} />

      <div className="ud-dashboard-middle">
        <Reveal delay={120}>
          <GlassCard
            title={<PanelTitle icon={<BarChartOutlined />}>近 7 天趋势</PanelTitle>}
            extra={<TrendSummary query={trendsQuery} />}
          >
            <TrendChart query={trendsQuery} />
          </GlassCard>
        </Reveal>
        <Reveal delay={180}>
          <GlassCard
            title={<PanelTitle icon={<CloudServerOutlined />} green>环境健康</PanelTitle>}
            extra={
              hasPerm(user, permissions, PERM.EnvironmentsView) ? (
                <a className="ud-panel-extra" onClick={() => navigate('/environments')}>
                  环境管理 →
                </a>
              ) : undefined
            }
          >
            <EnvironmentPanel query={environmentsQuery} resources={resourcesQuery} />
          </GlassCard>
        </Reveal>
      </div>

      <Reveal delay={240}>
        <GlassCard
          title={
            <PanelTitle icon={<FundOutlined />}>
              DORA 指标 (30 天)
              {doraQuery.data?.methodology && (
                <Popover
                  content={<div style={{ maxWidth: 420 }}>{doraQuery.data.methodology}</div>}
                  title="统计口径"
                >
                  <InfoCircleOutlined className="ud-dora-info" aria-label="统计口径" />
                </Popover>
              )}
            </PanelTitle>
          }
        >
          <DoraPanel dora={doraQuery.data} loading={doraQuery.isLoading} />
        </GlassCard>
      </Reveal>

      <Reveal delay={300}>
        <GlassCard title={<PanelTitle icon={<HistoryOutlined />}>最近活动</PanelTitle>}>
          <ActivityTimeline
            items={activityQuery.data}
            loading={activityQuery.isLoading}
            onSelect={(item) => navigate(item.detail_url)}
          />
        </GlassCard>
      </Reveal>
    </div>
  )
}

function PanelTitle({
  icon,
  children,
  green = false,
}: {
  icon: ReactNode
  children: ReactNode
  green?: boolean
}) {
  return (
    <span className="ud-panel-title">
      <span className={`ud-panel-icon${green ? ' ud-panel-icon-green' : ''}`} aria-hidden="true">
        {icon}
      </span>
      {children}
    </span>
  )
}

interface QueryLike<T> {
  data?: T
  isLoading: boolean
  isFetching: boolean
  isError: boolean
}

// 顶部态势条：一屏内读出平台全局健康（环境/pods）+ 即时待办（进行中部署/待审批/异常应用）
function StatusHero({
  environments,
  runningCount,
  pendingCount,
  latestActivityAt,
  unhealthyApps,
}: {
  environments?: EnvironmentHealth[]
  runningCount?: number
  pendingCount?: number | null
  latestActivityAt?: string
  unhealthyApps?: number | null
}) {
  const envs = environments ?? []
  const healthyCount = envs.filter((e) => e.cluster_status === 'healthy').length
  const unhealthyCount = envs.filter((e) => e.cluster_status === 'unhealthy').length
  const totalPods = envs.reduce((sum, e) => sum + e.total_pods, 0)
  const alert = unhealthyCount > 0
  const stateText =
    envs.length === 0 ? '等待环境数据' : alert ? `${unhealthyCount} 个环境异常` : '平台运行正常'

  return (
    <div className={`ud-hero${alert ? ' ud-hero-alert' : ''}`} role="status">
      <span className="ud-hero-pulse" aria-hidden="true">
        <svg viewBox="0 0 24 24" fill="none" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
          <polyline points="22 12 18 12 15 21 9 3 6 12 2 12" />
        </svg>
      </span>
      <div className="ud-hero-state">
        <div className="ud-hero-state-text">{stateText}</div>
        <div className="ud-hero-state-sub">
          {envs.length > 0 ? `${envs.length} 环境 · ${totalPods} pods` : '环境数据加载中'}
          {latestActivityAt && (
            <>
              {' · '}
              最近部署 <RelativeTime value={latestActivityAt} />
            </>
          )}
        </div>
      </div>
      <span className="ud-hero-divider" aria-hidden="true" />
      <div className="ud-hero-chips">
        <div className="ud-hero-chip">
          <span className="ud-hero-dot" style={{ background: 'var(--ud-running)' }} aria-hidden="true" />
          <div>
            <div className="ud-hero-num">{runningCount ?? '--'}</div>
            <div className="ud-hero-label">进行中部署</div>
          </div>
        </div>
        {pendingCount != null && (
          <div className="ud-hero-chip">
            <span className="ud-hero-dot" style={{ background: 'var(--ud-warning)' }} aria-hidden="true" />
            <div>
              <div className="ud-hero-num">{pendingCount}</div>
              <div className="ud-hero-label">待审批</div>
            </div>
          </div>
        )}
        <div className="ud-hero-chip">
          <span className="ud-hero-dot" style={{ background: 'var(--ud-success)' }} aria-hidden="true" />
          <div>
            <div className="ud-hero-num">{healthyCount}</div>
            <div className="ud-hero-label">环境在线</div>
          </div>
        </div>
        <Tooltip title="口径与「应用管理」一致：K8s 部署副本未就绪（ready < desired）">
          <div className="ud-hero-chip">
            <span
              className="ud-hero-dot"
              style={{
                background:
                  unhealthyApps != null && unhealthyApps > 0
                    ? 'var(--ud-error)'
                    : 'var(--ud-success)',
              }}
              aria-hidden="true"
            />
            <div>
              <div className="ud-hero-num">{unhealthyApps ?? '--'}</div>
              <div className="ud-hero-label">异常应用</div>
            </div>
          </div>
        </Tooltip>
      </div>
      {envs.length > 0 && (
        <div className="ud-hero-envs">
          {envs.map((env) => (
            <span
              key={env.environment}
              className={`ud-hero-env${env.cluster_status === 'unhealthy' ? ' ud-hero-env-bad' : ''}`}
            >
              <span className="ud-hero-env-dot" aria-hidden="true" />
              {env.environment}{' '}
              {env.cluster_status === 'healthy' ? '健康' : env.cluster_status === 'unhealthy' ? '异常' : '未知'}
            </span>
          ))}
        </div>
      )}
    </div>
  )
}

// 第一排双等宽卡：发布概览 / 构建与效率，各 3 组居中指标（label 上、数值下）
function OverviewGroups({ overview }: { overview?: DashboardOverview }) {
  const o = overview

  return (
    <div className="ud-overview-groups">
      <Reveal>
        <GlassCard title={<PanelTitle icon={<RocketOutlined />} green>发布概览</PanelTitle>}>
          <div className="ud-ov-metrics">
            <div className="ud-ov-metric ud-ov-accent-primary">
              <span className="ud-ov-label">应用总数</span>
              <span className="ud-ov-value" data-testid="stat-value">
                {o ? o.total_applications : '--'}
              </span>
            </div>
            <div className="ud-ov-metric ud-ov-accent-primary">
              <span className="ud-ov-label">今日部署</span>
              <span className="ud-ov-value" data-testid="stat-value">
                {o ? o.total_deployments_today : '--'}
              </span>
            </div>
            <div className="ud-ov-metric ud-ov-accent-success">
              <span className="ud-ov-label">部署成功率</span>
              <span className="ud-ov-value" data-testid="stat-value">
                {o?.deployment_success_rate != null ? (
                  <>
                    {o.deployment_success_rate}
                    <span className="ud-ov-suffix">%</span>
                  </>
                ) : (
                  '—'
                )}
              </span>
            </div>
          </div>
        </GlassCard>
      </Reveal>
      <Reveal delay={60}>
        <GlassCard title={<PanelTitle icon={<BuildOutlined />} green>构建与效率</PanelTitle>}>
          <div className="ud-ov-metrics">
            <div className="ud-ov-metric ud-ov-accent-primary">
              <span className="ud-ov-label">今日构建</span>
              <span className="ud-ov-value" data-testid="stat-value">
                {o ? o.total_builds_today : '--'}
              </span>
            </div>
            <div className="ud-ov-metric ud-ov-accent-success">
              <span className="ud-ov-label">构建成功率</span>
              <span className="ud-ov-value" data-testid="stat-value">
                {o?.build_success_rate != null ? (
                  <>
                    {o.build_success_rate}
                    <span className="ud-ov-suffix">%</span>
                  </>
                ) : (
                  '—'
                )}
              </span>
            </div>
            <div className="ud-ov-metric ud-ov-accent-neutral">
              <span className="ud-ov-label">平均部署耗时 (30天)</span>
              <span className="ud-ov-value" data-testid="stat-value">
                {o?.avg_deployment_duration != null
                  ? formatDuration(o.avg_deployment_duration)
                  : '--'}
              </span>
            </div>
          </div>
        </GlassCard>
      </Reveal>
    </div>
  )
}

// 环境健康：环境卡（健康徽标 + pods / 24h 部署 / 成功率）+ 程序资源占用
function EnvironmentPanel({
  query,
  resources,
}: {
  query: QueryLike<EnvironmentHealth[]>
  resources: QueryLike<ResourceUsage>
}) {
  if (query.isLoading) {
    return <Skeleton active paragraph={{ rows: 4 }} title={false} />
  }
  const envs = query.data ?? []
  return (
    <>
      {envs.length === 0 ? (
        <EmptyState description="暂无环境数据" />
      ) : (
        <div className="ud-environment-list">
          {envs.map((env) => {
            const meta =
              env.cluster_status === 'healthy'
                ? { tone: 'success' as PillTone, text: '健康' }
                : env.cluster_status === 'unhealthy'
                  ? { tone: 'error' as PillTone, text: '异常' }
                  : { tone: 'neutral' as PillTone, text: '未知' }
            return (
              <div key={env.environment} className="ud-environment-card">
                <div className="ud-environment-head">
                  <span className="ud-environment-name">{env.environment}</span>
                  <StatusPill tone={meta.tone}>{meta.text}</StatusPill>
                </div>
                <div className="ud-environment-stats">
                  <span>{env.total_pods} pods</span>
                  <span>24h 部署 {env.deployments_last_24h}</span>
                  <span>成功率 {env.deployment_success_rate != null ? `${env.deployment_success_rate}%` : '—'}</span>
                </div>
                {env.degraded_apps > 0 && (
                  <div className="ud-environment-degraded">
                    降级 {env.degraded_apps} 个应用
                    {env.degraded_app_names?.length ? `：${env.degraded_app_names.join('、')}` : ''}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}
      <ResourceUsageCard query={resources} />
    </>
  )
}

type DoraGradeTone = 'elite' | 'high' | 'medium' | 'low'

// DORA 业界评级（State of DevOps 阈值）：无样本要求校验，调用方自行把关。
// freq 为频率型（越高越好），lead/mttr/cfr 为耗时/比率型（越低越好）
function doraGrade(
  metric: 'freq' | 'lead' | 'mttr' | 'cfr',
  value: number,
): { tone: DoraGradeTone; text: string } {
  if (metric === 'freq') {
    if (value >= 1) return { tone: 'elite', text: 'ELITE' }
    if (value >= 1 / 7) return { tone: 'high', text: 'HIGH' }
    if (value >= 1 / 30) return { tone: 'medium', text: 'MEDIUM' }
    return { tone: 'low', text: 'LOW' }
  }
  const thresholds: Record<'lead' | 'mttr' | 'cfr', number[]> = {
    lead: [3600, 86400, 604800],
    mttr: [3600, 86400, 604800],
    cfr: [0.05, 0.1, 0.15],
  }
  const [eliteMax, highMax, mediumMax] = thresholds[metric]
  if (value < eliteMax) return { tone: 'elite', text: 'ELITE' }
  if (value < highMax) return { tone: 'high', text: 'HIGH' }
  if (value < mediumMax) return { tone: 'medium', text: 'MEDIUM' }
  return { tone: 'low', text: 'LOW' }
}

function GradeBadge({ grade }: { grade: { tone: DoraGradeTone; text: string } | null }) {
  if (!grade) return null
  return <span className={`ud-dora-grade ud-dora-grade-${grade.tone}`}>{grade.text}</span>
}

// DORA 面板：4 盒纯文本指标 + 成功/失败部署堆叠柱状图。
// 小样本降噪：失败率样本（部署次数）<10 时降级为灰态 '--'，避免 1/11=100% 红色误报警
function DoraPanel({ dora, loading }: { dora?: DoraSummary; loading: boolean }) {
  const totalDeps = dora?.daily.reduce((sum, p) => sum + p.deployments, 0) ?? 0
  const totalFails = dora?.daily.reduce((sum, p) => sum + p.failures, 0) ?? 0
  const CFR_MIN_SAMPLE = 10
  const LEAD_MIN_SAMPLE = 5
  const freqGrade = dora && totalDeps >= LEAD_MIN_SAMPLE ? doraGrade('freq', dora.deployment_frequency) : null
  const leadGrade =
    dora?.lead_time_seconds != null && totalDeps >= LEAD_MIN_SAMPLE
      ? doraGrade('lead', dora.lead_time_seconds)
      : null
  const mttrGrade = dora?.mttr_seconds != null ? doraGrade('mttr', dora.mttr_seconds) : null
  const cfrSampled = totalDeps >= CFR_MIN_SAMPLE
  const cfrGrade = dora && cfrSampled ? doraGrade('cfr', dora.change_failure_rate) : null
  const failureAlert = cfrSampled && (dora?.change_failure_rate ?? 0) > FAILURE_RATE_ALERT

  return (
    <>
      <div className="ud-dora-grid">
        <div className="ud-dora-metric">
          <span className="ud-dora-label">
            <span>部署频率</span>
            <GradeBadge grade={freqGrade} />
          </span>
          <span className="ud-dora-value" data-testid="stat-value">
            {dora ? dora.deployment_frequency.toFixed(2) : '--'}
            <span className="ud-dora-unit ud-dora-unit-accent">次/天</span>
          </span>
          <span className="ud-dora-hint">30 天样本 {totalDeps} 次</span>
        </div>
        <div className="ud-dora-metric">
          <span className="ud-dora-label">
            <span>变更前置时长 (中位数)</span>
            <GradeBadge grade={leadGrade} />
          </span>
          <span className="ud-dora-value" data-testid="stat-value">
            {dora?.lead_time_seconds != null
              ? formatDuration(Math.round(dora.lead_time_seconds))
              : '--'}
          </span>
          <span className="ud-dora-hint">
            {dora?.lead_time_seconds == null
              ? '暂无数据'
              : totalDeps >= LEAD_MIN_SAMPLE
                ? '\u00A0'
                : `样本 ${totalDeps} 次，≥${LEAD_MIN_SAMPLE} 次评级`}
          </span>
        </div>
        <div className="ud-dora-metric">
          <span className="ud-dora-label">
            <span>MTTR (中位数)</span>
            <GradeBadge grade={mttrGrade} />
          </span>
          <span className="ud-dora-value" data-testid="stat-value">
            {dora?.mttr_seconds != null ? formatDuration(Math.round(dora.mttr_seconds)) : '--'}
          </span>
          <span className="ud-dora-hint">
            {dora?.mttr_seconds != null ? '\u00A0' : '暂无失败恢复记录'}
          </span>
        </div>
        <div className={`ud-dora-metric${failureAlert ? ' ud-dora-metric-alert' : ''}`}>
          <span className="ud-dora-label">
            <span>变更失败率</span>
            <GradeBadge grade={cfrGrade} />
          </span>
          <span className="ud-dora-value" data-testid="stat-value">
            {cfrSampled ? ((dora?.change_failure_rate ?? 0) * 100).toFixed(1) : '--'}
            {cfrSampled && <span className="ud-dora-unit">%</span>}
          </span>
          <span className="ud-dora-hint">
            {cfrSampled
              ? '\u00A0'
              : `${totalFails}/${totalDeps} 次失败，样本 <${CFR_MIN_SAMPLE} 不评级`}
          </span>
        </div>
      </div>
      <DoraChart dora={dora} loading={loading} />
    </>
  )
}

// 面积渐变：主色向下淡出，纯对象形式（不依赖 echarts.graphic，测试环境可用）
function fadeArea(hex: string, from = 0.18) {
  return {
    type: 'linear' as const,
    x: 0,
    y: 0,
    x2: 0,
    y2: 1,
    colorStops: [
      { offset: 0, color: hexToRgba(hex, from) },
      { offset: 1, color: hexToRgba(hex, 0) },
    ],
  }
}

// 面板头摘要：近 7 天合计与环比（前 7 天；前一周为 0 时不显示百分比）
function TrendSummary({ query }: { query: QueryLike<DashboardTrends> }) {
  const t = query.data
  if (!t) return null
  const sum = (points: TrendPoint[]) => points.reduce((acc, p) => acc + p.count, 0)
  const dep = sum(t.deployments.slice(-7))
  const bld = sum(t.builds.slice(-7))
  const depPrev = sum(t.deployments.slice(0, -7))
  const bldPrev = sum(t.builds.slice(0, -7))
  const pct = (cur: number, prev: number) =>
    prev > 0 ? Math.round(((cur - prev) / prev) * 100) : null
  const depPct = pct(dep, depPrev)
  const bldPct = pct(bld, bldPrev)
  return (
    <span className="ud-trend-summary">
      <span>
        部署 <b>{dep}</b>
        {depPct !== null && (
          <em className={depPct >= 0 ? 'ud-trend-up' : 'ud-trend-down'}>
            {depPct >= 0 ? '+' : ''}
            {depPct}%
          </em>
        )}
      </span>
      <span>
        构建 <b>{bld}</b>
        {bldPct !== null && (
          <em className={bldPct >= 0 ? 'ud-trend-up' : 'ud-trend-down'}>
            {bldPct >= 0 ? '+' : ''}
            {bldPct}%
          </em>
        )}
      </span>
    </span>
  )
}

function TrendChart({ query }: { query: QueryLike<DashboardTrends> }) {
  const chartRef = useRef<HTMLDivElement>(null)
  const chartInstance = useRef<echarts.ECharts | null>(null)
  const trends = query.data

  // DOM 容器常驻（不随 loading 卸载），挂载后即初始化图表实例：
  // 若在 isLoading 分支才渲染容器，初始化 effect（空依赖）将错过挂载时机，
  // 数据到达后实例仍为 null，setOption 不会执行 → 首载空白。
  // 卸载时移除 resize 监听并销毁实例，防止内存泄漏
  useEffect(() => {
    if (!chartRef.current) return
    chartInstance.current = echarts.init(chartRef.current, 'ud')
    const onResize = () => chartInstance.current?.resize()
    window.addEventListener('resize', onResize)
    return () => {
      window.removeEventListener('resize', onResize)
      chartInstance.current?.dispose()
      chartInstance.current = null
    }
  }, [])

  // 初始化与 setOption 解耦：API 趋势数据就绪后再渲染（含后续每次刷新）。
  // 数据取 14 天，图表仅展示最近 7 天（前一周用于面板头环比）
  useEffect(() => {
    if (!chartInstance.current || !trends) return
    const dates = trends.deployments.slice(-7).map((p) => p.date.slice(5))
    chartInstance.current.setOption({
      tooltip: { trigger: 'axis' },
      legend: {
        data: ['部署', '构建'],
        top: 0,
        right: 0,
        textStyle: { color: ui.textSecondary },
      },
      grid: { left: 40, right: 16, top: 32, bottom: 24 },
      xAxis: {
        type: 'category',
        data: dates,
        boundaryGap: false,
        axisLabel: { interval: Math.max(0, Math.ceil(dates.length / 10) - 1) },
      },
      yAxis: {
        type: 'value',
        minInterval: 1,
      },
      series: [
        {
          name: '部署',
          type: 'line',
          smooth: true,
          data: trends.deployments.slice(-7).map((p) => p.count),
          itemStyle: { color: colors.primary },
          lineStyle: { color: colors.primary },
          areaStyle: fadeArea(colors.primary),
        },
        {
          name: '构建',
          type: 'line',
          smooth: true,
          data: trends.builds.slice(-7).map((p) => p.count),
          itemStyle: { color: colors.success },
          lineStyle: { color: colors.success },
          areaStyle: fadeArea(colors.success),
        },
      ],
    })
  }, [trends])

  return (
    <div className="ud-trend-chart">
      <div ref={chartRef} style={{ height: 260, opacity: query.isLoading ? 0.35 : 1 }} />
      {!query.isLoading &&
        trends &&
        [...trends.deployments, ...trends.builds].every((point) => point.count === 0) && (
          <div className="ud-trend-empty">
            <FileTextOutlined />
            <span>暂无部署与构建活动</span>
          </div>
        )}
      {query.isLoading && (
        <Spin
          style={{
            position: 'absolute',
            top: '50%',
            left: '50%',
            transform: 'translate(-50%, -50%)',
          }}
        />
      )}
    </div>
  )
}

function DoraChart({ dora, loading }: { dora?: DoraSummary; loading: boolean }) {
  const chartRef = useRef<HTMLDivElement>(null)
  const chartInstance = useRef<echarts.ECharts | null>(null)

  // 与 TrendChart 相同的容器常驻初始化模式，避免首载空白与内存泄漏
  useEffect(() => {
    if (!chartRef.current) return
    chartInstance.current = echarts.init(chartRef.current, 'ud')
    const onResize = () => chartInstance.current?.resize()
    window.addEventListener('resize', onResize)
    return () => {
      window.removeEventListener('resize', onResize)
      chartInstance.current?.dispose()
      chartInstance.current = null
    }
  }, [])

  useEffect(() => {
    if (!chartInstance.current || !dora) return
    const dates = dora.daily.map((p) => p.date.slice(5))
    chartInstance.current.setOption({
      tooltip: { trigger: 'axis' },
      legend: {
        data: ['成功部署', '失败部署'],
        top: 0,
        left: 'center',
        icon: 'circle',
        textStyle: { color: ui.textSecondary },
      },
      grid: { left: 40, right: 16, top: 32, bottom: 24 },
      xAxis: {
        type: 'category',
        data: dates,
        axisLabel: { interval: 1 },
      },
      yAxis: {
        type: 'value',
        minInterval: 1,
      },
      series: [
        {
          name: '成功部署',
          type: 'bar',
          stack: 'dora',
          data: dora.daily.map((p) => p.deployments),
          itemStyle: { color: colors.success, borderRadius: [3, 3, 0, 0] },
        },
        {
          name: '失败部署',
          type: 'bar',
          stack: 'dora',
          data: dora.daily.map((p) => p.failures),
          itemStyle: { color: colors.error, borderRadius: [3, 3, 0, 0] },
        },
      ],
    })
  }, [dora])

  const empty =
    !loading && !!dora && dora.daily.every((p) => p.deployments === 0 && p.failures === 0)

  return (
    <div className="ud-dora-chart">
      <div ref={chartRef} style={{ height: 260, opacity: loading ? 0.35 : 1 }} />
      {empty && (
        <div className="ud-trend-empty">
          <FileTextOutlined />
          <span>近 30 天暂无部署记录</span>
        </div>
      )}
      {loading && (
        <Spin
          style={{
            position: 'absolute',
            top: '50%',
            left: '50%',
            transform: 'translate(-50%, -50%)',
          }}
        />
      )}
    </div>
  )
}

function ActivityTimeline({
  items,
  loading,
  onSelect,
}: {
  items?: DashboardActivity[]
  loading: boolean
  onSelect: (item: DashboardActivity) => void
}) {
  const [filter, setFilter] = useState<'all' | 'deploy' | 'build' | 'failed'>('all')
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const all = useMemo(
    () =>
      [...(items ?? [])]
        .sort((a, b) => dayjs(b.created_at).valueOf() - dayjs(a.created_at).valueOf())
        .slice(0, 20),
    [items],
  )
  const list = useMemo(() => {
    if (filter === 'failed') return all.filter((i) => i.status === 'failed' || i.status === 'aborted')
    if (filter === 'deploy') return all.filter((i) => i.type === 'deployment')
    if (filter === 'build') return all.filter((i) => i.type === 'build')
    return all
  }, [all, filter])
  // 状态分布微条：近 20 条按 成功/失败(含中止回滚)/进行中(含排队已批准)/待审批 分组
  const dist = useMemo(() => {
    const groups = { success: 0, failed: 0, running: 0, approval: 0 }
    for (const i of all) {
      if (i.status === 'success') groups.success++
      else if (['failed', 'aborted', 'rollback'].includes(i.status)) groups.failed++
      else if (i.status === 'pending_approval') groups.approval++
      else groups.running++
    }
    return groups
  }, [all])
  const [page, setPage] = useState(1)
  const currentPage = Math.min(page, Math.max(1, Math.ceil(list.length / 10)))

  if (loading) {
    return <Skeleton active paragraph={{ rows: 5 }} title={false} />
  }
  if (all.length === 0) {
    return <EmptyState description="暂无活动记录" />
  }
  const toggleExpand = (id: string) => {
    setExpanded((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }
  const isFailed = (status: string) => status === 'failed' || status === 'aborted'

  return (
    <>
      <div className="ud-act-toolbar">
        <Tooltip
          title={`成功 ${dist.success} · 失败 ${dist.failed} · 进行中 ${dist.running} · 待审批 ${dist.approval}`}
        >
          <span className="ud-act-segbar" role="img" aria-label="活动状态分布">
            {(['success', 'failed', 'running', 'approval'] as const).map((key) =>
              dist[key] > 0 ? (
                <i
                  key={key}
                  className={`ud-act-seg-${key}`}
                  style={{ width: `${(dist[key] / all.length) * 100}%` }}
                />
              ) : null,
            )}
          </span>
        </Tooltip>
        <Segmented
          size="small"
          options={[
            { label: '全部', value: 'all' },
            { label: '部署', value: 'deploy' },
            { label: '构建', value: 'build' },
            { label: '仅失败', value: 'failed' },
          ]}
          value={filter}
          onChange={(v) => {
            setFilter(v as 'all' | 'deploy' | 'build' | 'failed')
            setPage(1)
            setExpanded(new Set())
          }}
        />
      </div>
      {list.length === 0 ? (
        <EmptyState description="没有失败的活动记录" />
      ) : (
        <div className="ud-act-list">
          {list.slice((currentPage - 1) * 10, currentPage * 10).map((item) => {
            const meta = activityStatusMeta[item.status] ?? {
              tone: 'neutral' as PillTone,
              text: item.status,
            }
            const isBuild = item.type === 'build'
            const verb = isBuild ? '构建' : '部署'
            const target = item.image_tag
              ? `${item.application_name} ${item.image_tag}${item.environment ? ` → ${item.environment}` : ''}`
              : `${item.application_name}${item.build_number ? ` #${item.build_number}` : ''}`
            const expandable = isFailed(item.status)
            const open = expanded.has(item.id)
            return (
              <div key={item.id} className="ud-act-item">
                <span
                  className="ud-act-dot"
                  style={{ background: toneHex[meta.tone] }}
                  aria-hidden="true"
                />
                <span
                  className="ud-clickable"
                  style={{ cursor: 'pointer' }}
                  onClick={() => onSelect(item)}
                  role="button"
                  tabIndex={0}
                  onKeyDown={(e) => e.key === 'Enter' && onSelect(item)}
                >
                  <Typography.Text strong>{item.operator}</Typography.Text> {verb}{' '}
                  <Typography.Text code className="ud-mono">
                    {target}
                  </Typography.Text>{' '}
                  <StatusPill tone={meta.tone} pulsing={meta.tone === 'running'}>
                    {meta.text}
                  </StatusPill>{' '}
                  {item.duration_seconds !== null && (
                    <Typography.Text type="secondary" className="ud-mono">
                      {formatDuration(item.duration_seconds)}
                    </Typography.Text>
                  )}
                  <Typography.Text type="secondary" style={{ marginLeft: 8, fontSize: 12 }}>
                    <RelativeTime value={item.created_at} />
                  </Typography.Text>
                </span>
                {expandable && (
                  <button
                    type="button"
                    className={`ud-act-toggle${open ? ' ud-act-toggle-open' : ''}`}
                    aria-label={open ? '收起错误简报' : '展开错误简报'}
                    aria-expanded={open}
                    onClick={() => toggleExpand(item.id)}
                  >
                    <DownOutlined style={{ fontSize: 11 }} />
                  </button>
                )}
                {expandable && open && (
                  <div className="ud-act-error" role="note">
                    <CloseCircleOutlined aria-hidden="true" />
                    <span>{item.error_summary || '暂无错误简报，可在详情页查看完整日志'}</span>
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}
      <div className="ud-act-foot">
        <Typography.Text type="secondary" className="ud-act-count">
          {filter === 'failed'
            ? `${list.length} 条失败记录，每页 10 条`
            : filter === 'all'
              ? `最近 ${all.length} 条活动，每页 10 条`
              : `${list.length} 条${filter === 'deploy' ? '部署' : '构建'}记录，每页 10 条`}
        </Typography.Text>
        {list.length > 10 && (
          <Pagination
            current={currentPage}
            pageSize={10}
            total={list.length}
            onChange={setPage}
            showSizeChanger={false}
            style={{ display: 'flex', flexWrap: 'wrap' }}
          />
        )}
      </div>
    </>
  )
}
