import { Button } from 'antd'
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

/** 线框风空态视觉：虚线卡片轮廓 + indigo 折线点缀，克制语境通用 */
function LineArt() {
  return (
    <svg width="88" height="64" viewBox="0 0 88 64" fill="none" aria-hidden="true">
      <rect x="8" y="4" width="72" height="48" rx="8" stroke="#D4D4D8" strokeDasharray="4 4" />
      <path
        d="M32 34 L40 24 L48 30 L56 18"
        stroke="#818CF8"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <circle cx="56" cy="18" r="2.5" fill="#2563EB" />
      <line x1="28" y1="60" x2="60" y2="60" stroke="#E4E4E7" strokeWidth="2" strokeLinecap="round" />
    </svg>
  )
}

/** 统一的友好空状态：线框插画 + 文案 + 可选 CTA */
export default function EmptyState({ description, action, children }: EmptyStateProps) {
  return (
    <div style={{ padding: '28px 0', textAlign: 'center' }}>
      <LineArt />
      <div style={{ marginTop: 8, fontSize: 13, color: colors.textTertiary }}>
        {description}
        {children}
      </div>
      {action && (
        <Button type="primary" size="small" style={{ marginTop: 12 }} onClick={action.onClick}>
          {action.label}
        </Button>
      )}
    </div>
  )
}
