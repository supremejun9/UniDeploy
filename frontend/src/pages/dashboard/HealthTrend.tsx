import { useEffect, useMemo, useRef, useState } from 'react'
import { chartThemeName, echarts, ensureUdChartTheme } from '../../theme/echartsTheme'
import type { ChartThemeMode } from '../../theme/echartsTheme'
import { CheckCircleOutlined, InfoCircleOutlined } from '@ant-design/icons'
import { Segmented, Skeleton } from 'antd'
import dayjs from 'dayjs'
import { useThemeStore } from '../../stores/themeStore'
import { formatDuration } from '../../utils/format'
import EmptyState from '../../components/EmptyState'
import { chartTheme, hexToRgba } from '../../theme/tokens'
import { dimTone, gradeTone } from './utils'
import type { DashboardHealth, DashboardOverview, DashboardTrends, DoraSummary, HealthDimension, TrendPoint } from '../../types/dashboard'

ensureUdChartTheme('light')
ensureUdChartTheme('dark')

const GAUGE_TICKS = Array.from({ length: 24 }, (_, i) => {
  const ang = (i / 24) * Math.PI * 2 - Math.PI / 2
  return {
    x1: Number((50 + Math.cos(ang) * 46.8).toFixed(1)),
    y1: Number((50 + Math.sin(ang) * 46.8).toFixed(1)),
    x2: Number((50 + Math.cos(ang) * 49.0).toFixed(1)),
    y2: Number((50 + Math.sin(ang) * 49.0).toFixed(1)),
    major: i % 6 === 0,
  }
})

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
  const renderDeltaChip = (d: number | null) => {
    if (d === null || !overview) {
      return <span className="ud-stat-sub">较昨日 —</span>
    }
    if (overview.builds_yesterday === 0 && overview.deployments_yesterday === 0 && d === 0) {
      return <span className="ud-stat-sub">较昨日 —</span>
    }
    const tone = d > 0 ? 'is-up' : d < 0 ? 'is-down' : 'is-flat'
    const sign = d >= 0 ? `+${d}` : `${d}`
    return (
      <>
        <span className={`ud-stat-chip ${tone}`}>{sign}</span>
        <span className="ud-stat-sub">较昨日</span>
      </>
    )
  }
  const hasRunning = (runningCount ?? 0) > 0
  return (
    <div className="ud-statline">
      <div className="ud-stat-item">
        <span className="ud-stat-label">今日构建</span>
        <div className="ud-stat-row">
          <b>{overview ? overview.total_builds_today : '--'}</b>
          {renderDeltaChip(buildDelta)}
        </div>
      </div>
      <div className="ud-stat-item">
        <span className="ud-stat-label">今日部署</span>
        <div className="ud-stat-row">
          <b>{overview ? overview.total_deployments_today : '--'}</b>
          {renderDeltaChip(deployDelta)}
        </div>
      </div>
      <div className="ud-stat-item">
        <span className="ud-stat-label">平均构建</span>
        <div className="ud-stat-row">
          <b>{overview?.avg_build_duration != null ? formatDuration(overview.avg_build_duration) : '--'}</b>
          <span className="ud-stat-sub">近 30 天</span>
        </div>
      </div>
      <div className="ud-stat-item">
        <span className="ud-stat-label">进行中</span>
        <div className="ud-stat-row">
          <b className="is-ok">{runningCount != null ? runningCount : '--'}</b>
          <span className={`ud-stat-live${hasRunning ? ' is-active' : ''}`}>
            <i aria-hidden="true" />
            部署实时
          </span>
        </div>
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
  // 样本不足（0 < sample < 5）的维度页面已明确标注「样本不足，不计入总分」，
  // 计算短板告警时同步剔除，避免出现「不计入总分」与「该项偏低请先处理」文案自相矛盾
  const weakest = dims
    .filter(
      (d): d is HealthDimension & { value: number } =>
        d.value != null && !(d.sample != null && d.sample > 0 && d.sample < 5),
    )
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
                  <stop offset="55%" stopColor="#0EA5E9" />
                  <stop offset="100%" stopColor="var(--ud-primary)" />
                </linearGradient>
                <filter id="ud-health-glow" x="-20%" y="-20%" width="140%" height="140%">
                  <feDropShadow dx="0" dy="2" stdDeviation="2" floodColor="#2563EB" floodOpacity="0.22" />
                </filter>
              </defs>
              {GAUGE_TICKS.map((tk, idx) => (
                <line
                  key={idx}
                  className="ud-health-tick"
                  x1={tk.x1}
                  y1={tk.y1}
                  x2={tk.x2}
                  y2={tk.y2}
                  strokeWidth={tk.major ? 1.3 : 0.8}
                />
              ))}
              <circle className="ud-health-track" cx="50" cy="50" r="40" />
              <circle className="ud-health-inner-ring" cx="50" cy="50" r="32.5" />
              <circle
                className="ud-health-arc"
                cx="50"
                cy="50"
                r="40"
                stroke={health.score == null ? 'var(--ud-border-strong)' : 'url(#ud-health-grad)'}
                strokeDasharray={`${C * ratio} ${C}`}
                filter={health.score == null ? undefined : 'url(#ud-health-glow)'}
              />
            </svg>
            <div className="ud-health-gauge-inner">
              <span className="ud-health-score">
                {health.score != null ? Math.round(health.score) : '—'}
              </span>
              <span className="ud-health-total" style={{ marginInlineStart: 3 }}>
                / 100
              </span>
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
          {dims.map((d) => {
            const tone = d.value == null ? 'none' : dimTone(d.value)
            return (
              <li key={d.key} className="ud-health-dim">
                <div className="ud-health-dim-l">
                  <span
                    className="ud-health-dim-lb"
                    title={[
                      d.detail,
                      d.value != null && d.sample != null && d.sample > 0 && d.sample < 5
                        ? '样本不足（少于 5 次），暂不计入总分'
                        : '',
                    ]
                      .filter(Boolean)
                      .join(' · ')}
                  >
                    <span className="ud-health-dim-name">{d.label}</span>
                    {d.detail ? (
                      <em className="ud-health-dim-detail">{d.detail}</em>
                    ) : d.value != null && d.sample != null && d.sample > 0 && d.sample < 5 ? (
                      <em className="ud-health-dim-detail">样本不足</em>
                    ) : null}
                  </span>
                  <b className={`ud-health-dim-val is-${tone}`}>
                    {d.value != null ? `${Math.round(d.value)}%` : '—'}
                  </b>
                </div>
                <span className="ud-health-dim-track" title={d.value != null ? `${d.label} ${Math.round(d.value)}%（80% 健康基准线）` : undefined}>
                  <i
                    className={`ud-health-dim-bar is-${tone}`}
                    style={{ width: `${d.value == null ? 0 : Math.min(100, Math.max(4, d.value))}%` }}
                  />
                  <span className="ud-health-dim-mark" aria-hidden="true" />
                </span>
              </li>
            )
          })}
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
  // 图例在卡头右侧：构建=渐变蓝柱 / 部署=渐变绿柱 / 失败=红线圆点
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
  // 将 30 天 DORA 失败明细裁剪到当前趋势图的日期窗口（14 天），
  // 防止 30 天前的失败点撑开 14 天 X 轴或与上方构建/部署汇总口径不一致
  const filteredDoraDaily = useMemo(() => {
    const trendDates = [
      ...(data?.deployments ?? []).map((p) => p.date),
      ...(data?.builds ?? []).map((p) => p.date),
    ].sort()
    if (trendDates.length === 0) return []
    const dateSet = new Set(trendDates)
    const minDate = trendDates[0]
    const maxDate = trendDates[trendDates.length - 1]
    return (dora?.daily ?? []).filter(
      (d) => dateSet.has(d.date) || (d.date >= minDate && d.date <= maxDate),
    )
  }, [data, dora])

  // 失败红点与柱状图共用同一套日期轴：周视图下失败也按周聚合，
  // 否则按日键查询周起始日恒为空，红点全部丢失
  const failuresByDate = useMemo(() => {
    const daily = filteredDoraDaily.map((d) => ({ date: d.date, count: d.failures }))
    const points = grain === 'weekly' ? aggregateWeekly(daily) : daily
    return new Map(points.map((p) => [p.date, p.count]))
  }, [filteredDoraDaily, grain])

  useEffect(() => {
    const el = chartRef.current
    if (!el) return
    ensureUdChartTheme(theme)
    chartIns.current = echarts.init(el, chartThemeName(theme))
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
    const dateSet = new Set<string>([
      ...depSeries.map((p) => p.date),
      ...bldSeries.map((p) => p.date),
      ...[...failuresByDate.entries()].filter(([, cnt]) => cnt > 0).map(([d]) => d),
    ])
    const rawDates = [...dateSet].sort((a, b) => (a < b ? -1 : 1))
    const dates: string[] = []
    if (grain === 'daily' && rawDates.length >= 2) {
      const start = dayjs(rawDates[0])
      const end = dayjs(rawDates[rawDates.length - 1])
      const diffDays = end.diff(start, 'day')
      if (diffDays >= 1 && diffDays <= 60) {
        for (let i = 0; i <= diffDays; i += 1) {
          dates.push(start.add(i, 'day').format('YYYY-MM-DD'))
        }
      } else {
        dates.push(...rawDates)
      }
    } else {
      dates.push(...rawDates)
    }
    const depByDate = new Map(depSeries.map((p) => [p.date, p.count]))
    const bldByDate = new Map(bldSeries.map((p) => [p.date, p.count]))
    const labels = dates.map((d) => dayjs(d).format('MM-DD'))
    const depCounts = dates.map((d) => depByDate.get(d) ?? 0)
    const bldCounts = dates.map((d) => bldByDate.get(d) ?? 0)
    const failCounts = dates.map((d) => failuresByDate.get(d) ?? 0)

    const isDark = theme === 'dark'
    const buildColor = {
      type: 'linear' as const,
      x: 0,
      y: 0,
      x2: 0,
      y2: 1,
      colorStops: [
        { offset: 0, color: isDark ? '#60A5FA' : '#3B82F6' },
        { offset: 1, color: isDark ? 'rgba(59, 130, 246, 0.58)' : 'rgba(96, 165, 250, 0.72)' },
      ],
    }
    const deployColor = {
      type: 'linear' as const,
      x: 0,
      y: 0,
      x2: 0,
      y2: 1,
      colorStops: [
        { offset: 0, color: isDark ? '#34D399' : '#10B981' },
        { offset: 1, color: isDark ? 'rgba(16, 185, 129, 0.58)' : 'rgba(52, 211, 153, 0.72)' },
      ],
    }
    const failHex = palette.series[3]
    const failAreaColor = {
      type: 'linear' as const,
      x: 0,
      y: 0,
      x2: 0,
      y2: 1,
      colorStops: [
        { offset: 0, color: hexToRgba(failHex, isDark ? 0.22 : 0.16) },
        { offset: 1, color: hexToRgba(failHex, 0) },
      ],
    }
    const barW = grain === 'weekly' ? 22 : dates.length > 14 ? 10 : 13

    chartIns.current.setOption({
      animationDuration: 420,
      animationEasing: 'cubicOut',
      grid: { left: 34, right: 14, top: 18, bottom: 26 },
      tooltip: {
        trigger: 'axis',
        axisPointer: {
          type: 'shadow',
          shadowStyle: {
            color: isDark ? 'rgba(96, 165, 250, 0.08)' : 'rgba(37, 99, 235, 0.05)',
          },
        },
        backgroundColor: palette.tooltipBg,
        borderColor: palette.tooltipBorder,
        borderWidth: 1,
        textStyle: { color: palette.tooltipText, fontSize: 12 },
        padding: [10, 12],
        extraCssText: isDark
          ? 'box-shadow: 0 10px 28px rgba(0, 0, 0, 0.45); border-radius: 10px;'
          : 'box-shadow: 0 10px 28px rgba(15, 23, 42, 0.11); border-radius: 10px;',
      },
      xAxis: {
        type: 'category',
        data: labels,
        axisLine: { lineStyle: { color: palette.axisLine } },
        axisTick: { show: false },
        axisLabel: {
          color: palette.axisLabel,
          fontSize: 11,
          margin: 10,
          hideOverlap: true,
        },
      },
      yAxis: {
        type: 'value',
        min: 0,
        minInterval: 1,
        axisLabel: { color: palette.axisLabel, fontSize: 11 },
        splitLine: { lineStyle: { color: palette.splitLine, type: 'dashed' } },
      },
      series: [
        {
          name: '构建',
          type: 'bar',
          data: bldCounts,
          barWidth: barW,
          barGap: '26%',
          itemStyle: { color: buildColor, borderRadius: [5, 5, 0, 0] },
          emphasis: { focus: 'none', itemStyle: { opacity: 1 } },
        },
        {
          name: '部署',
          type: 'bar',
          data: depCounts,
          barWidth: barW,
          itemStyle: { color: deployColor, borderRadius: [5, 5, 0, 0] },
          emphasis: { focus: 'none', itemStyle: { opacity: 1 } },
        },
        {
          name: '部署失败',
          type: 'line',
          data: failCounts,
          smooth: 0.35,
          smoothMonotone: 'x',
          showAllSymbol: true,
          symbol: 'circle',
          symbolSize: (val: number) => (val > 0 ? 8 : 0),
          lineStyle: { width: 2, color: failHex },
          itemStyle: {
            color: failHex,
            borderColor: palette.tooltipBg,
            borderWidth: 2,
          },
          areaStyle: { color: failAreaColor },
          z: 5,
        },
      ],
    })
  }, [data, grain, theme, palette, failuresByDate])

  const empty = !data || (data.deployments.length === 0 && data.builds.length === 0)
  const sumB = (data?.builds ?? []).reduce((a, p) => a + p.count, 0)
  const sumD = (data?.deployments ?? []).reduce((a, p) => a + p.count, 0)
  const sumF = filteredDoraDaily.reduce((a, d) => a + d.failures, 0)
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
        <span className="ud-trend-chips">
          <span className="ud-trend-chip"><i className="is-build" />构建 <b>{sumB}</b></span>
          <span className="ud-trend-chip"><i className="is-deploy" />部署 <b>{sumD}</b></span>
          <span
            className={`ud-trend-chip${sumF > 0 ? ' is-fail-chip' : ''}`}
            title="统计 DORA 部署变更失败次数；构建失败请查看下方「失败原因分布」"
          >
            <i className="is-fail" />部署失败 <b>{sumF}</b>
          </span>
        </span>
      </div>
      <div ref={chartRef} style={{ width: '100%', flex: 1, minHeight: 220 }} />
      {trendsQuery.isError ? (
        <div className="ud-trend-empty">
          <span className="ud-trend-empty-t">趋势数据加载失败</span>
        </div>
      ) : empty ? (
        <div className="ud-trend-empty">
          <span className="ud-trend-empty-ic">📊</span>
          <span className="ud-trend-empty-t">暂无趋势数据</span>
          <span className="ud-trend-empty-s">发起一次构建或部署后自动生成</span>
        </div>
      ) : null}
    </div>
  )
}

// ============================================================
// 需要你处理：跨域待办队列（审批/环境异常/漂移/失败），按优先级排序
// ============================================================
