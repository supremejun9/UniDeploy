import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import * as echarts from 'echarts'
import {
  ArrowDownOutlined,
  ArrowUpOutlined,
  CheckCircleOutlined,
  CloseCircleOutlined,
  ReloadOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'
import {
  Button,
  Card,
  Col,
  Row,
  Space,
  Spin,
  Switch,
  Tag,
  Timeline,
  Tooltip,
  Typography,
} from 'antd'
import dayjs from 'dayjs'
import relativeTime from 'dayjs/plugin/relativeTime'
import 'dayjs/locale/zh-cn'
import {
  getDashboardActivity,
  getDashboardEnvironments,
  getDashboardOverview,
  getDashboardTrends,
} from '../api/dashboard'
import { formatDuration } from '../utils/format'
import type { DashboardActivity, DashboardOverview, DashboardTrends, EnvironmentHealth } from '../types/dashboard'

dayjs.extend(relativeTime)
dayjs.locale('zh-cn')

const AUTO_REFRESH_MS = 10000

const activityStatusMeta: Record<string, { color: string; text: string }> = {
  success: { color: '#52c41a', text: '成功' },
  failed: { color: '#ff4d4f', text: '失败' },
  aborted: { color: '#ff7a45', text: '中止' },
  rollback: { color: '#fa8c16', text: '回滚' },
  running: { color: '#1890ff', text: '进行中' },
  pending: { color: '#1890ff', text: '排队中' },
  pending_approval: { color: '#faad14', text: '待审批' },
  approved: { color: '#13c2c2', text: '已批准' },
  rejected: { color: '#8c8c8c', text: '已拒绝' },
}

export default function DashboardPage() {
  const navigate = useNavigate()
  const [autoRefresh, setAutoRefresh] = useState(true)

  const overviewQuery = useQuery({
    queryKey: ['dashboard-overview'],
    queryFn: getDashboardOverview,
  })
  const trendsQuery = useQuery({
    queryKey: ['dashboard-trends'],
    queryFn: getDashboardTrends,
  })
  const environmentsQuery = useQuery({
    queryKey: ['dashboard-environments'],
    queryFn: getDashboardEnvironments,
    refetchInterval: autoRefresh ? AUTO_REFRESH_MS * 6 : false,
  })
  const activityQuery = useQuery({
    queryKey: ['dashboard-activity'],
    queryFn: getDashboardActivity,
    refetchInterval: autoRefresh ? AUTO_REFRESH_MS : false,
  })

  // overview / trends 跟随总开关，独立节流：10s 过快但成本低，直接同步刷新
  useEffect(() => {
    if (!autoRefresh) return
    const timer = window.setInterval(() => {
      void overviewQuery.refetch()
      void trendsQuery.refetch()
    }, AUTO_REFRESH_MS)
    return () => window.clearInterval(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [autoRefresh])

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
        <Typography.Title level={4} style={{ margin: 0 }}>
          仪表盘
        </Typography.Title>
        <Space>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            自动刷新（10s）
          </Typography.Text>
          <Switch size="small" checked={autoRefresh} onChange={setAutoRefresh} />
          <Button
            icon={<ReloadOutlined />}
            size="small"
            onClick={() => {
              void overviewQuery.refetch()
              void trendsQuery.refetch()
              void environmentsQuery.refetch()
              void activityQuery.refetch()
            }}
          />
        </Space>
      </div>

      <OverviewCards query={overviewQuery} onNavigate={navigate} />

      <Row gutter={[16, 16]}>
        <Col xs={24} lg={14}>
          <Card title="近 7 天趋势" size="small">
            <TrendChart query={trendsQuery} />
          </Card>
        </Col>
        <Col xs={24} lg={10}>
          <Card title="环境健康" size="small">
            <EnvironmentList query={environmentsQuery} />
          </Card>
        </Col>
      </Row>

      <Card title="最近活动" size="small">
        <ActivityTimeline
          items={activityQuery.data}
          loading={activityQuery.isLoading}
          onSelect={(item) => navigate(item.detail_url)}
        />
      </Card>
    </Space>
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
      <Card size="small">
        <Spin style={{ display: 'block', margin: '24px auto' }} />
      </Card>
    )
  }

  const trend = (current: number, previous: number) => {
    if (previous === 0) return { icon: null, node: null }
    if (current >= previous) {
      const pct = Math.round(((current - previous) / previous) * 100)
      return {
        icon: <ArrowUpOutlined style={{ color: '#52c41a' }} />,
        node: <span style={{ color: '#52c41a', fontSize: 12 }}>较昨日 +{pct}%</span>,
      }
    }
    const pct = Math.round(((previous - current) / previous) * 100)
    return {
      icon: <ArrowDownOutlined style={{ color: '#ff4d4f' }} />,
      node: <span style={{ color: '#ff4d4f', fontSize: 12 }}>较昨日 -{pct}%</span>,
    }
  }

  const depTrend = trend(data.total_deployments_today, data.deployments_yesterday)
  const buildTrend = trend(data.total_builds_today, data.builds_yesterday)

  // 统计口径为 UTC 天，跳转筛选参数保持一致
  const todayStart = encodeURIComponent(`${new Date().toISOString().slice(0, 10)}T00:00:00Z`)
  const tomorrowStart = encodeURIComponent(`${new Date(Date.now() + 86400000).toISOString().slice(0, 10)}T00:00:00Z`)

  const cards = [
    {
      title: '应用总数',
      value: data.total_applications,
      icon: <ThunderboltOutlined style={{ color: '#1677ff' }} />,
      suffixNode: null,
      target: '/applications',
    },
    {
      title: '今日部署',
      value: data.total_deployments_today,
      icon: depTrend.icon,
      suffixNode: depTrend.node,
      target: `/deployments/history?start_time=${todayStart}&end_time=${tomorrowStart}`,
    },
    {
      title: '部署成功率',
      value: data.deployment_success_rate,
      suffix: '%',
      icon: <CheckCircleOutlined style={{ color: '#52c41a' }} />,
      suffixNode: null,
      target: '/deployments/history?status=success',
    },
    {
      title: '今日构建',
      value: data.total_builds_today,
      icon: buildTrend.icon,
      suffixNode: buildTrend.node,
      target: `/pipelines?created_after=${todayStart}&end_time=${tomorrowStart}`,
    },
    {
      title: '构建成功率',
      value: data.build_success_rate,
      suffix: '%',
      icon: <CheckCircleOutlined style={{ color: '#52c41a' }} />,
      suffixNode: null,
      target: '/pipelines?status=success',
    },
    {
      title: '平均部署耗时（30天）',
      value: data.avg_deployment_duration === null ? '-' : formatDuration(data.avg_deployment_duration),
      icon: <ThunderboltOutlined style={{ color: '#722ed1' }} />,
      suffixNode: null,
      target: '/deployments/history',
    },
  ]

  return (
    <Row gutter={[16, 16]}>
      {cards.map((card) => (
        <Col xs={12} md={8} xl={4} key={card.title}>
          <Card
            size="small"
            hoverable
            style={{ cursor: 'pointer' }}
            onClick={() => card.target && onNavigate(card.target)}
          >
            <Space style={{ justifyContent: 'space-between', width: '100%' }}>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {card.title}
              </Typography.Text>
              {card.icon}
            </Space>
            <div style={{ marginTop: 8 }}>
              <Typography.Title level={3} style={{ margin: 0 }}>
                {card.value}
                {card.suffix && (
                  <span style={{ fontSize: 14, color: 'rgba(0,0,0,0.45)' }}>{card.suffix}</span>
                )}
              </Typography.Title>
              {card.suffixNode}
            </div>
          </Card>
        </Col>
      ))}
    </Row>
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
    chartInstance.current = echarts.init(chartRef.current)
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
      tooltip: { trigger: 'axis' },
      legend: { data: ['部署', '构建'], top: 0 },
      grid: { left: 40, right: 16, top: 32, bottom: 24 },
      xAxis: { type: 'category', data: dates, boundaryGap: false },
      yAxis: { type: 'value', minInterval: 1 },
      series: [
        {
          name: '部署',
          type: 'line',
          smooth: true,
          data: trends.deployments.map((p) => p.count),
          itemStyle: { color: '#1677ff' },
          areaStyle: { opacity: 0.08 },
        },
        {
          name: '构建',
          type: 'line',
          smooth: true,
          data: trends.builds.map((p) => p.count),
          itemStyle: { color: '#52c41a' },
          areaStyle: { opacity: 0.08 },
        },
      ],
    })
  }, [trends])

  return (
    <div style={{ position: 'relative' }}>
      <div ref={chartRef} style={{ height: 260, opacity: query.isLoading ? 0.35 : 1 }} />
      {query.isLoading && (
        <Spin
          style={{ position: 'absolute', top: '50%', left: '50%', transform: 'translate(-50%, -50%)' }}
        />
      )}
    </div>
  )
}

function EnvironmentList({ query }: { query: QueryLike<EnvironmentHealth[]> }) {
  const envs = useMemo(() => query.data ?? [], [query.data])
  if (query.isLoading) {
    return <Spin style={{ display: 'block', margin: '60px auto' }} />
  }
  if (envs.length === 0) {
    return <Typography.Text type="secondary">暂无环境，请先在「环境管理」中配置</Typography.Text>
  }
  const statusMeta: Record<string, { color: string; text: string }> = {
    healthy: { color: 'success', text: '健康' },
    unhealthy: { color: 'error', text: '异常' },
    unknown: { color: 'default', text: '未知' },
  }
  return (
    <Row gutter={[12, 12]}>
      {envs.map((env) => {
        const meta = statusMeta[env.cluster_status] ?? statusMeta.unknown
        return (
          <Col xs={24} sm={12} key={env.environment}>
            <Card size="small" style={{ height: '100%' }}>
              <Space style={{ justifyContent: 'space-between', width: '100%', marginBottom: 8 }}>
                <Space>
                  <Typography.Text strong style={{ textTransform: 'uppercase' }}>
                    {env.environment}
                  </Typography.Text>
                  {!env.is_active && <Tag>已停用</Tag>}
                </Space>
                <Tag color={meta.color}>{meta.text}</Tag>
              </Space>
              <Space wrap size={[16, 4]} style={{ fontSize: 12, color: 'rgba(0,0,0,0.65)' }}>
                <Tooltip title="集群 Pod 总数（60s 缓存）">
                  <span>{env.total_pods} pods</span>
                </Tooltip>
                <span>24h 部署 {env.deployments_last_24h}</span>
                <span>成功率 {env.deployment_success_rate}%</span>
                {env.degraded_apps > 0 ? (
                  <span style={{ color: '#ff4d4f' }}>
                    <CloseCircleOutlined /> {env.degraded_apps} 个应用降级
                  </span>
                ) : null}
              </Space>
            </Card>
          </Col>
        )
      })}
    </Row>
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
  if (loading) {
    return <Spin style={{ display: 'block', margin: '40px auto' }} />
  }
  const list = items ?? []
  if (list.length === 0) {
    return <Typography.Text type="secondary">暂无活动记录</Typography.Text>
  }
  return (
    <Timeline
      items={list.map((item) => {
        const meta = activityStatusMeta[item.status] ?? { color: 'gray', text: item.status }
        const isBuild = item.type === 'build'
        const verb = isBuild ? '构建' : '部署'
        const target = item.image_tag
          ? `${item.application_name} ${item.image_tag}${item.environment ? ` → ${item.environment}` : ''}`
          : `${item.application_name}${item.build_number ? ` #${item.build_number}` : ''}`
        return {
          color: meta.color,
          children: (
            <span
              style={{ cursor: 'pointer' }}
              onClick={() => onSelect(item)}
              role="button"
              tabIndex={0}
              onKeyDown={(e) => e.key === 'Enter' && onSelect(item)}
            >
              <Typography.Text strong>{item.operator}</Typography.Text>{' '}
              {verb} <Typography.Text code>{target}</Typography.Text>{' '}
              <Tag color={meta.color} style={{ marginInlineEnd: 4 }}>
                {meta.text}
              </Tag>
              {item.duration_seconds !== null && (
                <Typography.Text type="secondary">{formatDuration(item.duration_seconds)}</Typography.Text>
              )}
              <Typography.Text type="secondary" style={{ marginLeft: 8, fontSize: 12 }}>
                {dayjs(item.created_at).fromNow()}
              </Typography.Text>
            </span>
          ),
        }
      })}
    />
  )
}
