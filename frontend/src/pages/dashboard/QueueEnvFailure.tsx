import { ensureUdChartTheme } from '../../theme/echartsTheme'
import { Skeleton } from 'antd'
import EmptyState from '../../components/EmptyState'
import type { EnvironmentHealth, FailureReasonsResult } from '../../types/dashboard'
import type { DeploymentRecord } from '../../types/deployment'

ensureUdChartTheme()

const APPROVAL_SLA_MS = 4 * 3600_000

interface QueueItem {
  key: string
  title: string
  sub: string
  count: number
  hot?: boolean
  to: string
}

export function buildQueue(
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
      to: 'drift-governance',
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

export function QueueExtra({ queue }: { queue: QueueItem[] }) {
  const hot = queue.filter((q) => q.hot).reduce((a, q) => a + q.count, 0)
  if (queue.length === 0) return <span className="ud-panel-note">全部清空</span>
  return (
    <span className="ud-queue-extra">
      <span className="ud-panel-note">{queue.reduce((a, q) => a + q.count, 0)} 项</span>
      {hot > 0 && (
        <span className="ud-queue-hotpill"><i className="ud-queue-hotdot" />{hot} 项紧急</span>
      )}
    </span>
  )
}

export function QueueCard({ queue, onNavigate }: { queue: QueueItem[]; onNavigate: (to: string) => void }) {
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
          <button
            type="button"
            className={`ud-queue-item${q.hot ? ' is-hot' : ''}`}
            onClick={() => onNavigate(q.to)}
          >
            <i className="ud-queue-bar" aria-hidden="true" />
            <span className="ud-queue-copy">
              <span className="ud-queue-title">
                {q.title}
                {q.hot && <em className="ud-queue-hot">紧急</em>}
              </span>
              <span className="ud-queue-sub">{q.sub}</span>
            </span>
            <span className="ud-queue-count">{q.count}</span>
            <span className="ud-queue-go" aria-hidden="true">›</span>
          </button>
        </li>
      ))}
      <li className="ud-queue-foot">
        按优先级排序，处理后自动消失
        <span className="ud-queue-foot-sp" />
        <a className="ud-panel-extra" onClick={() => onNavigate('/deployments/pending-approvals')}>
          全部处理 →
        </a>
      </li>
    </ul>
  )
}

// ============================================================
// 环境状态：行式矩阵（pods / 近 24h 成功率 / GitOps 同步态）
// ============================================================
export function EnvMatrix({
  query,
  drift,
  driftUnavailable,
  syncVisible,
}: {
  query: { data?: EnvironmentHealth[]; isLoading: boolean; isError: boolean }
  drift?: { total_apps: number; drift_apps: number; unavailable_envs?: string[]; items: { environment: string }[] }
  /** drift 查询本身失败：所有环境同步态均为未知，不得默认「已同步」 */
  driftUnavailable?: boolean
  syncVisible: boolean
}) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  const envs = query.data ?? []
  if (query.isError || envs.length === 0) {
    return <EmptyState description="连接集群环境后此处展示各环境运行态" />
  }
  const driftEnvs = new Set((drift?.items ?? []).map((i) => i.environment))
  const unavailableEnvs = new Set(drift?.unavailable_envs ?? [])
  const syncStateOf = (env: string): 'sync' | 'drift' | 'unknown' => {
    if (driftUnavailable || unavailableEnvs.has(env)) return 'unknown'
    return driftEnvs.has(env) ? 'drift' : 'sync'
  }
  const syncText = { sync: '已同步', drift: '待同步', unknown: '未知' } as const
  return (
    <div className="ud-envmat">
      <div className="ud-envmat-head" aria-hidden="true">
        <span>环境</span>
        <span>Pods</span>
        <span>成功率</span>
        {syncVisible && <span>同步</span>}
      </div>
      {envs.map((e) => {
        const ok = e.cluster_status === 'healthy'
        const sync = syncStateOf(e.environment)
        return (
          <div key={e.environment} className="ud-envmat-row">
            <span className="ud-envmat-name">
              <span className={`ud-envmat-pill is-${ok ? 'ok' : 'bad'}`}>
                <i aria-hidden="true" />{ok ? '健康' : '异常'}
              </span>
              <span className="ud-envmat-envname">{e.environment}</span>
            </span>
            <span className="ud-envmat-num">
              {e.total_pods} <small>Pods</small>
            </span>
            <span className="ud-envmat-rate">
              <span className="ud-envmat-track">
                <i
                  className="ud-envmat-bar"
                  style={{
                    width: `${e.deployment_success_rate == null ? 0 : Math.min(100, e.deployment_success_rate)}%`,
                  }}
                />
              </span>
              <em>
                {e.deployment_success_rate != null ? `${Math.round(e.deployment_success_rate)}%` : '—'}
              </em>
            </span>
            {syncVisible && (
              <span className={`ud-sync-pill is-${sync}`} title={sync === 'unknown' ? 'GitOps 漂移检测不可用' : undefined}>
                {syncText[sync]}
              </span>
            )}
          </div>
        )
      })}
      <div className="ud-envmat-foot">成功率口径：近 24 小时终态部署（成功 /(成功+失败+回滚+中止)），无样本显示 —</div>
    </div>
  )
}

// ============================================================
// 失败原因分布：归一化合并后的 top 原因
// ============================================================
export function FailurePanel({ query }: { query: { data?: FailureReasonsResult; isLoading: boolean; isError: boolean } }) {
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
            <span className="ud-faildist-l">
              <span className="ud-faildist-reason" title={it.reason}>
                {it.reason}
              </span>
              <span className="ud-faildist-track">
                <i style={{ width: `${Math.max(6, (it.count / max) * 100)}%` }} />
              </span>
            </span>
            <span className="ud-faildist-count">
              {it.count} <small>次</small>
            </span>
          </li>
        ))}
      </ul>
    </div>
  )
}

// ============================================================
// 发布时段热力图：4h × 星期分桶（UTC 口径与趋势图一致）
// ============================================================
