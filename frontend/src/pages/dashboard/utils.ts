/** 仪表盘纯工具函数与常量（无组件导出，规避 react-refresh/only-export-components） */
import type { PillTone } from '../../components/ui/StatusPill'
import type { EnvironmentHealth, FailureReasonsResult } from '../../types/dashboard'
import type { DeploymentRecord } from '../../types/deployment'
import type { PipelineApprovalItem } from '../../types/pipeline'

/** 审批 SLA：超时计入队列紧急项 */
export const APPROVAL_SLA_MS = 4 * 3600_000

export interface QueueItem {
  key: string
  title: string
  sub: string
  count: number
  hot?: boolean
  severity?: 'error' | 'warn'
  badge?: string
  to: string
}

export function envRateTone(rate: number): 'ok' | 'warn' | 'bad' {
  if (rate >= 90) return 'ok'
  if (rate >= 60) return 'warn'
  return 'bad'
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

export function avatarBucket(name: string): number {
  let h = 0
  for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) >>> 0
  return h % 5
}

export function buildQueue(
  envs: EnvironmentHealth[],
  failure?: FailureReasonsResult,
  drift?: {
    total_apps: number
    drift_apps: number
    unavailable_envs?: string[]
    items: { environment: string }[]
  },
  pendingList?: { total: number; items: DeploymentRecord[] },
  canViewApprovals?: boolean,
  pendingPipelineApprovals?: { total: number; items: PipelineApprovalItem[] },
): QueueItem[] {
  const items: QueueItem[] = []

  const deployTotal = pendingList?.total ?? 0
  const pipelineTotal = pendingPipelineApprovals?.total ?? 0
  const totalApprovals = deployTotal + pipelineTotal
  if (canViewApprovals && totalApprovals > 0) {
    const candidates = [
      ...(pendingList?.items ?? []).map((d) => ({
        created_at: d.created_at,
        label: d.application?.name ?? '',
      })),
      ...(pendingPipelineApprovals?.items ?? []).map((p) => ({
        created_at: p.created_at,
        label: p.application_name || p.node_name || '',
      })),
    ]
    const earliest = candidates.sort(
      (a, b) => new Date(a.created_at).getTime() - new Date(b.created_at).getTime(),
    )[0]
    let sub = '等待人工裁决'
    if (earliest) {
      const remainingMs = new Date(earliest.created_at).getTime() + APPROVAL_SLA_MS - Date.now()
      if (remainingMs <= 0) {
        sub = `${earliest.label} · 已超 SLA`
      } else {
        const mins = Math.floor(remainingMs / 60000)
        sub = `${earliest.label} · 最早剩余 ${mins >= 60 ? `${Math.floor(mins / 60)}h` : ''}${mins % 60}m`
      }
    }
    const title =
      deployTotal > 0 && pipelineTotal > 0
        ? '待审批部署 / 流水线'
        : pipelineTotal > 0
          ? '待审批流水线'
          : '待审批部署'
    items.push({
      key: 'approvals',
      title,
      sub,
      count: totalApprovals,
      hot: !!earliest && new Date(earliest.created_at).getTime() + APPROVAL_SLA_MS - Date.now() < 3600_000,
      severity: !!earliest && new Date(earliest.created_at).getTime() + APPROVAL_SLA_MS - Date.now() < 3600_000 ? 'error' : 'warn',
      badge: '待审批',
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
      severity: 'error',
      badge: '集群异常',
      to: '/environments',
    })
  }

  const unavailableEnvs = drift?.unavailable_envs ?? []
  if (drift && drift.drift_apps > 0) {
    const envNames = [...new Set(drift.items.map((i) => i.environment))].join('、')
    const suffix =
      unavailableEnvs.length > 0 ? `（另 ${unavailableEnvs.length} 个环境不可达）` : ''
    items.push({
      key: 'drift',
      title: 'GitOps 漂移',
      sub: `${envNames} · 与期望配置不一致${suffix}`,
      count: drift.drift_apps,
      severity: 'warn',
      badge: '配置漂移',
      to: 'drift-governance',
    })
  } else if (drift && unavailableEnvs.length > 0) {
    items.push({
      key: 'drift',
      title: 'GitOps 检测受限',
      sub: `${unavailableEnvs.join('、')} · 漂移检测不可达`,
      count: unavailableEnvs.length,
      severity: 'warn',
      badge: '检测受限',
      to: 'drift-governance',
    })
  }

  if (failure && failure.total > 0) {
    items.push({
      key: 'failures',
      title: '构建 / 部署失败',
      sub: failure.items[0] ? failure.items[0].reason : '近 24h 多次失败',
      count: failure.total,
      severity: 'error',
      badge: `近 ${failure.window_hours}h`,
      to: '/records',
    })
  }
  return items
}
