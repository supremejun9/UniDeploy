import { Tooltip } from 'antd'
import { InfoCircleOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import type { ResourceUsage } from '../../types/dashboard'

// CPU > 80% 数值拉预警色
const CPU_WARN = 80

export default function ResourceUsageCard({
  query,
}: {
  query: { data?: ResourceUsage; isLoading: boolean; isError: boolean }
}) {
  const data = query.data
  const cpu = data?.cpu_percent ?? null
  const memory = data?.memory_rss_bytes ?? null
  const cpuText = cpu === null ? (data?.cpu_pending ? '采样中' : '—') : cpu.toFixed(1)

  return (
    <section className="ud-resource-summary" aria-label="程序资源使用情况">
      <div className="ud-resource-heading">
        <span>程序资源</span>
        <Tooltip
          title={
            <>
              口径：当前 UniDeploy 后端实例。CPU 100% 表示占用 1 个核心，内存为实际驻留内存（RSS）；
              集群级分配使用率需接入 K8s allocatable 指标，暂未提供。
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
        {query.isError && (
          <Tooltip title="资源数据获取失败，请点击顶部刷新按钮重试。已有数值为上次成功获取的数据。">
            <span className="ud-resource-error" role="alert">
              刷新失败
            </span>
          </Tooltip>
        )}
      </div>
      <div className="ud-resource-metrics">
        <div className="ud-resource-cell">
          <span className="ud-resource-name">CPU 使用率</span>
          <span
            className="ud-resource-val"
            style={cpu !== null && cpu > CPU_WARN ? { color: 'var(--ud-error)' } : undefined}
          >
            {cpuText}
            {cpu !== null && <span className="ud-resource-unit">%</span>}
          </span>
          {cpu !== null && (
            <div className="ud-resource-bar" aria-hidden="true">
              <i
                style={{
                  width: `${Math.min(100, Math.max(1.5, cpu))}%`,
                  background: cpu > CPU_WARN ? 'var(--ud-error)' : 'var(--ud-primary)',
                }}
              />
            </div>
          )}
        </div>
        <div className="ud-resource-cell">
          <span className="ud-resource-name">内存</span>
          <span className="ud-resource-val">
            {memory === null ? '—' : (memory / 1024 / 1024).toFixed(1)}
            {memory !== null && <span className="ud-resource-unit"> MiB</span>}
          </span>
        </div>
      </div>
    </section>
  )
}
