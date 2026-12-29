import { Skeleton, Tooltip } from 'antd'
import EmptyState from '../../components/EmptyState'
import type { EnvironmentHealth, FailureReasonsResult } from '../../types/dashboard'
import { envRateTone } from './utils'
import type { QueueItem } from './utils'

const ENV_SEGMENTS = 10

function inferFailureTag(reason: string): string | null {
  if (/argocd|degraded|outofsync/i.test(reason)) return 'ArgoCD'
  if (/审批|approv|reject/i.test(reason)) return '审批'
  if (/节点|config|流水线|pipeline|dag/i.test(reason)) return '流水线'
  if (/镜像|image|docker|buildkit|构建|compile|git|源码|克隆|clone|仓库|凭证|credential/i.test(reason)) return '构建'
  if (/pod|k8s|cluster|deploy|部署|超时|timeout/i.test(reason)) return '部署'
  return null
}

export function QueueExtra({ queue }: { queue: QueueItem[] }) {
  const hot = queue.filter((q) => q.hot).reduce((a, q) => a + q.count, 0)
  const errCount = queue.filter((q) => !q.hot && q.severity === 'error').reduce((a, q) => a + q.count, 0)
  if (queue.length === 0) return <span className="ud-panel-note">全部清空</span>
  return (
    <span className="ud-queue-extra">
      <span className="ud-panel-note">{queue.reduce((a, q) => a + q.count, 0)} 项</span>
      {hot > 0 ? (
        <span className="ud-queue-hotpill"><i className="ud-queue-hotdot" />{hot} 项紧急</span>
      ) : errCount > 0 ? (
        <span className="ud-queue-hotpill"><i className="ud-queue-hotdot" />{errCount} 项失败</span>
      ) : null}
    </span>
  )
}

export function QueueCard({
  queue,
  canViewApprovals,
  onNavigate,
}: {
  queue: QueueItem[]
  canViewApprovals?: boolean
  onNavigate: (to: string) => void
}) {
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
      {queue.map((q) => {
        const isErr = q.hot || q.severity === 'error'
        return (
          <li key={q.key}>
            <button
              type="button"
              className={`ud-queue-item${q.hot ? ' is-hot' : isErr ? ' is-err' : ''}`}
              onClick={() => onNavigate(q.to)}
            >
              <i className="ud-queue-bar" aria-hidden="true" />
              <span className="ud-queue-copy">
                <span className="ud-queue-title">
                  {q.title}
                  {q.hot ? (
                    <em className="ud-queue-hot">紧急</em>
                  ) : q.badge ? (
                    <em className={`ud-queue-badge${isErr ? ' is-err' : ''}`}>{q.badge}</em>
                  ) : null}
                </span>
                <span className="ud-queue-sub">{q.sub}</span>
              </span>
              <span className="ud-queue-count">{q.count}</span>
              <span className="ud-queue-go" aria-hidden="true">›</span>
            </button>
          </li>
        )
      })}
      <li className="ud-queue-foot">
        按优先级排序，处理后自动消失
        <span className="ud-queue-foot-sp" />
        {canViewApprovals && (
          <button
            type="button"
            className="ud-panel-extra"
            onClick={() => onNavigate('/deployments/pending-approvals')}
          >
            全部处理 →
          </button>
        )}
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
  onOpenDrift,
}: {
  query: { data?: EnvironmentHealth[]; isLoading: boolean; isError: boolean }
  drift?: { total_apps: number; drift_apps: number; unavailable_envs?: string[]; items: { environment: string }[] }
  /** drift 查询本身失败：所有环境同步态均为未知，不得默认「已同步」 */
  driftUnavailable?: boolean
  syncVisible: boolean
  onOpenDrift?: () => void
}) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  if (query.isError) {
    return <EmptyState description="环境状态加载失败，稍后自动重试" />
  }
  const envs = query.data ?? []
  if (envs.length === 0) {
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
    <div className={`ud-envmat${syncVisible ? '' : ' is-no-sync'}`}>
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
              {e.deployment_success_rate != null ? (() => {
                const rate = Math.min(100, Math.max(0, e.deployment_success_rate))
                const tone = envRateTone(rate)
                const filled = Math.round((rate / 100) * ENV_SEGMENTS)
                return (
                  <Tooltip title={`近 24h 部署成功率 ${Math.round(rate)}%`}>
                    <span className="ud-envmat-rate-inline">
                      <span className="ud-envmat-segs" aria-hidden="true">
                        {Array.from({ length: ENV_SEGMENTS }, (_, idx) => (
                          <i
                            key={idx}
                            className={`ud-envmat-seg${idx < filled ? ` is-on is-${tone}` : ''}`}
                          />
                        ))}
                      </span>
                      <em className={`is-${tone}`}>{Math.round(rate)}%</em>
                    </span>
                  </Tooltip>
                )
              })() : (
                <em>—</em>
              )}
            </span>
            {syncVisible && (
              sync !== 'sync' && onOpenDrift ? (
                <button
                  type="button"
                  className={`ud-sync-pill is-${sync} is-clickable`}
                  title={sync === 'unknown' ? '点击查看不可达环境详情' : '点击查看漂移详情'}
                  onClick={onOpenDrift}
                >
                  {syncText[sync]}
                </button>
              ) : (
                <span className={`ud-sync-pill is-${sync}`} title={sync === 'unknown' ? 'GitOps 漂移检测不可用' : undefined}>
                  {syncText[sync]}
                </span>
              )
            )}
          </div>
        )
      })}
      <div className="ud-envmat-foot">成功率口径：近 24 小时终态部署（≥90% 绿 · 60–89% 琥珀 · &lt;60% 红），无样本显示 —</div>
    </div>
  )
}

// ============================================================
// 失败原因分布：归一化合并后的 top 原因
// ============================================================
export function FailurePanel({ query }: { query: { data?: FailureReasonsResult; isLoading: boolean; isError: boolean } }) {
  if (query.isLoading && !query.data) return <Skeleton active paragraph={{ rows: 4 }} />
  if (query.isError) {
    return (
      <div className="ud-faildist">
        <EmptyState description="失败原因分布加载失败，稍后自动重试" />
      </div>
    )
  }
  const result = query.data
  if (!result || result.total === 0) {
    return (
      <div className="ud-faildist">
        <EmptyState description="构建与部署运行平稳" />
      </div>
    )
  }
  const totalCount = Math.max(result.total, 1)
  return (
    <div className="ud-faildist">
      <div className="ud-faildist-head">
        <span className="ud-faildist-total">
          近 {result.window_hours}h 共 <b>{result.total}</b> 次失败
        </span>
        <span className="ud-faildist-note">底宽按真实占比</span>
      </div>
      <ul>
        {result.items.map((it, idx) => {
          const share = Math.round((it.count / totalCount) * 100)
          const tag = inferFailureTag(it.reason)
          return (
            <Tooltip
              key={it.reason}
              title={`${tag ? `[${tag}] ` : ''}${it.reason}（${it.count} 次 · 占 ${share}%）`}
            >
              <li className="ud-faildist-item">
                <i
                  className="ud-faildist-fill"
                  aria-hidden="true"
                  style={{ width: `${Math.max(6, Math.min(100, share))}%` }}
                />
                <span className="ud-faildist-l">
                  <span className="ud-faildist-rank">{idx + 1}</span>
                  {tag ? <span className="ud-faildist-tag">{tag}</span> : null}
                  <span className="ud-faildist-reason">{it.reason}</span>
                </span>
                <span className="ud-faildist-count">
                  <em className="ud-faildist-pct">{share}%</em>
                  <b>{it.count}</b>
                  <small>次</small>
                </span>
              </li>
            </Tooltip>
          )
        })}
      </ul>
    </div>
  )
}

// ============================================================
// 发布时段热力图：4h × 星期分桶（UTC 口径与趋势图一致）
// ============================================================
