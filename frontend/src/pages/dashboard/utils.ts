/** 仪表盘纯工具函数与常量（无组件导出，规避 react-refresh/only-export-components） */
import type { PillTone } from '../../components/ui/StatusPill'
import type { EnvironmentHealth, FailureReasonsResult } from '../../types/dashboard'
import type { DeploymentRecord } from '../../types/deployment'

/** 审批 SLA：超时计入队列紧急项 */
export const APPROVAL_SLA_MS = 4 * 3600_000

export interface QueueItem {
  key: string
  title: string
  sub: string
  count: number
  hot?: boolean
  to: string
}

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
