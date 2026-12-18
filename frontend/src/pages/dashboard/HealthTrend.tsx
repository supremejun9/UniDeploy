import { useEffect, useMemo, useRef, useState } from 'react'
import { echarts, ensureUdChartTheme } from '../../theme/echartsTheme'
import type { ChartThemeMode } from '../../theme/echartsTheme'
import { CheckCircleOutlined, InfoCircleOutlined } from '@ant-design/icons'
import { Segmented, Skeleton } from 'antd'
import dayjs from 'dayjs'
import { useThemeStore } from '../../stores/themeStore'
import { formatDuration } from '../../utils/format'
import EmptyState from '../../components/EmptyState'
import type { PillTone } from '../../components/ui/StatusPill'
import { chartTheme } from '../../theme/tokens'
import type { DashboardHealth, DashboardOverview, DashboardTrends, DoraSummary, HealthDimension, TrendPoint } from '../../types/dashboard'

ensureUdChartTheme()


export function StatLine({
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
    <div className="ud-statline">
      <div>
        <b>{overview ? overview.total_builds_today : '--'}</b>今日构建
        <em>{deltaText(buildDelta)}</em>
      </div>
      <div>
        <b>{overview ? overview.total_deployments_today : '--'}</b>今日部署
        <em>{deltaText(deployDelta)}</em>
      </div>
      <div>
        <b>{overview?.avg_build_duration != null ? formatDuration(overview.avg_build_duration) : '--'}</b>平均构建
        <em>近 30 天</em>
      </div>
      <div>
        <b className="is-ok">{runningCount != null ? runningCount : '--'}</b>进行中
        <em>部署实时</em>
      </div>
    </div>
  )
}

export function PanelTitle({ children }: { children: React.ReactNode }) {
  return <span className="ud-panel-title">{children}</span>
}

export function DoraInfo({ text }: { text: string }) {
  return (
    <span className="ud-dora-info" title={text}>
      <InfoCircleOutlined />
    </span>
  )
}

// ============================================================
// 交付健康度：四维加权分（30d 窗口）+ 上一周期对比
// ============================================================
export function gradeTone(grade: string): PillTone | undefined {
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

export function dimTone(v: number): 'ok' | 'warn' | 'bad' {
  if (v >= 90) return 'ok'
  if (v >= 70) return 'warn'
  return 'bad'
}

export function HealthExtra({ health }: { health?: DashboardHealth }) {
  void health
  return <span className="ud-panel-note">近 30 天 · 综合 4 个维度</span>
}

export function HealthPanel({ query, loading }: { query: { data?: DashboardHealth; isError: boolean }; loading: boolean }) {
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

  // 环形仪表： circumference = 2πr，r=40；描边固定绿→蓝渐变（原型拍板，不随评级变色）
  const C = 2 * Math.PI * 40
  const ratio = health.score == null ? 0 : Math.min(100, Math.max(0, health.score)) / 100
  let delta: { text: string; tone: 'ok' | 'bad' } | null = null
  if (health.score != null && health.prev_score != null) {
    const d = Math.round((health.score - health.prev_score) * 10) / 10
    delta = { text: d >= 0 ? `+${d}` : `${d}`, tone: d >= 0 ? 'ok' : 'bad' }
  }

  return (
    <div className="ud-health">
      <div className="ud-health-body">
        <div className="ud-health-scorecol">
          <div className="ud-health-gauge" role="img" aria-label={`交付健康分 ${health.score ?? '无样本'}，评级 ${health.grade || '无'}`}>
            <svg viewBox="0 0 100 100">
              <defs>
                <linearGradient id="ud-health-grad" x1="0" y1="0" x2="1" y2="1">
                  <stop offset="0%" stopColor="var(--ud-success)" />
                  <stop offset="100%" stopColor="var(--ud-primary)" />
                </linearGradient>
              </defs>
              <circle className="ud-health-track" cx="50" cy="50" r="40" />
              <circle
                className="ud-health-arc"
                cx="50"
                cy="50"
                r="40"
                stroke={health.score == null ? 'var(--ud-border-strong)' : 'url(#ud-health-grad)'}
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
          {health.grade ? (
            <span className={`ud-grade-pill ud-grade-${gradeTone(health.grade)}`}>{health.grade}</span>
          ) : (
            <span className="ud-grade-pill ud-grade-none">无样本</span>
          )}
          {delta && (
            <small className={`ud-health-delta is-${delta.tone}`}>较上一周期 <b>{delta.text}</b></small>
          )}
        </div>
        <ul className="ud-health-dims">
          {dims.map((d) => (
            <li key={d.key} className="ud-health-dim">
              <div className="ud-health-dim-l">
                <span className="ud-health-dim-lb" title={d.detail}>
                  {d.label}
                  {d.detail ? <em className="ud-health-dim-detail">{d.detail}</em> : null}
                  {d.value != null && d.sample != null && d.sample > 0 && d.sample < 5 ? (
                    <em className="ud-health-dim-detail">样本不足，不计入总分</em>
                  ) : null}
                </span>
                <b className="ud-health-dim-val">
                  {d.value != null ? `${Math.round(d.value)}%` : '—'}
                </b>
              </div>
              <span className="ud-health-dim-track">
                <i
                  className={`ud-health-dim-bar is-${d.value == null ? 'none' : dimTone(d.value)}`}
                  style={{ width: `${d.value == null ? 0 : Math.min(100, Math.max(4, d.value))}%` }}
                />
              </span>
            </li>
          ))}
        </ul>
      </div>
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
export function TrendLegend() {
  // 原型拍板：图例在卡头右侧，构建=蓝 / 部署=绿 / 失败=红点
  return (
    <span className="ud-trend-legend">
      <span><i className="is-build" />构建</span>
      <span><i className="is-deploy" />部署</span>
      <span><i className="is-fail" />失败</span>
    </span>
  )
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

export function TrendCard({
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
  // 失败红点与柱状图共用同一套日期轴：周视图下失败也按周聚合，
  // 否则按日键查询周起始日恒为空，红点全部丢失
  const failuresByDate = useMemo(() => {
    const daily = (dora?.daily ?? []).map((d) => ({ date: d.date, count: d.failures }))
    const points = grain === 'weekly' ? aggregateWeekly(daily) : daily
    return new Map(points.map((p) => [p.date, p.count]))
  }, [dora, grain])

  useEffect(() => {
    const el = chartRef.current
    if (!el) return
    chartIns.current = echarts.init(el, theme)
    let raf = 0
    const onResize = () => {
      cancelAnimationFrame(raf)
      raf = requestAnimationFrame(() => chartIns.current?.resize())
    }
    window.addEventListener('resize', onResize)
    // S8：同时监听容器宽度变化（侧栏折叠、1440↔1280 切换），防止 canvas 滞留旧宽度撑破卡片
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(onResize) : null
    ro?.observe(el)
    return () => {
      cancelAnimationFrame(raf)
      window.removeEventListener('resize', onResize)
      ro?.disconnect()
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
    // x 轴取部署/构建日期的并集：失败可能发生在只有构建、没有部署的日期，
    // 只按部署日期建轴会丢失败红点
    const dateSet = new Set<string>([...depSeries.map((p) => p.date), ...bldSeries.map((p) => p.date)])
    const dates = [...dateSet].sort((a, b) => (a < b ? -1 : 1))
    const depByDate = new Map(depSeries.map((p) => [p.date, p.count]))
    const bldByDate = new Map(bldSeries.map((p) => [p.date, p.count]))
    const labels = dates.map((d) => dayjs(d).format('MM-DD'))
    const depCounts = dates.map((d) => depByDate.get(d) ?? 0)
    const bldCounts = dates.map((d) => bldByDate.get(d) ?? 0)
    const maxBar = Math.max(1, ...depCounts, ...bldCounts)
    const failPoints = dates
      .map((d, i) => {
        const f = failuresByDate.get(d) ?? 0
        const top = Math.max(depCounts[i], bldCounts[i])
        return f > 0 ? [i, top + maxBar * 0.12 + 0.3] as [number, number] : null
      })
      .filter((v): v is [number, number] => v != null)

    chartIns.current.setOption({
      animation: false,
      grid: { left: 36, right: 12, top: 16, bottom: 24 },
      tooltip: { trigger: 'axis' },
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
          name: '构建',
          type: 'bar',
          data: bldCounts,
          barWidth: grain === 'weekly' ? 18 : 13,
          itemStyle: { color: palette.series[0], borderRadius: [3, 3, 0, 0] },
        },
        {
          name: '部署',
          type: 'bar',
          data: depCounts,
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
  const sumB = (data?.builds ?? []).reduce((a, p) => a + p.count, 0)
  const sumD = (data?.deployments ?? []).reduce((a, p) => a + p.count, 0)
  const sumF = (dora?.daily ?? []).reduce((a, d) => a + d.failures, 0)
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
        <span className="ud-panel-note">构建 {sumB} · 部署 {sumD} · 失败 {sumF}</span>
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
