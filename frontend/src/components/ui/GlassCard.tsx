import type { CSSProperties, ReactNode } from 'react'
import { Card } from 'antd'
import { radius } from '../../theme/tokens'

interface GlassCardProps {
  children: ReactNode
  /** 悬停浮起（可点击/可交互卡片使用，纯展示勿开） */
  hoverable?: boolean
  className?: string
  style?: CSSProperties
}

export default function GlassCard({ children, hoverable, className, style }: GlassCardProps) {
  const cls = ['ud-glass', hoverable ? 'ud-glass-hover' : '', className ?? '']
    .filter(Boolean)
    .join(' ')
  return (
    <Card className={cls} style={{ borderRadius: radius.card, ...style }}>
      {children}
    </Card>
  )
}
