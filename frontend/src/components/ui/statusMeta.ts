import type { PillTone } from './StatusPill'

// 状态语义单一口径（spec §3.1）：部署 / 构建 / 审批 / 活动流 / ArgoCD / 环境胶囊
// 全部收敛到本文件，页面不再各自维护 tone 与文案映射。

/** 部署语境状态 → pill tone；approved 归 running（已批准待执行），终态中性色 */
export const STATUS_TONE: Record<string, PillTone> = {
  success: 'success',
  failed: 'error',
  running: 'running',
  pending: 'running',
  pending_approval: 'warning',
  rollback: 'warning',
  rejected: 'neutral',
  expired: 'neutral',
  approved: 'running',
  aborted: 'warning',
  queued: 'neutral',
}

/** 部署语境默认文案 */
export const STATUS_TEXT: Record<string, string> = {
  success: '成功',
  failed: '失败',
  running: '部署中',
  pending: '等待中',
  pending_approval: '等待审批',
  rollback: '已回滚',
  rejected: '已拒绝',
  expired: '已过期',
  approved: '已批准',
  aborted: '已中止',
  queued: '排队中',
}

/** 构建语境覆盖文案：全局 running 默认是部署语义，构建记录以此表覆盖 */
export const BUILD_STATUS_TEXT: Record<string, string> = {
  pending: '排队中',
  running: '构建中',
  success: '成功',
  failed: '失败',
  aborted: '已中止',
}

/** 活动流（构建 + 部署混排）文案与 tone */
export const ACTIVITY_STATUS_META: Record<string, { tone: PillTone; text: string }> = {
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

const ARGO_HEALTH_TONE: Record<string, PillTone> = {
  Healthy: 'success',
  Degraded: 'error',
  Progressing: 'running',
  Missing: 'warning',
  Suspended: 'warning',
  Unknown: 'neutral',
}

const ARGO_SYNC_TONE: Record<string, PillTone> = {
  Synced: 'success',
  OutOfSync: 'warning',
  Progressing: 'running',
  Unknown: 'neutral',
}

/** ArgoCD 健康 / 同步状态 → tone；未知名回 neutral，避免误标为进行中 */
export function argoTone(kind: 'health' | 'sync', value?: string | null): PillTone {
  if (!value) return 'neutral'
  return (kind === 'health' ? ARGO_HEALTH_TONE[value] : ARGO_SYNC_TONE[value]) ?? 'neutral'
}

/**
 * 环境胶囊语义：生产与否以 is_production 为准（不再按名称猜 prod）；
 * 非生产环境保留 staging 橙 / dev 蓝的区分，仅作视觉辅助。
 * isProduction 未加载时按非生产处理，避免误报生产红。
 */
export function environmentTone(name: string, isProduction?: boolean): PillTone {
  if (isProduction) return 'error'
  const n = name.toLowerCase()
  if (n.includes('stag')) return 'warning'
  if (n.includes('dev')) return 'running'
  return 'neutral'
}
