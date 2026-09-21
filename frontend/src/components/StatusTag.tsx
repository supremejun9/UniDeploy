import { Tag } from 'antd'

// 全局统一的状态色（与设计规范一致）
const STATUS_COLORS: Record<string, string> = {
  success: '#52c41a',
  failed: '#ff4d4f',
  running: '#1890ff',
  pending: '#1890ff',
  pending_approval: '#faad14',
  rollback: '#fa8c16',
  rejected: '#8c8c8c',
  expired: '#8c8c8c',
  approved: '#13c2c2',
  aborted: '#ff7a45',
  queued: '#8c8c8c',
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

interface StatusTagProps {
  status: string
  /** 覆盖默认文案（如构建的 pending 显示“排队中”） */
  text?: string
  bordered?: boolean
}

/**
 * 全局统一状态标签：部署/构建/审批共用一套色板。
 * 未知状态回退为灰色，避免各页面私自配色。
 */
export default function StatusTag({ status, text, bordered = true }: StatusTagProps) {
  const color = STATUS_COLORS[status] ?? '#8c8c8c'
  const label = text ?? STATUS_TEXT[status] ?? status
  return (
    <Tag color={color} bordered={bordered} style={{ marginInlineEnd: 0 }}>
      {label}
    </Tag>
  )
}

/** 资源健康状态 → StatusTag 状态的映射（K8s Pod/容器等） */
export function k8sStatusToTag(status: string): { status: string; text: string } {
  switch (status) {
    case 'Running':
      return { status: 'success', text: 'Running' }
    case 'Pending':
    case 'Waiting':
    case 'ContainerCreating':
      return { status: 'pending', text: status }
    case 'Failed':
    case 'CrashLoopBackOff':
    case 'Error':
      return { status: 'failed', text: status === 'Failed' ? 'Failed' : status }
    case 'Succeeded':
      return { status: 'approved', text: 'Succeeded' }
    case 'Terminated':
      return { status: 'expired', text: 'Terminated' }
    default:
      return { status: 'unknown', text: status || 'Unknown' }
  }
}
