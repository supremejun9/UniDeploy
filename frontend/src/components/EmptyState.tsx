import { Button, Empty } from 'antd'
import { colors } from '../theme/tokens'
import type { ReactNode } from 'react'

interface EmptyStateProps {
  /** 一句话描述，如“还没有部署记录” */
  description: string
  /** 可选的引导动作 */
  action?: {
    label: string
    onClick: () => void
  }
  children?: ReactNode
}

/** 统一的友好空状态：插画 + 文案 + 可选 CTA */
export default function EmptyState({ description, action, children }: EmptyStateProps) {
  return (
    <div style={{ padding: '32px 0' }}>
      <Empty
        image={Empty.PRESENTED_IMAGE_SIMPLE}
        description={
          <span style={{ color: colors.textTertiary }}>
            {description}
            {children}
          </span>
        }
      >
        {action && (
          <Button type="primary" onClick={action.onClick}>
            {action.label}
          </Button>
        )}
      </Empty>
    </div>
  )
}
