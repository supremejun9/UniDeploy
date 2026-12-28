import dayjs from 'dayjs'
import type { DeploymentRecord } from '../../types/deployment'
import type { PipelineApprovalItem } from '../../types/pipeline'

export const URGENT_THRESHOLD_MS = 4 * 3600000

export type ApprovalTab = 'pending' | 'approved' | 'rejected'

export type ApprovalKindFilter = 'all' | 'deployment' | 'pipeline'

export const TAB_QUERY: Record<ApprovalTab, { status?: string; approval_status?: 'approved' | 'rejected' }> = {
  pending: { status: 'pending_approval' },
  // 审批通过后部署记录会迅速流转 pending→running→success，必须按审批单状态查而非 deployment.status='approved'
  approved: { approval_status: 'approved' },
  rejected: { approval_status: 'rejected' },
}

export const TAB_LABEL: Record<ApprovalTab, string> = {
  pending: '待我审批',
  approved: '已通过',
  rejected: '已拒绝',
}

export type DecisionTarget =
  | { kind: 'deployment'; record: DeploymentRecord; action: 'approve' | 'reject' }
  | { kind: 'pipeline'; item: PipelineApprovalItem; action: 'approve' | 'reject' }

export type UnifiedApproval =
  | { kind: 'deployment'; key: string; createdAt: string; updatedAt: string; record: DeploymentRecord }
  | { kind: 'pipeline'; key: string; createdAt: string; updatedAt: string; item: PipelineApprovalItem }

/** 4 小时响应 SLA 预警提示（仅提示响应节奏，与真实审批过期时间 expires_at 区分） */
export function slaWarning(createdAt: string): { text: string; breached: boolean } | null {
  const ms = dayjs(createdAt).add(4, 'hour').diff(dayjs())
  if (ms <= 0) return { text: '已超 4h 响应 SLA', breached: true }
  if (ms < 3600000) return { text: '临近 4h 响应 SLA', breached: false }
  return null
}

/** 真实审批过期倒计时（严格对齐 approval.expires_at） */
export function expiryRemaining(expiresAt?: string | null): { text: string; urgent: boolean; expired: boolean } | null {
  if (!expiresAt) return null
  const ms = dayjs(expiresAt).diff(dayjs())
  if (ms <= 0) return { text: '已过期', urgent: true, expired: true }
  const totalMinutes = Math.floor(ms / 60000)
  const days = Math.floor(totalMinutes / (24 * 60))
  const hours = Math.floor((totalMinutes % (24 * 60)) / 60)
  const minutes = totalMinutes % 60
  const label = days > 0 ? `距过期 ${days}天 ${hours}h` : `距过期 ${hours}h ${minutes}m`
  return { text: label, urgent: ms < URGENT_THRESHOLD_MS, expired: false }
}

export function formatApprovalAppName(name: string | undefined | null, appId: string): string {
  return name?.trim() ? name : `已删除应用 ${appId.slice(0, 8)}`
}

/** 识别部署/变更审批单类型（image / config / restart / drift_backfill / rollback） */
export function resolveDeploymentChangeTypeMeta(record: DeploymentRecord): {
  type: string
  label: string
  color: string
  summary: string
} {
  const raw = record.change_type || (record.rollback_from ? 'rollback' : 'image')
  switch (raw) {
    case 'config':
    case 'scale':
      return {
        type: raw,
        label: '运行配额与配置',
        color: 'cyan',
        summary: `配置变更（基线镜像 ${record.image_tag}）`,
      }
    case 'restart':
      return {
        type: 'restart',
        label: '滚动重启',
        color: 'orange',
        summary: `滚动重启（${record.image_tag}）`,
      }
    case 'drift_backfill':
      return {
        type: 'drift_backfill',
        label: '漂移回填',
        color: 'gold',
        summary: `漂移回填（${record.image_tag}）`,
      }
    case 'rollback':
      return {
        type: 'rollback',
        label: '版本回滚',
        color: 'volcano',
        summary: `回滚 → ${record.image_tag}`,
      }
    case 'image':
    default:
      return {
        type: 'image',
        label: '镜像发布',
        color: 'blue',
        summary: `镜像 ${record.image_tag}`,
      }
  }
}
