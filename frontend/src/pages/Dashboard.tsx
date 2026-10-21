import { useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts'
import {
  AppstoreOutlined,
  BarChartOutlined,
  ClockCircleOutlined,
  CloudServerOutlined,
  CodeOutlined,
  DeploymentUnitOutlined,
  FileTextOutlined,
  PieChartOutlined,
  RocketOutlined,
  SettingOutlined,
  CloseCircleOutlined,
  InfoCircleOutlined,
  ReloadOutlined,
  HistoryOutlined,
} from '@ant-design/icons'
import {
  Badge,
  Button,
  Col,
  Popover,
  Pagination,
  Row,
  Space,
  Skeleton,
  Spin,
  Switch,
  Timeline,
  Tooltip,
  Typography,
} from 'antd'
import dayjs from 'dayjs'
import relativeTime from 'dayjs/plugin/relativeTime'
import 'dayjs/locale/zh-cn'
import {
  getDashboardActivity,
  getDashboardDrift,
  getDashboardDora,
  getDashboardEnvironments,
  getDashboardOverview,
  getDashboardTrends,
  getDashboardResources,
} from '../api/dashboard'
import ResourceUsageCard from '../components/dashboard/ResourceUsageCard'
import { formatDuration } from '../utils/format'
import GlassCard from '../components/ui/GlassCard'
import EmptyState from '../components/EmptyState'
import Reveal from '../components/ui/Reveal'
import StatCard from '../components/ui/StatCard'
import StatusPill from '../components/ui/StatusPill'
import type { PillTone } from '../components/ui/StatusPill'
import { ensureUdChartTheme } from '../theme/echartsTheme'
import { colors, darkColors, hexToRgba } from '../theme/tokens'
import { useThemeStore } from '../stores/themeStore'
import type {
  DashboardActivity,
  DashboardOverview,
  DashboardTrends,
  DoraSummary,
  DriftSummary,
  EnvironmentHealth,
} from '../types/dashboard'

dayjs.extend(relativeTime)
dayjs.locale('zh-cn')
ensureUdChartTheme()
// SSE 推送常态驱动刷新（useSSEInvalidation），轮询仅作断线/丢推送的 60s 兜底
const POLL_FALLBACK_MS = 60000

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
  neutral: colors.neutral,
}

export default function DashboardPage() {
  const navigate = useNavigate()
  const [autoRefresh, setAutoRefresh] = useState(true)
  // R29：漂移应用列表展开态（默认收起，角标点击展开）
  const [showDrift, setShowDrift] = useState(false)

  const overviewQuery = useQuery({
    queryKey: ['dashboard-overview'],
    queryFn: getDashboardOverview,
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })
  const trendsQuery = useQuery({
    queryKey: ['dashboard-trends'],
    queryFn: getDashboardTrends,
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
  // R28：DORA 四指标（30 天窗口）与 R29 漂移列表
  const doraQuery = useQuery({
    queryKey: ['dashboard-dora'],
    queryFn: () => getDashboardDora(30),
  })
  const driftQuery = useQuery({
    queryKey: ['dashboard-drift'],
    queryFn: getDashboardDrift,
    refetchInterval: autoRefresh ? POLL_FALLBACK_MS : false,
  })

  return (
    <div className="ud-dashboard">
      <div className="ud-dashboard-heading">
        <div>
          <Typography.Title level={1}>仪表盘</Typography.Title>
          <Typography.Text type="secondary">全环境发布状态与交付效能一览</Typography.Text>
        </div>
        <div className="ud-dashboard-refresh">
          <span>自动刷新（资源 10s / 活动 60s）</span>
          <Switch
            size="small"
            aria-label="自动刷新"
            checked={autoRefresh}
            onChange={setAutoRefresh}
          />
          <Button
            aria-label="刷新仪表盘"
            icon={<ReloadOutlined />}
            onClick={() => {
              void overviewQuery.refetch()
              void trendsQuery.refetch()
              void environmentsQuery.refetch()
              void activityQuery.refetch()
              void resourcesQuery.refetch()
            }}
          />
        </div>
      </div>

      <OverviewCards query={overviewQuery} onNavigate={navigate} />

      <div className="ud-dashboard-middle">
        <Reveal delay={120}>
          <GlassCard title={<PanelTitle icon={<BarChartOutlined />}>近 7 天趋势</PanelTitle>}>
            <TrendChart query={trendsQuery} />
          </GlassCard>
        </Reveal>
        <Reveal delay={180}>
          <GlassCard
            title={
              // R29：漂移应用角标，点击展开 OutOfSync 列表
              <Space
                style={{ cursor: (driftQuery.data?.drift_apps ?? 0) > 0 ? 'pointer' : 'default' }}
                onClick={() => {
                  if ((driftQuery.data?.drift_apps ?? 0) > 0) setShowDrift((v) => !v)
                }}
              >
                <PanelTitle icon={<CloudServerOutlined />}>环境健康</PanelTitle>
                {(driftQuery.data?.drift_apps ?? 0) > 0 && (
                  <Badge count={driftQuery.data?.drift_apps} color={colors.warning} />
                )}
              </Space>
            }
          >
            <EnvironmentList query={environmentsQuery} />
            {showDrift && <DriftList summary={driftQuery.data} loading={driftQuery.isLoading} />}
            <ResourceUsageCard query={resourcesQuery} />
          </GlassCard>
        </Reveal>
      </div>

      <Reveal delay={240}>
        <DoraSection query={doraQuery} />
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
}

function OverviewCards({
  query,
  onNavigate,
}: {
  query: QueryLike<DashboardOverview>
  onNavigate: (path: string) => void
}) {
  const data = query.data
  if (!data) {
    return (
      <GlassCard>
        <Skeleton.Input active size="small" />
      </GlassCard>
    )
  }

  const trend = (current: number, previous: number) => {
    if (previous === 0) return null
    if (current >= previous) {
      const pct = Math.round(((current - previous) / previous) * 100)
      return <span style={{ color: colors.success, fontSize: 12 }}>较昨日 +{pct}%</span>
    }
    const pct = Math.round(((previous - current) / previous) * 100)
    return <span style={{ color: colors.error, fontSize: 12 }}>较昨日 -{pct}%</span>
  }

  const depTrend = trend(data.total_deployments_today, data.deployments_yesterday)
  const buildTrend = trend(data.total_builds_today, data.builds_yesterday)

  // 统计口径为 UTC 天，跳转筛选参数保持一致
  const todayStart = encodeURIComponent(`${new Date().toISOString().slice(0, 10)}T00:00:00Z`)
  const tomorrowStart = encodeURIComponent(
    `${new Date(Date.now() + 86400000).toISOString().slice(0, 10)}T00:00:00Z`,
  )

  const cards = [
    {
      title: '应用总数',
      value: data.total_applications,
      icon: <AppstoreOutlined />,
      tone: 'running' as PillTone,
      trend: null,
      target: '/applications',
    },
    {
      title: '今日部署',
      value: data.total_deployments_today,
      icon: <RocketOutlined />,
      tone: 'running' as PillTone,
      trend: depTrend,
      target: `/records?tab=deploys&start_time=${todayStart}&end_time=${tomorrowStart}`,
    },
    {
      title: '部署成功率',
      value: data.deployment_success_rate,
      suffix: '%',
      icon: <PieChartOutlined />,
      tone: 'running' as PillTone,
      trend: null,
      target: '/records?tab=deploys&status=success',
    },
    {
      title: '今日构建',
      value: data.total_builds_today,
      icon: <CodeOutlined />,
      tone: 'running' as PillTone,
      trend: buildTrend,
      target: `/records?tab=builds&created_after=${todayStart}&end_time=${tomorrowStart}`,
    },
    {
      title: '构建成功率',
      value: data.build_success_rate,
      suffix: '%',
      icon: <PieChartOutlined />,
      tone: 'running' as PillTone,
      trend: null,
      target: '/records?tab=builds&status=success',
    },
    {
      title: '平均部署耗时（30天）',
      value:
        data.avg_deployment_duration === null ? '-' : formatDuration(data.avg_deployment_duration),
      icon: <ClockCircleOutlined />,
      tone: 'running' as PillTone,
      trend: null,
      target: '/records?tab=deploys',
    },
  ]

  const groups = [
    { title: '发布概览', icon: <DeploymentUnitOutlined />, cards: cards.slice(0, 3) },
    { title: '构建与效率', icon: <SettingOutlined />, cards: cards.slice(3) },
  ]

  return (
    <div className="ud-overview-groups">
      {groups.map((group, i) => (
        <Reveal delay={i * 60} key={group.title}>
          <GlassCard
            title={
              <PanelTitle icon={group.icon} green>
                {group.title}
              </PanelTitle>
            }
          >
            <div className="ud-overview-metrics">
              {group.cards.map((card) => (
                <StatCard
                  key={card.title}
                  variant="inline"
                  title={card.title}
                  value={card.value}
                  suffix={card.suffix}
                  icon={card.icon}
                  tone={card.tone}
                  trend={card.trend ?? undefined}
                  onClick={() => onNavigate(card.target)}
                />
              ))}
            </div>
          </GlassCard>
        </Reveal>
      ))}
    </div>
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

function TrendChart({ query }: { query: QueryLike<DashboardTrends> }) {
  const mode = useThemeStore((state) => state.mode)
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

  // 初始化与 setOption 解耦：API 趋势数据就绪后再渲染（含后续每次刷新）
  useEffect(() => {
    if (!chartInstance.current || !trends) return
    const dates = trends.deployments.map((p) => p.date.slice(5))
    chartInstance.current.setOption({
      tooltip: {
        trigger: 'axis',
        backgroundColor: mode === 'dark' ? darkColors.elevated : '#FFFFFF',
        borderColor: mode === 'dark' ? darkColors.border : '#E4E4E7',
        textStyle: { color: mode === 'dark' ? darkColors.textPrimary : colors.textPrimary },
      },
      legend: {
        data: ['部署', '构建'],
        top: 0,
        right: 0,
        textStyle: { color: mode === 'dark' ? darkColors.textSecondary : colors.textSecondary },
      },
      grid: { left: 40, right: 16, top: 32, bottom: 24 },
      xAxis: {
        type: 'category', data: dates, boundaryGap: false,
        axisLabel: { color: mode === 'dark' ? darkColors.textTertiary : colors.textTertiary },
        axisLine: { lineStyle: { color: mode === 'dark' ? darkColors.border : '#E4E4E7' } },
      },
      yAxis: {
        type: 'value',
        minInterval: 1,
        axisLabel: { color: mode === 'dark' ? darkColors.textTertiary : colors.textTertiary },
        splitLine: { lineStyle: { color: mode === 'dark' ? darkColors.border : '#F4F4F5' } },
      },
      series: [
        {
          name: '部署',
          type: 'line',
          smooth: true,
          data: trends.deployments.map((p) => p.count),
          itemStyle: { color: colors.primary },
          lineStyle: { color: colors.primary },
          areaStyle: fadeArea(colors.primary),
        },
        {
          name: '构建',
          type: 'line',
          smooth: true,
          data: trends.builds.map((p) => p.count),
          itemStyle: { color: colors.success },
          lineStyle: { color: colors.success },
          areaStyle: fadeArea(colors.success),
        },
      ],
    })
  }, [trends, mode])

  return (
    <div className="ud-trend-chart">
      <div ref={chartRef} style={{ height: 230, opacity: query.isLoading ? 0.35 : 1 }} />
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

function EnvironmentList({ query }: { query: QueryLike<EnvironmentHealth[]> }) {
  const envs = useMemo(() => query.data ?? [], [query.data])
  if (query.isLoading) {
    return <Skeleton active paragraph={{ rows: 4 }} title={false} />
  }
  if (envs.length === 0) {
    return <EmptyState description="暂无环境，请先在「环境管理」中配置" />
  }
  const statusMeta: Record<string, { tone: PillTone; text: string }> = {
    healthy: { tone: 'success', text: '健康' },
    unhealthy: { tone: 'error', text: '异常' },
    unknown: { tone: 'neutral', text: '未知' },
  }
  return (
    <div className="ud-environment-list">
      {envs.map((env) => {
        const meta = statusMeta[env.cluster_status] ?? statusMeta.unknown
        return (
          <div className="ud-environment-card" key={env.environment}>
            <Space style={{ justifyContent: 'space-between', width: '100%' }}>
              <Space>
                <Typography.Text strong className="ud-environment-name">
                  {env.environment}
                </Typography.Text>
                {!env.is_active && <StatusPill tone="neutral">已停用</StatusPill>}
              </Space>
              <StatusPill tone={meta.tone}>{meta.text}</StatusPill>
            </Space>
            <div className="ud-environment-stats">
              <span>
                <Tooltip title="集群 Pod 总数（60s 缓存）">{env.total_pods} pods</Tooltip>
              </span>
              <span>24h 部署 {env.deployments_last_24h}</span>
              <span>成功率 {env.deployment_success_rate}%</span>
            </div>
            {env.degraded_apps > 0 && (
              <div className="ud-environment-degraded">
                <CloseCircleOutlined /> {env.degraded_apps} 个应用降级
              </div>
            )}
          </div>
        )
      })}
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
  const [page, setPage] = useState(1)
  const list = useMemo(
    () =>
      [...(items ?? [])]
        .sort((a, b) => dayjs(b.created_at).valueOf() - dayjs(a.created_at).valueOf())
        .slice(0, 20),
    [items],
  )
  const currentPage = Math.min(page, Math.max(1, Math.ceil(list.length / 10)))
  if (loading) {
    return <Skeleton active paragraph={{ rows: 5 }} title={false} />
  }
  if (list.length === 0) {
    return <EmptyState description="暂无活动记录" />
  }
  return (
    <>
      <Timeline
        items={list.slice((currentPage - 1) * 10, currentPage * 10).map((item) => {
          const meta = activityStatusMeta[item.status] ?? {
            tone: 'neutral' as PillTone,
            text: item.status,
          }
          const isBuild = item.type === 'build'
          const verb = isBuild ? '构建' : '部署'
          const target = item.image_tag
            ? `${item.application_name} ${item.image_tag}${item.environment ? ` → ${item.environment}` : ''}`
            : `${item.application_name}${item.build_number ? ` #${item.build_number}` : ''}`
          return {
            color: toneHex[meta.tone],
            children: (
              <span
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
                  {dayjs(item.created_at).fromNow()}
                </Typography.Text>
              </span>
            ),
          }
        })}
      />
      <Pagination
        current={currentPage}
        pageSize={10}
        total={list.length}
        onChange={setPage}
        showSizeChanger={false}
        showTotal={(total) => `最近 ${total} 条活动 · 每页 10 条`}
        style={{ display: 'flex', justifyContent: 'flex-end', flexWrap: 'wrap' }}
      />
    </>
  )
}

// DoraSection DORA 四指标卡片区（R28）：四个数值 + 30 天逐日部署/失败迷你趋势；
// lead time 为近似口径，口径全文在接口 methodology 字段，此处以信息图标悬浮展示
function DoraSection({ query }: { query: QueryLike<DoraSummary> }) {
  const data = query.data
  const methodology = data?.methodology ?? ''
  return (
    <GlassCard
      title={
        <Space>
          <PanelTitle icon={<BarChartOutlined />}>DORA 指标（{data?.days ?? 30} 天）</PanelTitle>
          {methodology && (
            <Popover content={<div style={{ maxWidth: 420 }}>{methodology}</div>} title="统计口径">
              <InfoCircleOutlined style={{ color: colors.textTertiary }} />
            </Popover>
          )}
        </Space>
      }
      style={{ marginBottom: 0 }}
    >
      {!data ? (
        <Spin style={{ display: 'block', margin: '24px auto' }} />
      ) : (
        <Row gutter={[16, 16]}>
          <Col xs={12} md={6}>
            <div className="ud-dora-metric">
              <StatCard
                variant="inline"
                title="部署频率"
                icon={<RocketOutlined />}
                // 频率为小数（如 1.5），滚动取整会失真，按字符串直显
                value={String(data.deployment_frequency)}
                suffix="次/天"
                tone="running"
              />
            </div>
          </Col>
          <Col xs={12} md={6}>
            <div className="ud-dora-metric">
              <StatCard
                variant="inline"
                title="变更前置时长（中位）"
                icon={<ClockCircleOutlined />}
                value={
                  data.lead_time_seconds === null
                    ? '-'
                    : formatDuration(Math.round(data.lead_time_seconds))
                }
                tone="running"
              />
            </div>
          </Col>
          <Col xs={12} md={6}>
            <div className="ud-dora-metric">
              <StatCard
                variant="inline"
                title="MTTR（中位）"
                icon={<HistoryOutlined />}
                value={
                  data.mttr_seconds === null ? '-' : formatDuration(Math.round(data.mttr_seconds))
                }
                tone="warning"
              />
            </div>
          </Col>
          <Col xs={12} md={6}>
            <div className="ud-dora-metric">
              <StatCard
                variant="inline"
                title="变更失败率"
                icon={<CloseCircleOutlined />}
                value={(data.change_failure_rate * 100).toFixed(1)}
                suffix="%"
                tone={data.change_failure_rate > 0.15 ? 'error' : 'success'}
              />
            </div>
          </Col>
          <Col span={24}>
            <DoraTrend daily={data.daily} />
          </Col>
        </Row>
      )}
    </GlassCard>
  )
}

// DoraTrend 30 天逐日 success/failed 迷你趋势（复用 ECharts，容器常驻模式同 TrendChart）
function DoraTrend({
  daily,
}: {
  daily: { date: string; deployments: number; failures: number }[]
}) {
  const mode = useThemeStore((state) => state.mode)
  const chartRef = useRef<HTMLDivElement>(null)
  const chartInstance = useRef<echarts.ECharts | null>(null)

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
    if (!chartInstance.current || !daily) return
    chartInstance.current.setOption({
      tooltip: {
        trigger: 'axis',
        backgroundColor: mode === 'dark' ? darkColors.elevated : '#FFFFFF',
        borderColor: mode === 'dark' ? darkColors.border : '#E4E4E7',
        textStyle: { color: mode === 'dark' ? darkColors.textPrimary : colors.textPrimary },
      },
      legend: {
        data: ['成功部署', '失败部署'], top: 0,
        textStyle: { color: mode === 'dark' ? darkColors.textSecondary : colors.textSecondary },
      },
      grid: { left: 40, right: 16, top: 32, bottom: 24 },
      xAxis: {
        type: 'category', data: daily.map((p) => p.date.slice(5)), boundaryGap: false,
        axisLabel: { color: mode === 'dark' ? darkColors.textTertiary : colors.textTertiary },
        axisLine: { lineStyle: { color: mode === 'dark' ? darkColors.border : '#E4E4E7' } },
      },
      yAxis: {
        type: 'value', minInterval: 1,
        axisLabel: { color: mode === 'dark' ? darkColors.textTertiary : colors.textTertiary },
        splitLine: { lineStyle: { color: mode === 'dark' ? darkColors.border : '#F4F4F5' } },
      },
      series: [
        {
          name: '成功部署',
          type: 'line',
          smooth: true,
          data: daily.map((p) => p.deployments),
          itemStyle: { color: colors.success },
          lineStyle: { color: colors.success },
          areaStyle: fadeArea(colors.success, 0.14),
        },
        {
          name: '失败部署',
          type: 'line',
          smooth: true,
          data: daily.map((p) => p.failures),
          itemStyle: { color: colors.error },
          lineStyle: { color: colors.error },
        },
      ],
    })
  }, [daily, mode])

  return <div ref={chartRef} style={{ height: 180 }} />
}

// DriftList 漂移应用列表（R29）：环境健康角标点击展开，仅在有漂移数据时渲染内容
function DriftList({ summary, loading }: { summary?: DriftSummary; loading: boolean }) {
  if (loading) {
    return <Spin style={{ display: 'block', margin: '16px auto' }} />
  }
  const items = summary?.items ?? []
  if (items.length === 0) {
    return (
      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
        当前无 OutOfSync 漂移应用
      </Typography.Text>
    )
  }
  return (
    <div style={{ marginTop: 12 }}>
      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
        漂移应用（OutOfSync，60s 缓存）
      </Typography.Text>
      {items.map((item) => (
        <div
          key={`${item.environment}/${item.application}`}
          style={{
            display: 'flex',
            justifyContent: 'space-between',
            padding: '4px 0',
            fontSize: 12,
          }}
        >
          <Space>
            <Typography.Text strong>{item.application}</Typography.Text>
            <StatusPill tone="neutral">{item.environment}</StatusPill>
          </Space>
          <Typography.Text type="secondary">
            {dayjs(item.checked_at).fromNow()} 检出
          </Typography.Text>
        </div>
      ))}
    </div>
  )
}
