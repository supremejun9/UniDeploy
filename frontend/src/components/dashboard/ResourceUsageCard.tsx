import { useEffect, useRef } from 'react'
import * as echarts from 'echarts'
import { Alert, Spin, Typography } from 'antd'
import { BarChartOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import GlassCard from '../ui/GlassCard'
import { colors } from '../../theme/tokens'
import { ensureUdChartTheme } from '../../theme/echartsTheme'
import type { ResourceUsage } from '../../types/dashboard'

ensureUdChartTheme()

export default function ResourceUsageCard({
  query,
}: {
  query: {
    data?: ResourceUsage
    isLoading: boolean
    isError: boolean
  }
}) {
  const data = query.data
  return (
    <GlassCard
      title={
        <span className="ud-panel-title">
          <span className="ud-panel-icon" aria-hidden="true">
            <BarChartOutlined />
          </span>
          程序资源使用情况
        </span>
      }
    >
      <Typography.Paragraph type="secondary">
        当前 UniDeploy 后端实例 · CPU 100% 表示占用 1 个核心 · 内存为进程实际驻留内存（RSS）
      </Typography.Paragraph>
      {query.isError && (
        <Alert type="warning" showIcon message="资源数据获取失败，请点击刷新重试" />
      )}
      {query.isLoading && <Spin style={{ display: 'block', margin: '40px auto' }} />}
      {data && (
        <>
          <div className="ud-resource-values">
            <Typography.Text>
              CPU：
              <strong>
                {data.cpu_percent === null
                  ? data.cpu_pending
                    ? '采样中'
                    : '暂不可用'
                  : `${data.cpu_percent.toFixed(1)}%`}
              </strong>
            </Typography.Text>
            <Typography.Text>
              内存：
              <strong>
                {data.memory_rss_bytes === null
                  ? '暂不可用'
                  : `${(data.memory_rss_bytes / 1024 / 1024).toFixed(1)} MiB`}
              </strong>
            </Typography.Text>
          </div>
          <ResourceChart data={data} />
          <Typography.Text type="secondary">
            更新于 {dayjs(data.sampled_at).format('HH:mm:ss')}
            {data.sample_interval_seconds > 0 &&
              ` · CPU 为最近 ${Math.round(data.sample_interval_seconds)} 秒的平均使用率`}
            {query.isError && ' · 当前显示上次成功获取的数据'}
          </Typography.Text>
        </>
      )}
    </GlassCard>
  )
}

function ResourceChart({ data }: { data: ResourceUsage }) {
  const ref = useRef<HTMLDivElement>(null)
  const chart = useRef<echarts.ECharts | null>(null)
  useEffect(() => {
    if (!ref.current) return
    chart.current = echarts.init(ref.current, 'ud')
    const resize = () => chart.current?.resize()
    window.addEventListener('resize', resize)
    const observer = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(resize)
    observer?.observe(ref.current)
    return () => {
      observer?.disconnect()
      window.removeEventListener('resize', resize)
      chart.current?.dispose()
      chart.current = null
    }
  }, [])
  useEffect(() => {
    const cpu = data.cpu_percent === null ? null : Number(data.cpu_percent.toFixed(1))
    const memory =
      data.memory_rss_bytes === null
        ? null
        : Number((data.memory_rss_bytes / 1024 / 1024).toFixed(1))
    chart.current?.setOption({
      tooltip: { trigger: 'item', valueFormatter: (value: number | string) => String(value) },
      grid: [
        { left: 36, right: 42, top: 8, height: 55 },
        { left: 36, right: 42, top: 112, height: 55 },
      ],
      xAxis: [
        {
          type: 'value',
          gridIndex: 0,
          min: 0,
          max: Math.max(100, Math.ceil((cpu ?? 0) / 100) * 100),
          splitNumber: 2,
          axisLabel: { formatter: '{value}%', hideOverlap: true },
        },
        {
          type: 'value',
          gridIndex: 1,
          min: 0,
          minInterval: 1,
          splitNumber: 2,
          axisLabel: { formatter: '{value}', hideOverlap: true },
          name: 'MiB',
        },
      ],
      yAxis: [
        { type: 'category', gridIndex: 0, data: ['CPU'] },
        { type: 'category', gridIndex: 1, data: ['内存'] },
      ],
      series: [
        {
          name: 'CPU（%）',
          type: 'bar',
          xAxisIndex: 0,
          yAxisIndex: 0,
          data: [cpu],
          barWidth: 24,
          showBackground: true,
          itemStyle: { color: colors.primary, borderRadius: [0, 5, 5, 0] },
          label: { show: false },
        },
        {
          name: '内存（MiB）',
          type: 'bar',
          xAxisIndex: 1,
          yAxisIndex: 1,
          data: [memory],
          barWidth: 24,
          showBackground: true,
          itemStyle: { color: colors.success, borderRadius: [0, 5, 5, 0] },
          label: { show: false },
        },
      ],
    })
  }, [data])
  return (
    <div ref={ref} style={{ height: 205 }} role="img" aria-label="程序 CPU 和内存使用情况柱状图" />
  )
}
