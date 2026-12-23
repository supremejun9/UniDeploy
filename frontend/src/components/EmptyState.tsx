import { Button } from 'antd'
import { ui } from '../theme/tokens'
import type { ReactNode } from 'react'

export type EmptyStateKind = 'default' | 'approval' | 'artifact' | 'detail' | 'dag'

interface EmptyStateProps {
  /** 一句话描述，如"还没有部署记录" */
  description: string
  /** 可选的引导动作 */
  action?: {
    label: string
    onClick: () => void
  }
  /** 空态场景，用于差异化图标底色。不传则用默认线框插画。 */
  kind?: EmptyStateKind
  children?: ReactNode
}

/** 默认线框插画：虚线卡片轮廓 + 品牌蓝折线点缀，克制语境通用 */
function LineArt() {
  return (
    <svg width="88" height="64" viewBox="0 0 88 64" fill="none" aria-hidden="true">
      <rect
        x="8"
        y="4"
        width="72"
        height="48"
        rx="8"
        stroke="var(--ud-border-strong)"
        strokeDasharray="4 4"
      />
      <path
        d="M32 34 L40 24 L48 30 L56 18"
        stroke="var(--ud-primary)"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <circle cx="56" cy="18" r="2.5" fill="var(--ud-primary)" />
      <line
        x1="28"
        y1="60"
        x2="60"
        y2="60"
        stroke="var(--ud-border)"
        strokeWidth="2"
        strokeLinecap="round"
      />
    </svg>
  )
}

/** 语义化空态图标：底色/图标色由 motion.css 的 .ud-empty-kind-icon[data-kind] 提供（亮暗两套） */
function KindIcon({ kind }: { kind: Exclude<EmptyStateKind, 'default'> }) {
  return (
    <div className="ud-empty-kind-icon" data-kind={kind}>
      {kind === 'approval' && (
        <svg width="36" height="36" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M9 12l2 2 4-4" />
          <circle cx="12" cy="12" r="9" />
        </svg>
      )}
      {kind === 'artifact' && (
        <svg width="36" height="36" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M21 16V8a2 2 0 00-1-1.73l-7-4a2 2 0 00-2 0l-7 4A2 2 0 003 8v8a2 2 0 001 1.73l7 4a2 2 0 002 0l7-4A2 2 0 0021 16z" />
          <path d="M3.27 6.96L12 12l8.73-5.04" />
          <path d="M12 22.08V12" />
        </svg>
      )}
      {kind === 'detail' && (
        <svg width="36" height="36" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <circle cx="12" cy="12" r="10" />
          <path d="M12 8v4" />
          <circle cx="12" cy="16.5" r="0.8" fill="currentColor" stroke="none" />
        </svg>
      )}
      {kind === 'dag' && (
        <svg width="36" height="36" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <circle cx="4" cy="6" r="2" />
          <circle cx="4" cy="18" r="2" />
          <circle cx="20" cy="12" r="2" />
          <path d="M6 6h6l6 4" />
          <path d="M6 18h6l6-4" />
        </svg>
      )}
    </div>
  )
}

/** 统一的友好空状态：线框插画 + 文案 + 可选 CTA
 *  - 默认（kind 不传或 "default"）：线框风 LineArt，全场景通用
 *  - 语义化 kind（approval / artifact / detail / dag）：差异底色 + 定制图标
 */
export default function EmptyState({ description, action, kind = 'default', children }: EmptyStateProps) {
  return (
    <div className="ud-empty-state" style={{ padding: '20px 0', textAlign: 'center' }}>
      {kind === 'default' ? <LineArt /> : <KindIcon kind={kind} />}
      <div style={{ marginTop: kind === 'default' ? 8 : 10, fontSize: 13, color: ui.textTertiary }}>
        {description}
        {children}
      </div>
      {action && (
        <Button type="primary" style={{ marginTop: 14, paddingInline: 18 }} onClick={action.onClick}>
          {action.label}
        </Button>
      )}
    </div>
  )
}
