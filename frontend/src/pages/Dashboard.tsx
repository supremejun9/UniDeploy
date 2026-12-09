import { useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { echarts, ensureUdChartTheme, chartThemeName } from '../theme/echartsTheme'
import type { ChartThemeMode } from '../theme/echartsTheme'
import {
  AlertOutlined,
  ArrowRightOutlined,
  BarChartOutlined,
  BuildOutlined,
  CheckCircleOutlined,
  ClockCircleOutlined,
  CloudServerOutlined,
  FileTextOutlined,
  FundOutlined,
  HistoryOutlined,
  InfoCircleOutlined,
  ReloadOutlined,
  RocketOutlined,
  SwapOutlined,
} from '@ant-design/icons'
import {
  Button,
  Popover,
  Segmented,
  Skeleton,
  Spin,
  Switch,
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
import { listDeployments } from '../api/deployments'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'
import { PERM, hasPerm } from '../auth/permissions'
import ResourceUsageCard from '../components/dashboard/ResourceUsageCard'
import { formatDuration } from '../utils/format'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import EmptyState from '../components/EmptyState'
import RelativeTime from '../components/ui/RelativeTime'
import Reveal from '../components/ui/Reveal'
import StatusPill from '../components/ui/StatusPill'
import type { PillTone } from '../components/ui/StatusPill'
import { ACTIVITY_STATUS_META } from '../components/ui/statusMeta'
import { chartTheme, colors } from '../theme/tokens'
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
const POLL_FALLBACK_MS = 60000
const FAILURE_RATE_ALERT = 0.15

// ============================================================
// 主组件
// ============================================================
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
  const doraQuery = useQuery({
    queryKey: ['dashboard-dora'],
    queryFn: () => getDashboardDora(30),
  })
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

  const [manualRefreshing, setManualRefreshing] = useState(false)
  const refreshAll = async () => {
    setManualRefreshing(true)
    try {
      await Promise.all([
        overviewQuery.refetch(),
        trendsQuery.refetch(),
        environmentsQuery.refetch(),
        activityQuery.refetch(),
        resourcesQuery.refetch(),
        doraQuery.refetch(),
      ])
    } finally {
      setManualRefreshing(false)
    }
  }

  const envs = environmentsQuery.data ?? []
  const unhealthyCount = envs.filter((e) => e.cluster_status === 'unhealthy').length

  // 空平台判定：概览与环境均已加载、且尚无任何应用时进入引导态；
  // 若已存在环境（有集群无应用），引导与常规面板并存，不丢弃环境健康信息。
  const overviewLoaded = !!overviewQuery.data && !overviewQuery.isLoading
  const hasApp = (overviewQuery.data?.total_applications ?? 0) > 0
  const hasEnv = envs.length > 0
  const showOnboard = overviewLoaded && !environmentsQuery.isLoading && !hasApp
  const fullyFresh = showOnboard && !hasEnv
  const hasQueryError = overviewQuery.isError || environmentsQuery.isError

  return (
    <div className="ud-dashboard">
      <PageHeader
        title="运营仪表盘"
        subtitle="全环境发布状态与交付效能一览"
        extra={
          <div className="ud-dashboard-refresh">
            <span className="ud-chip-live">
              <span className="ud-chip-live-dot" />
              实时同步 · {POLL_FALLBACK_MS / 1000}s 兜底
            </span>
            <Switch
              size="small"
              aria-label="自动刷新"
              checked={autoRefresh}
              onChange={setAutoRefresh}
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
          </div>
        }
      />

      {/* 查询失败：明确提示 + 一键重试，避免面板只剩「--」看起来像坏了 */}
      {hasQueryError && (
        <div className="ud-dash-error" role="alert">
          <span className="ud-dash-error-text">部分数据加载失败，请检查后端连接后重试。</span>
          <Button size="small" loading={manualRefreshing} onClick={refreshAll}>
            重试
          </Button>
        </div>
      )}

      {/* 空数据引导：无应用时展示三步上手清单，避免仪表盘落成一张空白面板 */}
      {showOnboard && <OnboardingGuide hasEnv={hasEnv} onNavigate={navigate} />}

      {!fullyFresh && (
        <>
          {/* Hero —— 全宽视觉核 */}
          <DashboardHero
        environments={environmentsQuery.data}
        unhealthyCount={unhealthyCount}
        runningCount={runningCountQuery.data}
        pendingCount={canViewApprovals ? pendingCountQuery.data : null}
        successRate={overviewQuery.data?.deployment_success_rate}
        latestActivityAt={activityQuery.data
          ?.map((i) => i.created_at)
          .sort((a, b) => (a < b ? -1 : 1))
          .pop()}
      />

      {/* KPI strip —— 4 格 */}
      <KpiStrip overview={overviewQuery.data} />

      {/* Main grid：趋势 + 环境 */}
      <div className="ud-dashboard-main">
        <Reveal delay={120}>
          <GlassCard
            title={
              <PanelTitle icon={<BarChartOutlined />}>近 7 天 部署 / 构建趋势</PanelTitle>
            }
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

      {/* Bottom grid：DORA + 活动流（span 2） */}
      <div className="ud-dashboard-bottom">
        <Reveal delay={240}>
          <GlassCard
            title={
              <PanelTitle icon={<FundOutlined />}>
                DORA 指标
                <span className="ud-chip-base" style={{ marginLeft: 8 }}>近 30 天</span>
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
            <DoraPanel dora={doraQuery.data} />
          </GlassCard>
        </Reveal>
        <Reveal delay={300}>
          <GlassCard title={<PanelTitle icon={<HistoryOutlined />}>活动流</PanelTitle>}>
            <ActivityStream
              items={activityQuery.data}
              loading={activityQuery.isLoading}
              onSelect={(item) => navigate(item.detail_url)}
            />
          </GlassCard>
        </Reveal>
      </div>
        </>
      )}
    </div>
  )
}

// ============================================================
// 空平台引导 —— 三步上手清单（无应用时的仪表盘骨架）
// ============================================================
const ONBOARD_STEPS = [
  {
    key: 'env',
    title: '连接第一个集群环境',
    desc: '配置 K8s 集群访问，为后续部署提供目标环境',
    cta: '环境管理',
    to: '/environments',
  },
  {
    key: 'app',
    title: '注册第一个应用',
    desc: '接入 Git 仓库与构建配置，纳管应用全生命周期',
    cta: '创建应用',
    to: '/applications',
  },
  {
    key: 'deploy',
    title: '发起第一次部署',
    desc: '选择镜像与目标环境，跑通从代码到集群的发布闭环',
    cta: '部署控制台',
    to: '/deployments',
  },
] as const

function OnboardingGuide({
  hasEnv,
  onNavigate,
}: {
  hasEnv: boolean
  onNavigate: (to: string) => void
}) {
  // 第 1 步是否完成取决于是否已有环境；应用/部署在前置未满足时标记为待办
  const doneMap: Record<string, boolean> = { env: hasEnv, app: false, deploy: false }
  const doneCount = Object.values(doneMap).filter(Boolean).length
  return (
    <div className="ud-onboard">
      <div className="ud-onboard-head">
        <div>
          <h2>开始使用 UniDeploy</h2>
          <p>按以下三步打通交付链路，完成后这里会呈现完整的发布大盘。</p>
        </div>
        <span className="ud-onboard-progress">{doneCount}/3 已完成</span>
      </div>
      <div className="ud-onboard-steps">
        {ONBOARD_STEPS.map((s, i) => {
          const done = doneMap[s.key]
          return (
            <button
              key={s.key}
              type="button"
              className={`ud-onboard-step${done ? ' is-done' : ''}`}
              onClick={() => onNavigate(s.to)}
            >
              <span className="ud-onboard-index" aria-hidden="true">
                {done ? <CheckCircleOutlined /> : i + 1}
              </span>
              <span className="ud-onboard-copy">
                <strong>{s.title}</strong>
                <small>{s.desc}</small>
              </span>
              <span className="ud-onboard-cta">
                {s.cta}
                <ArrowRightOutlined />
              </span>
            </button>
          )
        })}
      </div>
    </div>
  )
}

// ============================================================
// 公共 helpers / types
// ============================================================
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

type DoraGradeTone = 'elite' | 'high' | 'medium' | 'low'

function doraGrade(
  metric: 'freq' | 'lead' | 'mttr' | 'cfr',
  value: number,
): { tone: DoraGradeTone; text: string } {
  // 中文档位：LOW 直接用于「变更失败率」时容易被读成「失败率低 = 好」，
  // 改为「待改进」等可读档位，避免语义反向（审查 B5 / 设计项 2）
  if (metric === 'freq') {
    if (value >= 1) return { tone: 'elite', text: '精英' }
    if (value >= 1 / 7) return { tone: 'high', text: '高效' }
    if (value >= 1 / 30) return { tone: 'medium', text: '中等' }
    return { tone: 'low', text: '待改进' }
  }
  const thresholds: Record<'lead' | 'mttr' | 'cfr', number[]> = {
    lead: [3600, 86400, 604800],
    mttr: [3600, 86400, 604800],
    cfr: [0.05, 0.1, 0.15],
  }
  const [eliteMax, highMax, mediumMax] = thresholds[metric]
  if (value < eliteMax) return { tone: 'elite', text: '精英' }
  if (value < highMax) return { tone: 'high', text: '高效' }
  if (value < mediumMax) return { tone: 'medium', text: '中等' }
  return { tone: 'low', text: '待改进' }
}

// ============================================================
// HERO —— 全宽视觉核
// ============================================================
function DashboardHero({
  environments,
  unhealthyCount,
  runningCount,
  pendingCount,
  successRate,
  latestActivityAt,
}: {
  environments?: EnvironmentHealth[]
  unhealthyCount: number
  runningCount?: number
  pendingCount?: number | null
  successRate?: number | null
  latestActivityAt?: string
}) {
  const envs = environments ?? []
  const healthyCount = envs.filter((e) => e.cluster_status === 'healthy').length
  const totalPods = envs.reduce((sum, e) => sum + e.total_pods, 0)
  // 部署成功率低于阈值也是「需关注」信号：避免「平台运行正常」与红色成功率同屏矛盾（设计项 1）
  const lowSuccess = successRate != null && successRate < 90
  const envAlert = unhealthyCount > 0
  const alert = envAlert || lowSuccess
  const allOk = !alert && envs.length > 0
  const stateText = envAlert
    ? `${unhealthyCount} 个环境异常 · 需要关注`
    : lowSuccess
      ? '部署成功率低于阈值 · 需要关注'
      : allOk
        ? '平台运行正常'
        : '等待环境数据'
  const stateSub = envAlert
    ? '部分 pods 未就绪，建议优先处理'
    : lowSuccess
      ? `${envs.length} 集群健康，但累计部署成功率 ${successRate}%，低于 90% 阈值`
      : allOk
        ? `${envs.length} 集群健康 · 所有 pods Ready`
        : '环境数据加载中'

  return (
    <section className={`ud-hero${alert ? ' ud-hero-alert' : allOk ? ' ud-hero-success' : ''}`}>
      <div className="ud-hero-row">
        <div className="ud-hero-icon">
          {alert ? (
            <AlertOutlined />
          ) : allOk ? (
            <CheckCircleOutlined />
          ) : (
            <ClockCircleOutlined />
          )}
          <span className="ud-hero-pulse" aria-hidden="true" />
        </div>
        <div className="ud-hero-text">
          <span className="ud-hero-kicker">UniDeploy · Cloud Native</span>
          <h2>{stateText}</h2>
          <p>
            {stateSub}
            {latestActivityAt && (
              <>
                {' · '}最近部署 <RelativeTime value={latestActivityAt} />
              </>
            )}
          </p>
          <div className="ud-hero-tags">
            <span className="ud-hero-tag">
              <span className="ud-hero-tag-num">{pendingCount ?? '--'}</span>待审批
            </span>
            <span className="ud-hero-tag">
              <span className="ud-hero-tag-num">{runningCount ?? '--'}</span>进行中
            </span>
            <span className="ud-hero-tag">
              <span className="ud-hero-tag-num">{healthyCount}</span>健康环境
            </span>
            <span className="ud-hero-tag">
              <span className="ud-hero-tag-num">{totalPods}</span>Pods
            </span>
          </div>
        </div>
        <div className="ud-hero-metrics">
          <div className="ud-hero-metric">
            <div className={`ud-hero-big${envAlert ? ' er' : envs.length > 0 ? ' ok' : ''}`}>
              {envs.length > 0 ? unhealthyCount : '—'}
            </div>
            <div className="ud-hero-big-lb">异常环境</div>
          </div>
          <span className="ud-hero-sep" aria-hidden="true" />
          <div className="ud-hero-metric">
            <div className="ud-hero-big">{successRate != null ? `${successRate}%` : '—'}</div>
            <div className="ud-hero-big-lb">部署成功率（累计）</div>
            <div className={`ud-hero-big-dlt${successRate != null && successRate < 90 ? ' dn' : ' up'}`}>
              {successRate != null
                ? successRate < 90
                  ? '↓ 低于 90% 阈值'
                  : '↑ 在目标区间'
                : '—'}
            </div>
          </div>
        </div>
      </div>
    </section>
  )
}

// ============================================================
// KPI STRIP —— 合并 OverviewGroups 为 4 格
// ============================================================
function KpiStrip({ overview }: { overview?: DashboardOverview }) {
  const o = overview
  const kpis: {
    lb: string
    val: ReactNode
    suffix?: string
    dlt?: ReactNode
    tone?: 'default' | 'success' | 'warning' | 'error'
    icon: ReactNode
  }[] = [
    {
      lb: '应用总数',
      val: o?.total_applications ?? '--',
      dlt: <span className="ud-chip-base">全部应用</span>,
      icon: <RocketOutlined />,
    },
    {
      lb: '构建成功率',
      val: o?.build_success_rate != null ? o.build_success_rate : '—',
      suffix: '%',
      dlt: <span className="ud-chip-base">累计</span>,
      tone: o?.build_success_rate != null && o.build_success_rate >= 90 ? 'success' : 'warning',
      icon: <BuildOutlined />,
    },
    {
      // 与 DORA 的「变更失败率（近 30 天）」区分：此处是 overview 的累计部署失败率，
      // 避免同名指标两个不同窗口数值互相矛盾（B5）
      lb: '部署失败率',
      val: o?.deployment_success_rate != null ? (100 - o.deployment_success_rate).toFixed(1) : '—',
      suffix: '%',
      dlt: <span className="ud-chip-base">累计</span>,
      tone:
        o?.deployment_success_rate != null && o.deployment_success_rate < 90 ? 'error' : 'success',
      icon: <SwapOutlined />,
    },
    {
      lb: '平均部署耗时',
      val: o?.avg_deployment_duration != null ? formatDuration(o.avg_deployment_duration) : '--',
      dlt: <span className="ud-chip-base">近 30 天</span>,
      tone: 'default',
      icon: <ClockCircleOutlined />,
    },
  ]

  return (
    <Reveal>
      <div className="ud-kpi-strip">
        {kpis.map((k, i) => (
          <div
            key={k.lb}
            className={`ud-kpi ud-kpi-${k.tone ?? 'default'}`}
            style={{ animationDelay: `${i * 60}ms` }}
          >
            <span className="ud-kpi-topline" aria-hidden="true" />
            <div className="ud-kpi-lb">
              <span>{k.lb}</span>
              <span className="ud-kpi-ic">{k.icon}</span>
            </div>
            <div className="ud-kpi-val-row">
              <span className="ud-kpi-val" data-testid="stat-value">
                {k.val}
              </span>
              {k.suffix && <span className="ud-kpi-unit">{k.suffix}</span>}
            </div>
            {k.dlt && <div className="ud-kpi-dlt">{k.dlt}</div>}
          </div>
        ))}
      </div>
    </Reveal>
  )
}

// ============================================================
// 环境健康 —— 3-col 紧凑网格 + pulse dot
// ============================================================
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
        <div className="ud-env-grid">
          {envs.map((env) => {
            const tone =
              env.cluster_status === 'healthy'
                ? 'success'
                : env.cluster_status === 'unhealthy'
                  ? 'error'
                  : 'neutral'
            return (
              <div
                key={env.environment}
                className={`ud-env${tone === 'error' ? ' ud-env-bad' : tone === 'neutral' ? ' ud-env-warn' : ''}`}
              >
                <div className="ud-env-row">
                  <span className="ud-env-name">{env.environment}</span>
                  <span className={`ud-env-dot ud-env-dot-${tone}`} aria-hidden="true" />
                </div>
                <div className="ud-env-tag">
                  {env.cluster_status === 'healthy' ? (
                    <span className="ud-env-tag-s">健康</span>
                  ) : env.cluster_status === 'unhealthy' ? (
                    <span className="ud-env-tag-s ud-env-tag-s-bad">
                      异常{env.degraded_apps > 0 ? ` · ${env.degraded_apps} 降级` : ''}
                    </span>
                  ) : (
                    <span className="ud-env-tag-s">未知</span>
                  )}{' '}
                  · {env.total_pods} pods · 24h {env.deployments_last_24h}
                </div>
              </div>
            )
          })}
        </div>
      )}
      {envs.length > 0 && (
        <div className="ud-env-summary">
          <div>
            <div className="ud-env-sum-lbl">24h 总部署</div>
            <div className="ud-env-sum-val">
              {envs.reduce((s, e) => s + e.deployments_last_24h, 0)}
            </div>
          </div>
          <div>
            <div className="ud-env-sum-lbl">Pods 总数</div>
            <div className="ud-env-sum-val">
              {envs.reduce((s, e) => s + e.total_pods, 0)}
            </div>
          </div>
          <div>
            <div className="ud-env-sum-lbl">异常集群</div>
            <div className="ud-env-sum-val ud-env-sum-bad">
              {envs.filter((e) => e.cluster_status === 'unhealthy').length}
            </div>
          </div>
        </div>
      )}
      <ResourceUsageCard query={resources} />
    </>
  )
}

// ============================================================
// DORA —— radial gauge + 2x2 metrics
// ============================================================
function DoraPanel({ dora }: { dora?: DoraSummary }) {
  const totalDeps = dora?.daily.reduce((sum, p) => sum + p.deployments, 0) ?? 0
  const totalFails = dora?.daily.reduce((sum, p) => sum + p.failures, 0) ?? 0
  // 变更失败率分母是 success + failed，样本量必须按两者之和判断
  const sampleTotal = totalDeps + totalFails
  const CFR_MIN_SAMPLE = 10
  const LEAD_MIN_SAMPLE = 5
  const freqGrade = dora && totalDeps >= LEAD_MIN_SAMPLE ? doraGrade('freq', dora.deployment_frequency) : null
  const leadGrade =
    dora?.lead_time_seconds != null && totalDeps >= LEAD_MIN_SAMPLE
      ? doraGrade('lead', dora.lead_time_seconds)
      : null
  const mttrGrade = dora?.mttr_seconds != null ? doraGrade('mttr', dora.mttr_seconds) : null
  const cfrSampled = sampleTotal >= CFR_MIN_SAMPLE
  const cfrGrade = dora && cfrSampled ? doraGrade('cfr', dora.change_failure_rate) : null
  const failureAlert = cfrSampled && (dora?.change_failure_rate ?? 0) > FAILURE_RATE_ALERT

  // 综合评级：elite=4, high=3, medium=2, low=1，取平均向下取整
  const allGrades = [freqGrade, leadGrade, mttrGrade, cfrGrade].filter(
    (g): g is NonNullable<typeof g> => g != null,
  )
  const hasAnyGrade = allGrades.length > 0
  const toneScore: Record<DoraGradeTone, number> = { elite: 4, high: 3, medium: 2, low: 1 }
  const avgScore = hasAnyGrade
    ? allGrades.reduce((s, g) => s + toneScore[g.tone], 0) / allGrades.length
    : 0
  const overallTone: DoraGradeTone =
    avgScore >= 3.75 ? 'elite' : avgScore >= 2.75 ? 'high' : avgScore >= 1.75 ? 'medium' : 'low'
  const overallLabel = !hasAnyGrade
    ? '—'
    : overallTone === 'elite'
      ? 'A+'
      : overallTone === 'high'
        ? 'B+'
        : overallTone === 'medium'
          ? 'C'
          : 'D'
  // gauge percent：映射 tone 到 0~1 (elite=0.9, high=0.7, medium=0.5, low=0.3)；无评级时留空环
  const gaugePct = !hasAnyGrade
    ? 0
    : overallTone === 'elite'
      ? 0.9
      : overallTone === 'high'
        ? 0.7
        : overallTone === 'medium'
          ? 0.5
          : 0.3

  const metricRow = (
    label: string,
    value: ReactNode,
    unit?: string,
    grade: { tone: DoraGradeTone; text: string } | null = null,
    pct: number = 0,
    barTone: 'ok' | 'warn' = 'ok',
  ) => (
    <div className={`ud-dora-item${failureAlert && label === '变更失败率' ? ' ud-dora-item-alert' : ''}`}>
      <span className="ud-dora-item-lb">
        <span>{label}</span>
        {grade && <span className={`ud-dora-grade ud-dora-grade-${grade.tone}`}>{grade.text}</span>}
      </span>
      <span className="ud-dora-item-val">
        {value}
        {unit && <span className="ud-dora-item-unit">{unit}</span>}
      </span>
      {pct > 0 && (
        <div className={`ud-dora-item-bar${barTone === 'warn' ? ' ud-dora-item-bar-warn' : ''}`}>
          <span style={{ width: `${Math.min(100, pct)}%` }} />
        </div>
      )}
    </div>
  )

  // 无成功部署时把原因写清楚，避免四个破折号被误读为功能异常
  const summaryText = !dora
    ? '统计数据加载中'
    : totalDeps === 0 && totalFails > 0
      ? `近 30 天无成功部署（${totalFails} 次失败），频率 / 前置时间 / MTTR 无法计算`
      : totalDeps === 0
        ? '统计窗口内暂无部署记录'
        : hasAnyGrade
          ? `4 项指标中 ${allGrades.filter((g) => g.tone === 'elite').length} 项精英，${
              allGrades.filter((g) => g.tone === 'high').length
            } 项高效${totalDeps < LEAD_MIN_SAMPLE ? ` · 样本不足 ${LEAD_MIN_SAMPLE} 次` : ''}`
          : `样本 ${sampleTotal} 次，不足以评级`

  return (
    <>
      <div className="ud-dora-top">
        <RadialGauge pct={gaugePct} label={overallLabel} tone={overallTone} />
        <div className="ud-dora-overall">
          <h4>DORA 综合评分</h4>
          <p>{summaryText}</p>
          <ul>
            {freqGrade && <li className="ud-dora-tag-ok">部署频率 {freqGrade.text}</li>}
            {leadGrade && <li className="ud-dora-tag-ok">前置时间 {leadGrade.text}</li>}
            {mttrGrade && <li className="ud-dora-tag-ok">MTTR {mttrGrade.text}</li>}
            {cfrGrade && (
              <li className={cfrGrade.tone === 'low' ? 'ud-dora-tag-warn' : 'ud-dora-tag-ok'}>
                变更失败率 {cfrGrade.text}
              </li>
            )}
          </ul>
        </div>
      </div>
      <div className="ud-dora-grid">
        {metricRow(
          '部署频率',
          dora ? dora.deployment_frequency.toFixed(2) : '--',
          ' 次/天',
          freqGrade,
          freqGrade ? (freqGrade.tone === 'elite' ? 90 : freqGrade.tone === 'high' ? 70 : 40) : 0,
          'ok',
        )}
        {metricRow(
          '变更失败率',
          sampleTotal > 0 ? ((dora?.change_failure_rate ?? 0) * 100).toFixed(1) : '—',
          sampleTotal > 0 ? ' %' : undefined,
          cfrGrade,
          sampleTotal > 0
            ? Math.min(100, ((dora?.change_failure_rate ?? 0) / 0.2) * 100)
            : 0,
          failureAlert ? 'warn' : 'ok',
        )}
        {metricRow(
          'MTTR',
          dora?.mttr_seconds != null ? formatDuration(Math.round(dora.mttr_seconds)) : '--',
          undefined,
          mttrGrade,
          mttrGrade ? (mttrGrade.tone === 'elite' ? 90 : mttrGrade.tone === 'high' ? 70 : 40) : 0,
          'ok',
        )}
        {metricRow(
          '前置时间',
          dora?.lead_time_seconds != null ? formatDuration(Math.round(dora.lead_time_seconds)) : '--',
          undefined,
          leadGrade,
          leadGrade ? (leadGrade.tone === 'elite' ? 90 : leadGrade.tone === 'high' ? 70 : 40) : 0,
          'ok',
        )}
      </div>
    </>
  )
}

function RadialGauge({
  pct,
  label,
  tone,
}: {
  pct: number
  label: string
  tone: DoraGradeTone
}) {
  const C = 2 * Math.PI * 42
  const strokeDashoffset = C * (1 - pct)
  const stroke = tone === 'elite' ? colors.success : tone === 'high' ? colors.primary : tone === 'medium' ? colors.warning : colors.error
  return (
    <div className="ud-dora-gauge">
      <svg viewBox="0 0 100 100">
        <circle className="ud-dora-gauge-bg" cx="50" cy="50" r="42" />
        <circle
          className="ud-dora-gauge-fg"
          cx="50" cy="50" r="42"
          stroke={stroke}
          strokeDasharray={C}
          strokeDashoffset={strokeDashoffset}
        />
      </svg>
      <div className="ud-dora-gauge-inner">
        <span className="ud-dora-g">{label}</span>
        <span className="ud-dora-gl">综合评级</span>
      </div>
    </div>
  )
}

// ============================================================
// 活动流 —— compact stream，状态点带光晕
// ============================================================
function ActivityStream({
  items,
  loading,
  onSelect,
}: {
  items?: DashboardActivity[]
  loading: boolean
  onSelect: (item: DashboardActivity) => void
}) {
  const [filter, setFilter] = useState<'all' | 'failed' | 'running' | 'approval'>('all')
  const all = useMemo(
    () =>
      [...(items ?? [])]
        .sort((a, b) => dayjs(b.created_at).valueOf() - dayjs(a.created_at).valueOf())
        .slice(0, 20),
    [items],
  )
  const list = useMemo(() => {
    if (filter === 'failed') return all.filter((i) => i.status === 'failed' || i.status === 'aborted')
    if (filter === 'running')
      return all.filter((i) => ['running', 'pending', 'approved'].includes(i.status))
    if (filter === 'approval') return all.filter((i) => i.status === 'pending_approval')
    return all
  }, [all, filter])

  if (loading) return <Skeleton active paragraph={{ rows: 5 }} title={false} />
  if (all.length === 0) return <EmptyState description="暂无活动记录" />

  return (
    <>
      <div className="ud-act-filters">
        <Segmented
          size="small"
          options={[
            { label: '全部', value: 'all' },
            { label: '失败', value: 'failed' },
            { label: '运行中', value: 'running' },
            { label: '待审批', value: 'approval' },
          ]}
          value={filter}
          onChange={(v) => setFilter(v as typeof filter)}
        />
      </div>
      {list.length === 0 ? (
        <EmptyState description="没有匹配的活动记录" />
      ) : (
        <div className="ud-stream">
          {list.slice(0, 10).map((item) => {
            const meta = ACTIVITY_STATUS_META[item.status] ?? {
              tone: 'neutral' as PillTone,
              text: item.status,
            }
            const toneClass =
              meta.tone === 'success'
                ? 'ok'
                : meta.tone === 'error'
                  ? 'fail'
                  : meta.tone === 'running'
                    ? 'run'
                    : meta.tone === 'warning'
                      ? 'wait'
                      : 'ok'
            const isBuild = item.type === 'build'
            const verb = isBuild ? '构建' : '部署'
            return (
              <div
                key={item.id}
                className="ud-stream-item"
                onClick={() => onSelect(item)}
                role="button"
                tabIndex={0}
                onKeyDown={(e) => e.key === 'Enter' && onSelect(item)}
              >
                <span className={`ud-stream-dot ud-stream-dot-${toneClass}`} aria-hidden="true" />
                <div className="ud-stream-body">
                  <div className="ud-stream-title">
                    <span className="ud-stream-app">{item.application_name}</span> {verb}{' '}
                    {item.image_tag || (item.build_number ? `#${item.build_number}` : '')}{' '}
                    <StatusPill tone={meta.tone} pulsing={meta.tone === 'running'}>
                      {meta.text}
                    </StatusPill>
                  </div>
                  <div className="ud-stream-meta">
                    {item.environment && `${item.environment} · `}
                    {item.operator}
                    {item.duration_seconds != null && ` · ${formatDuration(item.duration_seconds)}`}
                  </div>
                </div>
                <span className="ud-stream-when">
                  <RelativeTime value={item.created_at} />
                </span>
              </div>
            )
          })}
        </div>
      )}
    </>
  )
}

// ============================================================
// 趋势图 —— eCharts
// ============================================================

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
        部署 <b>{dep}</b> 次
        {depPct !== null && (
          <>
            {' · '}
            <em className={depPct >= 0 ? 'ud-trend-up' : 'ud-trend-down'}>
              {depPct >= 0 ? '+' : ''}{depPct}%
            </em>
          </>
        )}
      </span>
      <span>
        构建 <b>{bld}</b> 次
        {bldPct !== null && (
          <>
            {' · '}
            <em className={bldPct >= 0 ? 'ud-trend-up' : 'ud-trend-down'}>
              {bldPct >= 0 ? '+' : ''}{bldPct}%
            </em>
          </>
        )}
      </span>
    </span>
  )
}

function TrendChart({ query }: { query: QueryLike<DashboardTrends> }) {
  const chartRef = useRef<HTMLDivElement>(null)
  const chartInstance = useRef<echarts.ECharts | null>(null)
  const trends = query.data
  // 跟随系统时取解析后的实际配色，canvas 主题才会随系统深色切换
  const mode = useThemeStore((s) => s.resolvedMode) as ChartThemeMode

  // 按当前主题 init：主题切换时 disposed 旧实例并用另一套主题重建（canvas 不随 CSS 变）
  useEffect(() => {
    if (!chartRef.current) return
    ensureUdChartTheme(mode)
    const instance = echarts.init(chartRef.current, chartThemeName(mode))
    chartInstance.current = instance
    const onResize = () => instance.resize()
    const ro = new ResizeObserver(onResize)
    ro.observe(chartRef.current)
    window.addEventListener('resize', onResize)
    return () => {
      ro.disconnect()
      window.removeEventListener('resize', onResize)
      instance.dispose()
      chartInstance.current = null
    }
  }, [mode])

  useEffect(() => {
    if (!chartInstance.current || !trends) return
    const dark = mode === 'dark'
    // 图表系列/网格色统一取 tokens 的单一来源，避免页面内散落 hex
    const palette = chartTheme[dark ? 'dark' : 'light']
    const depPoints = trends.deployments.slice(-7)
    const bldPoints = trends.builds.slice(-7)
    const dates = depPoints.map((p) => p.date.slice(5))
    // 全 0 时不画平线：清空 series，交给空态插图（避免图线与空态文案重叠）
    const isEmpty = [...depPoints, ...bldPoints].every((p) => p.count === 0)
    chartInstance.current.setOption({
      // tooltip / 轴字色 / 网格线色统一由 'ud' 主题提供（canvas 不吃 CSS 变量）
      legend: {
        data: ['部署', '构建'],
        top: 0,
        right: 0,
        icon: 'circle',
        itemWidth: 8,
        itemHeight: 8,
        itemGap: 18,
      },
      grid: { left: 34, right: 10, top: 34, bottom: 22 },
      tooltip: { trigger: 'axis', axisPointer: { type: 'shadow' } },
      xAxis: {
        type: 'category',
        data: dates,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: {
          fontSize: 11,
          margin: 12,
          interval: Math.max(0, Math.ceil(dates.length / 10) - 1),
        },
      },
      yAxis: {
        type: 'value',
        minInterval: 1,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: { fontSize: 11 },
        splitLine: { lineStyle: { color: palette.splitLine, type: 'dashed' } },
      },
      series: [
        {
          name: '部署',
          type: 'bar',
          barWidth: 7,
          data: isEmpty ? [] : depPoints.map((p) => p.count),
          itemStyle: { color: palette.series[0], borderRadius: [3, 3, 0, 0] },
        },
        {
          name: '构建',
          type: 'bar',
          barWidth: 7,
          barGap: '30%',
          data: isEmpty ? [] : bldPoints.map((p) => p.count),
          itemStyle: { color: palette.series[1], borderRadius: [3, 3, 0, 0] },
        },
      ],
    })
  }, [trends, mode])

  const isEmpty =
    !!trends &&
    !query.isLoading &&
    [...trends.deployments, ...trends.builds].every((p) => p.count === 0)

  return (
    <div className="ud-trend-chart">
      <div ref={chartRef} style={{ flex: 1, minHeight: 200, opacity: query.isLoading ? 0.35 : 1 }} />
      {isEmpty && (
        <div className="ud-trend-empty">
          <span className="ud-trend-empty-ic">
            <FileTextOutlined />
          </span>
          <span className="ud-trend-empty-t">暂无部署与构建活动</span>
          <span className="ud-trend-empty-s">近 7 天还没有产生部署或构建记录</span>
        </div>
      )}
      {query.isLoading && (
        <Spin
          style={{ position: 'absolute', top: '50%', left: '50%', transform: 'translate(-50%, -50%)' }}
        />
      )}
    </div>
  )
}
