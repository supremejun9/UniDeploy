import type { ReactNode } from 'react'
import { Card } from 'antd'
import type { CardProps } from 'antd'
import { radius } from '../../theme/tokens'

interface GlassCardProps extends Omit<CardProps, 'children'> {
  children: ReactNode
  /** 悬停浮起（可点击/可交互卡片使用，纯展示勿开） */
  hoverable?: boolean
}

export default function GlassCard({ children, hoverable, className, style, ...rest }: GlassCardProps) {
  const cls = ['ud-glass', hoverable ? 'ud-glass-hover' : '', className ?? '']
    .filter(Boolean)
    .join(' ')
  return (
    <Card className={cls} style={{ borderRadius: radius.card, ...style }} {...rest}>
      {children}
    </Card>
  )
}
