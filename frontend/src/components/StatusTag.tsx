import StatusPill from './ui/StatusPill'
import type { PillTone } from './ui/StatusPill'

// 语义总表（spec §3.1）：approved=已批准待执行归 running；rejected/expired/queued 为无风险终态归 neutral
const STATUS_TONE: Record<string, PillTone> = {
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

const STATUS_TEXT: Record<string, string> = {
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

/** 构建语境文案：全局 running 默认是部署语义“部署中”，构建记录以本表覆盖 */
// eslint-disable-next-line react-refresh/only-export-components
export const BUILD_STATUS_TEXT: Record<string, string> = {
  pending: '排队中',
  running: '构建中',
  success: '成功',
  failed: '失败',
  aborted: '已中止',
}

interface StatusTagProps {
  status: string
  /** 覆盖默认文案（如构建的 pending 显示“排队中”） */
  text?: string
  /** 兼容旧签名：pill 自带同色描边，不再消费该 prop */
  bordered?: boolean
}

/**
 * 全局统一状态标签：部署/构建/审批共用一套语义 tone（pill 形态）。
 * 未知状态回为 neutral，避免各页面私自配色。
 */
export default function StatusTag({ status, text }: StatusTagProps) {
  const tone = STATUS_TONE[status] ?? 'neutral'
  const label = text ?? STATUS_TEXT[status] ?? status
  return (
    <StatusPill tone={tone} pulsing={status === 'running' || status === 'pending'}>
      {label}
    </StatusPill>
  )
}

/** 资源健康状态 → StatusTag 状态的映射（K8s Pod/容器等，状态与 kubectl 对齐） */
// eslint-disable-next-line react-refresh/only-export-components
export function k8sStatusToTag(status: string): { status: string; text: string } {
  switch (status) {
    case 'Running':
      return { status: 'success', text: 'Running' }
    case 'Pending':
    case 'Waiting':
    case 'ContainerCreating':
    case 'PodInitializing':
      return { status: 'pending', text: status }
    case 'Failed':
    case 'CrashLoopBackOff':
    case 'Error':
    case 'ImagePullBackOff':
    case 'ErrImagePull':
    case 'Init:Error':
    case 'Evicted':
    case 'NodeLost':
      return { status: 'failed', text: status === 'Failed' ? 'Failed' : status }
    case 'Succeeded':
      return { status: 'approved', text: 'Succeeded' }
    case 'Terminated':
    case 'Terminating':
      return { status: 'expired', text: status }
    default:
      return { status: 'unknown', text: status || 'Unknown' }
  }
}
