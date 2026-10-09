import { Spin, Tooltip } from 'antd'
import { DashboardOutlined, DatabaseOutlined, InfoCircleOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import StatCard from '../ui/StatCard'
import type { ResourceUsage } from '../../types/dashboard'

export default function ResourceUsageCard({
  query,
}: {
  query: { data?: ResourceUsage; isLoading: boolean; isError: boolean }
}) {
  const data = query.data
  const cpu = data?.cpu_percent ?? null
  const memory = data?.memory_rss_bytes ?? null
  const missing = query.isLoading ? '—' : '暂不可用'
  return (
    <section className="ud-resource-summary" aria-label="程序资源使用情况">
      <div className="ud-resource-heading">
        <span>程序资源</span>
        <Tooltip
          title={
            <>
              当前 UniDeploy 后端实例；CPU 100% 表示占用 1 个核心，内存为实际驻留内存（RSS）。
              {data && (
                <div>
                  更新于 {dayjs(data.sampled_at).format('HH:mm:ss')}
                  {data.sample_interval_seconds > 0 &&
                    `，CPU 为最近 ${Math.round(data.sample_interval_seconds)} 秒的平均值。`}
                </div>
              )}
            </>
          }
        >
          <button type="button" className="ud-resource-info" aria-label="资源统计口径">
            <InfoCircleOutlined />
          </button>
        </Tooltip>
        {query.isLoading && <Spin size="small" />}
        {query.isError && (
          <Tooltip title="资源数据获取失败，请点击顶部刷新按钮重试。已有数值为上次成功获取的数据。">
            <span className="ud-resource-error" role="alert">
              刷新失败
            </span>
          </Tooltip>
        )}
      </div>
      <div className="ud-resource-metrics">
        <StatCard
          variant="inline"
          title="CPU 使用率"
          icon={<DashboardOutlined />}
          value={cpu === null ? (data?.cpu_pending ? '采样中' : missing) : cpu.toFixed(1)}
          suffix={cpu === null ? undefined : '%'}
          tone="running"
        />
        <StatCard
          variant="inline"
          title="内存"
          icon={<DatabaseOutlined />}
          value={memory === null ? missing : (memory / 1024 / 1024).toFixed(1)}
          suffix={memory === null ? undefined : 'MiB'}
          tone="neutral"
        />
      </div>
    </section>
  )
}
