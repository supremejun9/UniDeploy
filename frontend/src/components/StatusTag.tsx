import StatusPill from './ui/StatusPill'
import { STATUS_TEXT, STATUS_TONE } from './ui/statusMeta'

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
