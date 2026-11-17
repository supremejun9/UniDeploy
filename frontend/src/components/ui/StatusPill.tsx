import type { CSSProperties, ReactNode } from 'react'
import { colors, ui } from '../../theme/tokens'

export type PillTone = 'success' | 'running' | 'warning' | 'error' | 'neutral'

const toneColor: Record<PillTone, string> = {
  success: colors.success,
  running: colors.running,
  warning: colors.warning,
  error: colors.error,
  neutral: ui.neutral,
}

interface StatusPillProps {
  tone: PillTone
  /** 进行中流光动画（running 态使用） */
  pulsing?: boolean
  children: ReactNode
}

export default function StatusPill({ tone, pulsing, children }: StatusPillProps) {
  const cls = ['ud-pill', pulsing ? 'ud-pill-pulsing' : ''].filter(Boolean).join(' ')
  return (
    <span
      className={cls}
      data-tone={tone}
      style={{ '--ud-pill-color': toneColor[tone] } as CSSProperties}
    >
      <span className="ud-pill-dot" />
      {children}
    </span>
  )
}
