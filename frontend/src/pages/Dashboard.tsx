import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { echarts, ensureUdChartTheme } from '../theme/echartsTheme'
import type { ChartThemeMode } from '../theme/echartsTheme'
import {
  ArrowRightOutlined,
  CheckCircleOutlined,
  InfoCircleOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import { Button, Segmented, Skeleton, Switch } from 'antd'
import dayjs from 'dayjs'
import {
  getDashboardActivity,
  getDashboardDora,
  getDashboardDrift,
  getDashboardEnvironments,
  getDashboardFailureReasons,
  getDashboardHealth,
  getDashboardHeatmap,
  getDashboardOverview,
  getDashboardTrends,
} from '../api/dashboard'
import { listDeployments } from '../api/deployments'
import { useAuthStore } from '../stores/authStore'
import { useThemeStore } from '../stores/themeStore'
import { PERM, hasPerm } from '../auth/permissions'
import { formatDuration } from '../utils/format'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import EmptyState from '../components/EmptyState'
import RelativeTime from '../components/ui/RelativeTime'
import Reveal from '../components/ui/Reveal'
import StatusPill from '../components/ui/StatusPill'
import type { PillTone } from '../components/ui/StatusPill'
import { ACTIVITY_STATUS_META } from '../components/ui/statusMeta'
import { chartTheme } from '../theme/tokens'
import type {
  DashboardActivity,
  DashboardHealth,
  DashboardOverview,
  DashboardTrends,
  DoraSummary,
  EnvironmentHealth,
  FailureReasonsResult,
  HeatCell,
  HeatmapResult,
  HealthDimension,
  TrendPoint,
} from '../types/dashboard'
import type { DeploymentRecord } from '../types/deployment'

ensureUdChartTheme()
const POLL_FALLBACK_MS = 60000
const FAILURE_RATE_ALERT = 0.15
const CFR_MIN_SAMPLE = 10
const LEAD_MIN_SAMPLE = 5
const APPROVAL_SLA_MS = 4 * 3600_000
const TREND_DAYS = 14

// ============================================================
// 主组件 —— 合并方案信息架构：
// statline → 交付健康度 / 交付趋势 / 需要你处理 / 环境状态 /
// 失败原因分布 / 发布时段 / 交付效能 / 最近部署
// ============================================================
export default function DashboardPage() {
  const navigate = useNavigate()
  const [autoRefresh, setAutoRefresh] = useState(true)
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const poll: { refetchInterval: number | false } = { refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false }

  const overviewQuery = useQuery({ queryKey: ['dashboard-overview'], queryFn: getDashboardOverview, ...poll })
  const trendsQuery = useQuery({
    queryKey: ['dashboard-trends-14d'],
    queryFn: () => getDashboardTrends(TREND_DAYS),
    ...poll,
  })
  const healthQuery = useQuery({ queryKey: ['dashboard-health'], queryFn: getDashboardHealth, ...poll })
  const environmentsQuery = useQuery({
    queryKey: ['dashboard-environments'],
    queryFn: getDashboardEnvironments,
    ...poll,
  })
  const activityQuery = useQuery({ queryKey: ['dashboard-activity'], queryFn: getDashboardActivity, ...poll })
  const doraQuery = useQuery({ queryKey: ['dashboard-dora'], queryFn: () => getDashboardDora(30) })
  const failureQuery = useQuery({
    queryKey: ['dashboard-failure-reasons'],
    queryFn: getDashboardFailureReasons,
    ...poll,
  })
  const heatmapQuery = useQuery({
    queryKey: ['dashboard-heatmap-14d'],
    queryFn: () => getDashboardHeatmap(TREND_DAYS),
    ...poll,
  })
  const driftEnabled = hasPerm(user, permissions, PERM.EnvironmentsView)
  const driftQuery = useQuery({
    queryKey: ['dashboard-drift'],
    queryFn: getDashboardDrift,
    enabled: driftEnabled,
    ...poll,
  })
  const runningCountQuery = useQuery({
    queryKey: ['deployments', { scope: 'hero-running-count' }],
    queryFn: async () => (await listDeployments({ status: 'running', page: 1, page_size: 1 })).total,
    ...poll,
  })
  const canViewApprovals = hasPerm(user, permissions, PERM.ApprovalsView)
  const pendingListQuery = useQuery({
    queryKey: ['pending-approvals-list'],
    queryFn: () => listDeployments({ status: 'pending_approval', page: 1, page_size: 20 }),
    enabled: canViewApprovals,
    ...poll,
  })

  const [manualRefreshing, setManualRefreshing] = useState(false)
  const refreshAll = async () => {
    setManualRefreshing(true)
    try {
      await Promise.all([
        overviewQuery.refetch(),
        trendsQuery.refetch(),
        healthQuery.refetch(),
        environmentsQuery.refetch(),
        activityQuery.refetch(),
        doraQuery.refetch(),
        failureQuery.refetch(),
        heatmapQuery.refetch(),
        driftQuery.refetch(),
        runningCountQuery.refetch(),
        pendingListQuery.refetch(),
      ])
    } finally {
      setManualRefreshing(false)
    }
  }

  const envs = environmentsQuery.data ?? []
  const hasQueryError = overviewQuery.isError || environmentsQuery.isError

  // 空平台判定：概览与环境均已加载、且尚无任何应用时进入引导态；
  // 若已存在环境（有集群无应用），引导与常规面板并存，不丢弃环境健康信息。
  const overviewLoaded = !!overviewQuery.data && !overviewQuery.isLoading
  const hasApp = (overviewQuery.data?.total_applications ?? 0) > 0
  const hasEnv = envs.length > 0
  const showOnboard = overviewLoaded && !environmentsQuery.isLoading && !hasApp
  const fullyFresh = showOnboard && !hasEnv

  return (
    <div className="ud-dashboard">
      <PageHeader
        title="运营仪表盘"
        subtitle="交付健康、待办与今日节奏"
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
                extra={<TrendLegend dora={doraQuery.data} />}
              >
                <TrendCard trendsQuery={trendsQuery} dora={doraQuery.data} />
              </GlassCard>
            </Reveal>
            <Reveal delay={160} className="ud-dash-span4">
              <GlassCard
                title={<PanelTitle>需要你处理</PanelTitle>}
                extra={<QueueExtra queue={buildQueue(envs, failureQuery.data, driftQuery.data, pendingListQuery.data, canViewApprovals)} />}
              >
                <QueueCard
                  queue={buildQueue(envs, failureQuery.data, driftQuery.data, pendingListQuery.data, canViewApprovals)}
                  onNavigate={navigate}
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
                  syncVisible={driftEnabled}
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
            <Reveal delay={320} className="ud-dash-span4">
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
                <DoraCard dora={doraQuery.data} overview={overviewQuery.data} />
              </GlassCard>
            </Reveal>
            <Reveal delay={360} className="ud-dash-span12">
              <GlassCard
                title={<PanelTitle>最近部署</PanelTitle>}
                extra={
                  <a className="ud-panel-extra" onClick={() => navigate('/records')}>
                    查看全部 →
                  </a>
                }
              >
                <RecentTable items={activityQuery.data} loading={activityQuery.isLoading} onNavigate={navigate} />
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
// 顶部 statline：今日节奏 4 格（构建/部署/平均构建/进行中）
// ============================================================
function StatLine({
  overview,
  runningCount,
}: {
  overview?: DashboardOverview
  runningCount?: number
}) {
  const buildDelta = overview ? overview.total_builds_today - overview.builds_yesterday : null
  const deployDelta = overview
    ? overview.total_deployments_today - overview.deployments_yesterday
    : null
  const deltaText = (d: number | null) => {
    if (d === null || !overview) return '较昨日 —'
    if (overview.builds_yesterday === 0 && overview.deployments_yesterday === 0 && d === 0)
      return '较昨日 —'
    return d >= 0 ? `较昨日 +${d}` : `较昨日 ${d}`
  }
  return (
    <div className="ud-dstat">
      <div className="ud-dstat-item">
        <span className="ud-dstat-lb">今日构建</span>
        <span className="ud-dstat-val">{overview ? overview.total_builds_today : '--'}</span>
        <span className="ud-dstat-dlt">{deltaText(buildDelta)}</span>
      </div>
      <div className="ud-dstat-item">
        <span className="ud-dstat-lb">今日部署</span>
        <span className="ud-dstat-val">{overview ? overview.total_deployments_today : '--'}</span>
        <span className="ud-dstat-dlt">{deltaText(deployDelta)}</span>
      </div>
      <div className="ud-dstat-item">
        <span className="ud-dstat-lb">平均构建</span>
        <span className="ud-dstat-val">
          {overview?.avg_build_duration != null ? formatDuration(overview.avg_build_duration) : '--'}
        </span>
        <span className="ud-dstat-dlt">近 30 天</span>
      </div>
      <div className="ud-dstat-item">
        <span className="ud-dstat-lb">进行中</span>
        <span className="ud-dstat-val ud-dstat-live">
          {runningCount != null ? runningCount : '--'}
        </span>
        <span className="ud-dstat-dlt">部署实时</span>
      </div>
    </div>
  )
}

function PanelTitle({ children }: { children: React.ReactNode }) {
  return <span className="ud-panel-title">{children}</span>
}

function DoraInfo({ text }: { text: string }) {
  return (
    <span className="ud-dora-info" title={text}>
      <InfoCircleOutlined />
    </span>
  )
}

// ============================================================
// 交付健康度：四维加权分（30d 窗口）+ 上一周期对比
// ============================================================
function gradeTone(grade: string): PillTone | undefined {
  switch (grade) {
    case '优秀':
      return 'success'
    case '良好':
      return 'running'
    case '中等':
      return 'warning'
    case '需关注':
      return 'error'
    default:
      return undefined
  }
}

function dimTone(v: number): 'ok' | 'warn' | 'bad' {
  if (v >= 90) return 'ok'
  if (v >= 70) return 'warn'
  return 'bad'
}

function HealthExtra({ health }: { health?: DashboardHealth }) {
  if (!health) return <span className="ud-panel-note">近 30 天</span>
  let delta: string | undefined
  if (health.score != null && health.prev_score != null) {
    const d = Math.round((health.score - health.prev_score) * 10) / 10
    delta = d >= 0 ? `较上一周期 +${d}` : `较上一周期 ${d}`
  }
  return (
    <span className="ud-panel-note">
      近 30 天{delta ? ` · ${delta}` : ''}
    </span>
  )
}

function HealthPanel({ query, loading }: { query: { data?: DashboardHealth; isError: boolean }; loading: boolean }) {
  const health = query.data
  if (loading && !health) return <Skeleton active paragraph={{ rows: 5 }} />
  if (query.isError || !health) {
    return <EmptyState description="健康度数据加载失败，稍后自动重试" />
  }

  const dims = health.dimensions
  const weakest = dims
    .filter((d): d is HealthDimension & { value: number } => d.value != null)
    .sort((a, b) => a.value - b.value)[0]
  const allClean = !weakest || weakest.value >= 90
  const note = allClean
    ? '各维度均衡，无待处理风险，可安排下一次发布窗口'
    : `${weakest.label}偏低${weakest.detail ? `（${weakest.detail}）` : ''}，建议先处理该项再安排发布`
  const noteTone = allClean ? 'clean' : 'warn'

  // 环形仪表： circumference = 2πr，r=40
  const C = 2 * Math.PI * 40
  const ratio = health.score == null ? 0 : Math.min(100, Math.max(0, health.score)) / 100
  const strokeColor =
    health.score == null
      ? 'var(--ud-text-tertiary)'
      : health.score >= 90
        ? 'var(--ud-success)'
        : health.score >= 75
          ? 'var(--ud-primary)'
          : health.score >= 60
            ? 'var(--ud-warning)'
            : 'var(--ud-error)'

  return (
    <div className="ud-health">
      <div className="ud-health-head">
        <div className="ud-health-gauge" role="img" aria-label={`交付健康分 ${health.score ?? '无样本'}，评级 ${health.grade || '无'}`}>
          <svg viewBox="0 0 100 100">
            <defs>
              <linearGradient id="ud-health-grad" x1="0" y1="0" x2="1" y2="1">
                <stop offset="0%" stopColor="var(--ud-primary)" />
                <stop offset="100%" stopColor="var(--ud-success)" />
              </linearGradient>
            </defs>
            <circle className="ud-health-track" cx="50" cy="50" r="40" />
            <circle
              className="ud-health-arc"
              cx="50"
              cy="50"
              r="40"
              stroke={strokeColor}
              strokeDasharray={`${C * ratio} ${C}`}
            />
          </svg>
          <div className="ud-health-gauge-inner">
            <span className="ud-health-score">
              {health.score != null ? Math.round(health.score) : '—'}
            </span>
            <span className="ud-health-total">/ 100</span>
          </div>
        </div>
        <div className="ud-health-side">
          {health.grade ? (
            <span className={`ud-grade-pill ud-grade-${gradeTone(health.grade)}`}>{health.grade}</span>
          ) : (
            <span className="ud-grade-pill ud-grade-none">无样本</span>
          )}
          <p className="ud-health-side-note">
            {health.score == null
              ? '近 30 天暂无交付数据，完成首次构建或部署后自动生成'
              : '四维加权合成：构建稳定性 / 部署成功率 / 审批时效 / GitOps 一致性'}
          </p>
        </div>
      </div>
      <ul className="ud-health-dims">
        {dims.map((d) => (
          <li key={d.key} className="ud-health-dim">
            <span className="ud-health-dim-lb" title={d.detail}>
              {d.label}
              {d.detail ? <em className="ud-health-dim-detail">{d.detail}</em> : null}
            </span>
            <span className="ud-health-dim-track">
              <i
                className={`ud-health-dim-bar is-${d.value == null ? 'none' : dimTone(d.value)}`}
                style={{ width: `${d.value == null ? 0 : Math.min(100, Math.max(4, d.value))}%` }}
              />
            </span>
            <span className="ud-health-dim-val">
              {d.value != null ? `${Math.round(d.value)}%` : '—'}
            </span>
          </li>
        ))}
      </ul>
      <div className={`ud-health-note is-${noteTone}`}>
        {allClean ? <CheckCircleOutlined /> : <InfoCircleOutlined />}
        <span>{note}</span>
      </div>
    </div>
  )
}

// ============================================================
// 交付趋势：14 天细柱（部署/构建）+ 失败散点（DORA daily），支持 每日/每周
// ============================================================
function TrendLegend({ dora }: { dora?: DoraSummary }) {
  const totalFail = (dora?.daily ?? []).reduce((acc, d) => acc + d.failures, 0)
  return <span className="ud-panel-note">14 天 · 失败 {totalFail} 次</span>
}

function aggregateWeekly(points: TrendPoint[]): TrendPoint[] {
  const weeks = new Map<string, number>()
  for (const p of points) {
    const d = dayjs(p.date)
    // ISO 周：以周一为一周起点
    const weekStart = d.subtract((d.day() + 6) % 7, 'day').format('YYYY-MM-DD')
    weeks.set(weekStart, (weeks.get(weekStart) ?? 0) + p.count)
  }
  return [...weeks.entries()]
    .sort(([a], [b]) => (a < b ? -1 : 1))
    .map(([date, count]) => ({ date, count }))
}

function TrendCard({
  trendsQuery,
  dora,
}: {
  trendsQuery: { data?: DashboardTrends; isError: boolean }
  dora?: DoraSummary
}) {
  const mode = useThemeStore((s) => s.resolvedMode)
  const theme: ChartThemeMode = mode === 'dark' ? 'dark' : 'light'
  const palette = chartTheme[theme]
  const [grain, setGrain] = useState<'daily' | 'weekly'>('daily')
  const chartRef = useRef<HTMLDivElement | null>(null)
  const chartIns = useRef<ReturnType<typeof echarts.init> | null>(null)

  const data = trendsQuery.data
  const failuresByDate = useMemo(() => {
    const m = new Map<string, number>()
    for (const d of dora?.daily ?? []) m.set(d.date, d.failures)
    return m
  }, [dora])

  useEffect(() => {
    const el = chartRef.current
    if (!el) return
    chartIns.current = echarts.init(el, theme)
    const onResize = () => chartIns.current?.resize()
    window.addEventListener('resize', onResize)
    return () => {
      window.removeEventListener('resize', onResize)
      chartIns.current?.dispose()
      chartIns.current = null
    }
  }, [theme])

  useEffect(() => {
    if (!chartIns.current) return
    const deployments = data?.deployments ?? []
    const builds = data?.builds ?? []
    const depSeries = grain === 'weekly' ? aggregateWeekly(deployments) : deployments
    const bldSeries = grain === 'weekly' ? aggregateWeekly(builds) : builds
    const labels = depSeries.map((p) => dayjs(p.date).format('MM-DD'))
    const maxBar = Math.max(1, ...depSeries.map((p) => p.count), ...bldSeries.map((p) => p.count))
    const failPoints = depSeries
      .map((p, i) => {
        const f = failuresByDate.get(p.date) ?? 0
        return f > 0 ? [i, p.count + maxBar * 0.12 + 0.3] as [number, number] : null
      })
      .filter((v): v is [number, number] => v != null)

    chartIns.current.setOption({
      animation: false,
      grid: { left: 36, right: 12, top: 16, bottom: 48 },
      tooltip: { trigger: 'axis' },
      legend: {
        bottom: 0,
        left: 'center',
        itemWidth: 10,
        itemHeight: 10,
        textStyle: { color: palette.legendText, fontSize: 11 },
      },
      xAxis: {
        type: 'category',
        data: labels,
        axisLine: { lineStyle: { color: palette.splitLine } },
        axisTick: { show: false },
        axisLabel: { color: palette.axisLabel, fontSize: 10.5 },
      },
      yAxis: {
        type: 'value',
        minInterval: 1,
        axisLabel: { color: palette.axisLabel, fontSize: 10.5 },
        splitLine: { lineStyle: { color: palette.splitLine } },
      },
      series: [
        {
          name: '部署',
          type: 'bar',
          data: depSeries.map((p) => p.count),
          barWidth: grain === 'weekly' ? 18 : 13,
          itemStyle: { color: palette.series[0], borderRadius: [3, 3, 0, 0] },
        },
        {
          name: '构建',
          type: 'bar',
          data: bldSeries.map((p) => p.count),
          barWidth: grain === 'weekly' ? 18 : 13,
          itemStyle: { color: palette.series[1], borderRadius: [3, 3, 0, 0] },
        },
        {
          name: '失败',
          type: 'scatter',
          data: failPoints,
          symbolSize: 7,
          itemStyle: { color: palette.series[3] },
          tooltip: { show: true },
        },
      ],
    })
  }, [data, grain, theme, palette, failuresByDate])

  const empty = !data || (data.deployments.length === 0 && data.builds.length === 0)
  return (
    <div className="ud-trend-chart">
      <div className="ud-trend-toolbar">
        <Segmented
          size="small"
          value={grain}
          onChange={(v) => setGrain(v as 'daily' | 'weekly')}
          options={[
            { label: '每日', value: 'daily' },
            { label: '每周', value: 'weekly' },
          ]}
        />
      </div>
      <div ref={chartRef} style={{ width: '100%', flex: 1, minHeight: 220 }} />
      {empty && (
        <div className="ud-trend-empty">
          <span className="ud-trend-empty-ic">📊</span>
          <span className="ud-trend-empty-t">暂无趋势数据</span>
          <span className="ud-trend-empty-s">发起一次构建或部署后自动生成</span>
        </div>
      )}
      {trendsQuery.isError && (
        <div className="ud-trend-empty">
          <span className="ud-trend-empty-t">趋势数据加载失败</span>
        </div>
      )}
    </div>
  )
}

// ============================================================
// 需要你处理：跨域待办队列（审批/环境异常/漂移/失败），按优先级排序
// ============================================================
interface QueueItem {
  key: string
  title: string
  sub: string
  count: number
  hot?: boolean
  to: string
}

function buildQueue(
  envs: EnvironmentHealth[],
  failure?: FailureReasonsResult,
  drift?: { total_apps: number; drift_apps: number; items: { environment: string }[] },
  pendingList?: { total: number; items: DeploymentRecord[] },
  canViewApprovals?: boolean,
): QueueItem[] {
  const items: QueueItem[] = []

  if (canViewApprovals && pendingList && pendingList.total > 0) {
    const earliest = [...pendingList.items].sort(
      (a, b) => new Date(a.created_at).getTime() - new Date(b.created_at).getTime(),
    )[0]
    let sub = '等待人工裁决'
    if (earliest) {
      const remainingMs = new Date(earliest.created_at).getTime() + APPROVAL_SLA_MS - Date.now()
      if (remainingMs <= 0) {
        sub = `${earliest.application?.name ?? ''} · 已超 SLA`
      } else {
        const mins = Math.floor(remainingMs / 60000)
        sub = `${earliest.application?.name ?? ''} · 最早剩余 ${mins >= 60 ? `${Math.floor(mins / 60)}h` : ''}${mins % 60}m`
      }
    }
    items.push({
      key: 'approvals',
      title: '待审批部署',
      sub,
      count: pendingList.total,
      hot: !!earliest && new Date(earliest.created_at).getTime() + APPROVAL_SLA_MS - Date.now() < 3600_000,
      to: '/deployments/pending-approvals',
    })
  }

  const badEnvs = envs.filter((e) => e.cluster_status === 'unhealthy')
  if (badEnvs.length > 0) {
    items.push({
      key: 'envs',
      title: '环境异常',
      sub: badEnvs.map((e) => e.environment).join('、'),
      count: badEnvs.length,
      hot: true,
      to: '/environments',
    })
  }

  if (drift && drift.drift_apps > 0) {
    const envNames = [...new Set(drift.items.map((i) => i.environment))].join('、')
    items.push({
      key: 'drift',
      title: 'GitOps 漂移',
      sub: `${envNames} · 与期望配置不一致`,
      count: drift.drift_apps,
      to: '/environments',
    })
  }

  if (failure && failure.total > 0) {
    items.push({
      key: 'failures',
      title: '构建 / 部署失败',
      sub: failure.items[0] ? failure.items[0].reason : '近 24h 多次失败',
      count: failure.total,
      to: '/records',
    })
  }
  return items
}

function QueueExtra({ queue }: { queue: QueueItem[] }) {
  const hot = queue.filter((q) => q.hot).length
  if (queue.length === 0) return <span className="ud-panel-note">全部清空</span>
  return (
    <span className="ud-panel-note">
      {queue.length} 项{hot > 0 ? ` · ${hot} 项紧急` : ''}
    </span>
  )
}

function QueueCard({ queue, onNavigate }: { queue: QueueItem[]; onNavigate: (to: string) => void }) {
  if (queue.length === 0) {
    return (
      <div className="ud-queue">
        <EmptyState description="没有待审批、异常环境、配置漂移或近 24h 失败"
        />
      </div>
    )
  }
  return (
    <ul className="ud-queue">
      {queue.map((q) => (
        <li key={q.key}>
          <button type="button" className="ud-queue-item" onClick={() => onNavigate(q.to)}>
            <span className={`ud-queue-dot${q.hot ? ' is-hot' : ''}`} aria-hidden="true" />
            <span className="ud-queue-copy">
              <span className="ud-queue-title">
                {q.title}
                {q.hot && <em className="ud-queue-hot">紧急</em>}
              </span>
              <span className="ud-queue-sub">{q.sub}</span>
            </span>
            <span className="ud-queue-count">{q.count}</span>
          </button>
        </li>
      ))}
      <li className="ud-queue-foot">按优先级排序，处理后自动消失</li>
    </ul>
  )
}

// ============================================================
// 环境状态：行式矩阵（pods / 近 24h 成功率 / GitOps 同步态）
// ============================================================
function EnvMatrix({
  query,
  drift,
  syncVisible,
}: {
  query: { data?: EnvironmentHealth[]; isLoading: boolean; isError: boolean }
  drift?: { total_apps: number; drift_apps: number; items: { environment: string }[] }
  syncVisible: boolean
}) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  const envs = query.data ?? []
  if (query.isError || envs.length === 0) {
    return <EmptyState description="连接集群环境后此处展示各环境运行态" />
  }
  const driftEnvs = new Set((drift?.items ?? []).map((i) => i.environment))
  return (
    <div className="ud-envmat">
      <div className="ud-envmat-head" aria-hidden="true">
        <span>环境</span>
        <span>Pods</span>
        <span>近 24h 成功率</span>
        {syncVisible && <span>GitOps</span>}
      </div>
      {envs.map((e) => (
        <div key={e.environment} className="ud-envmat-row">
          <span className="ud-envmat-name">
            <i
              className={`ud-envmat-dot is-${e.cluster_status === 'healthy' ? 'ok' : 'bad'}`}
              aria-hidden="true"
            />
            {e.environment}
          </span>
          <span className="ud-envmat-num">{e.total_pods}</span>
          <span className="ud-envmat-rate">
            <i
              className="ud-envmat-bar"
              style={{
                width: `${e.deployment_success_rate == null ? 0 : Math.min(100, e.deployment_success_rate)}%`,
              }}
            />
            <em>
              {e.deployment_success_rate != null ? `${Math.round(e.deployment_success_rate)}%` : '—'}
            </em>
          </span>
          {syncVisible && (
            <span className={`ud-sync-pill ${driftEnvs.has(e.environment) ? 'is-drift' : 'is-sync'}`}>
              {driftEnvs.has(e.environment) ? '待同步' : '已同步'}
            </span>
          )}
        </div>
      ))}
      <div className="ud-envmat-foot">成功率口径：近 24 小时部署，无部署显示 —</div>
    </div>
  )
}

// ============================================================
// 失败原因分布：归一化合并后的 top 原因
// ============================================================
function FailurePanel({ query }: { query: { data?: FailureReasonsResult; isLoading: boolean; isError: boolean } }) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  const result = query.data
  if (query.isError || !result || result.total === 0) {
    return (
      <div className="ud-faildist">
        <EmptyState description="构建与部署运行平稳" />
      </div>
    )
  }
  const max = Math.max(...result.items.map((i) => i.count), 1)
  return (
    <div className="ud-faildist">
      <div className="ud-faildist-total">
        近 {result.window_hours}h 共 <b>{result.total}</b> 次失败
      </div>
      <ul>
        {result.items.map((it) => (
          <li key={it.reason} className="ud-faildist-item">
            <span className="ud-faildist-reason" title={it.reason}>
              {it.reason}
            </span>
            <span className="ud-faildist-track">
              <i style={{ width: `${Math.max(6, (it.count / max) * 100)}%` }} />
            </span>
            <span className="ud-faildist-count">{it.count}</span>
          </li>
        ))}
      </ul>
    </div>
  )
}

// ============================================================
// 发布时段热力图：4h × 星期分桶（UTC 口径与趋势图一致）
// ============================================================
const DOW_LABELS = ['周一', '周二', '周三', '周四', '周五', '周六', '周日'] // 列序：周一为首
const BUCKET_LABELS = ['00–04', '04–08', '08–12', '12–16', '16–20', '20–24'] // UTC

function HeatExtra({ heat }: { heat?: HeatmapResult }) {
  if (!heat || heat.cells.length === 0) return <span className="ud-panel-note">近 14 天</span>
  const top = heat.cells.reduce((a, b) => (b.count > a.count ? b : a))
  const col = (top.dow + 6) % 7
  return (
    <span className="ud-panel-note">
      近 14 天 · 最集中 {DOW_LABELS[col]} {BUCKET_LABELS[top.bucket]}（UTC）
    </span>
  )
}

function HeatPanel({ query }: { query: { data?: HeatmapResult; isLoading: boolean; isError: boolean } }) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  const heat = query.data
  if (query.isError || !heat) {
    return <EmptyState description="发布时段数据加载失败，稍后自动重试" />
  }
  const grid = new Map<string, number>()
  let total = 0
  for (const c of heat.cells as HeatCell[]) {
    grid.set(`${c.bucket}-${(c.dow + 6) % 7}`, c.count)
    total += c.count
  }
  const max = Math.max(...grid.values(), 0)
  const level = (v: number) => {
    if (v <= 0) return 0
    const r = v / Math.max(max, 1)
    if (r > 0.75) return 4
    if (r > 0.5) return 3
    if (r > 0.25) return 2
    return 1
  }
  return (
    <div className="ud-heat" role="img" aria-label="近 14 天发布时段热力图">
      <div className="ud-heat-grid">
        <div className="ud-heat-corner" />
        {DOW_LABELS.map((d) => (
          <span key={d} className="ud-heat-col-lb">
            {d}
          </span>
        ))}
        {BUCKET_LABELS.map((b, bucket) => (
          <Fragment key={b}>
            <span className="ud-heat-row-lb">{b}</span>
            {DOW_LABELS.map((d, col) => {
              const v = grid.get(`${bucket}-${col}`) ?? 0
              return (
                <span
                  key={d}
                  className={`ud-heat-cell is-l${level(v)}`}
                  title={`${DOW_LABELS[col]} ${b} UTC · ${v} 次`}
                >
                  {v > 0 ? v : ''}
                </span>
              )
            })}
          </Fragment>
        ))}
      </div>
      <div className="ud-heat-foot">
        <span>
          {total > 0
            ? `近 ${heat.days} 天 ${total} 次部署 · 单桶最高 ${max} 次`
            : `近 ${heat.days} 天暂无部署`}
        </span>
        <span className="ud-heat-scale" aria-hidden="true">
          少
          <i className="is-l0" />
          <i className="is-l1" />
          <i className="is-l2" />
          <i className="is-l3" />
          <i className="is-l4" />
          多
        </span>
      </div>
    </div>
  )
}

// ============================================================
// 交付效能：DORA 4 盒（部署频率/前置时间/变更失败率/平均部署耗时）
// ============================================================
function doraGrade(
  kind: 'freq' | 'lead' | 'cfr' | 'mttr',
  value: number,
  sample?: number,
): { label: string; cls: string } | null {
  if (kind === 'cfr' && (sample ?? 0) < CFR_MIN_SAMPLE) return null
  if (kind === 'lead' && (sample ?? 0) < LEAD_MIN_SAMPLE) return null
  switch (kind) {
    case 'freq':
      // 精英 ≥1 次/天；良好 ≥1 次/周；其余按月级
      if (value >= 1) return { label: '精英', cls: 'elite' }
      if (value >= 1 / 7) return { label: '高效', cls: 'high' }
      if (value >= 1 / 30) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    case 'lead': {
      const h = value / 3600
      if (h < 1) return { label: '精英', cls: 'elite' }
      if (h < 24) return { label: '高效', cls: 'high' }
      if (h < 168) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    }
    case 'cfr':
      if (value <= 0.05) return { label: '精英', cls: 'elite' }
      if (value <= 0.1) return { label: '高效', cls: 'high' }
      if (value <= 0.2) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    case 'mttr': {
      const h = value / 3600
      if (h < 1) return { label: '精英', cls: 'elite' }
      if (h < 24) return { label: '高效', cls: 'high' }
      if (h < 168) return { label: '中等', cls: 'medium' }
      return { label: '待改进', cls: 'low' }
    }
  }
}

// 平均部署耗时无 DORA 标准档位，按平台口径划分展示档
function durationGrade(seconds: number): { label: string; cls: string } {
  if (seconds < 180) return { label: '精英', cls: 'elite' }
  if (seconds < 600) return { label: '高效', cls: 'high' }
  if (seconds < 1800) return { label: '中等', cls: 'medium' }
  return { label: '待改进', cls: 'low' }
}

function DoraCard({ dora, overview }: { dora?: DoraSummary; overview?: DashboardOverview }) {
  if (!dora) return <Skeleton active paragraph={{ rows: 4 }} />
  const freq = doraGrade('freq', dora.deployment_frequency)
  const lead =
    dora.lead_time_seconds != null
      ? doraGrade('lead', dora.lead_time_seconds, (dora.daily ?? []).reduce((a, d) => a + d.deployments + d.failures, 0))
      : null
  const cfr = dora.change_failure_rate != null ? doraGrade('cfr', dora.change_failure_rate) : null
  const cfrSample = (dora.daily ?? []).reduce((a, d) => a + d.failures, 0)
  const avgDur = overview?.avg_deployment_duration ?? null

  const cells = [
    {
      label: '部署频率',
      value: dora.deployment_frequency != null ? dora.deployment_frequency.toFixed(2) : '—',
      unit: '次/天',
      grade: freq,
      target: '目标 ≥ 2 次/周',
    },
    {
      label: '变更前置时间',
      value: dora.lead_time_seconds != null ? formatDuration(dora.lead_time_seconds) : '—',
      unit: '',
      grade: lead,
      target: '目标 < 1 天',
    },
    {
      label: '变更失败率',
      value: dora.change_failure_rate != null && cfrSample >= CFR_MIN_SAMPLE
        ? `${(dora.change_failure_rate * 100).toFixed(1)}`
        : '—',
      unit: '%',
      grade: cfr,
      target: '目标 ≤ 15%',
      alert: cfrSample >= CFR_MIN_SAMPLE && dora.change_failure_rate != null && dora.change_failure_rate > FAILURE_RATE_ALERT,
    },
    {
      label: '平均部署耗时',
      value: avgDur != null ? formatDuration(avgDur) : '—',
      unit: '',
      grade: avgDur != null ? durationGrade(avgDur) : null,
      target: '目标 < 10 分钟',
    },
  ]
  const onTarget =
    dora.deployment_frequency != null && dora.deployment_frequency >= 2 / 7
  return (
    <div className="ud-doragrid">
      {cells.map((c) => (
        <div key={c.label} className={`ud-doragrid-cell${c.alert ? ' is-alert' : ''}`}>
          <span className="ud-doragrid-lb">{c.label}</span>
          <span className="ud-doragrid-valrow">
            <b className="ud-doragrid-val">{c.value}</b>
            {c.unit && <em className="ud-doragrid-unit">{c.unit}</em>}
            {c.grade && <span className={`ud-dora-grade ud-dora-grade-${c.grade.cls}`}>{c.grade.label}</span>}
          </span>
          <span className="ud-doragrid-target">{c.target}</span>
        </div>
      ))}
      <div className="ud-doragrid-foot">
        {onTarget ? <CheckCircleOutlined /> : <InfoCircleOutlined />}
        <span>部署频率目标 ≥ 2 次/周 · {onTarget ? '已达标' : '未达标'}</span>
      </div>
    </div>
  )
}

// ============================================================
// 最近部署：活动流筛选出部署行（最新 8 条）
// ============================================================
function RecentTable({
  items,
  loading,
  onNavigate,
}: {
  items?: DashboardActivity[]
  loading: boolean
  onNavigate: (to: string) => void
}) {
  if (loading && !items) return <Skeleton active paragraph={{ rows: 4 }} />
  const deployments = (items ?? [])
    .filter((a) => a.type === 'deployment')
    .slice(0, 8)
  if (deployments.length === 0) {
    return <EmptyState description="发起一次部署后此处展示最近发布" />
  }
  return (
    <div className="ud-recent" style={{ overflowX: 'auto' }}>
      <table className="ud-recent-table">
        <thead>
          <tr>
            <th>应用</th>
            <th>环境</th>
            <th>状态</th>
            <th>镜像</th>
            <th>耗时</th>
            <th>操作人</th>
            <th>时间</th>
          </tr>
        </thead>
        <tbody>
          {deployments.map((a) => {
            const meta = ACTIVITY_STATUS_META[a.status as keyof typeof ACTIVITY_STATUS_META]
            return (
              <tr
                key={a.id}
                className="ud-recent-row"
                onClick={() => a.detail_url && onNavigate(a.detail_url)}
              >
                <td>
                  <span className="ud-recent-app">
                    <i className="ud-recent-avatar" aria-hidden="true">
                      {a.application_name.slice(0, 2)}
                    </i>
                    {a.application_name}
                  </span>
                </td>
                <td>{a.environment ?? '—'}</td>
                <td>
                  <StatusPill tone={meta?.tone}>{meta?.text ?? a.status}</StatusPill>
                </td>
                <td>
                  <code className="ud-recent-tag">{a.image_tag ?? '—'}</code>
                </td>
                <td className="ud-recent-num">
                  {a.duration_seconds != null ? formatDuration(a.duration_seconds) : '—'}
                </td>
                <td>{a.operator ?? '—'}</td>
                <td className="ud-recent-num">
                  <RelativeTime value={a.created_at} />
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

