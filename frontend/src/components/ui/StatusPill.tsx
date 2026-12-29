import { forwardRef, type CSSProperties, type ReactNode } from 'react'
import { ui } from '../../theme/tokens'

export type PillTone = 'success' | 'running' | 'warning' | 'error' | 'neutral'

const toneColor: Record<PillTone, string> = {
  // 走 CSS 变量：暗色主题在 motion.css 中换成 400 档，保证深底对比度
  success: 'var(--ud-success)',
  running: 'var(--ud-running)',
  warning: 'var(--ud-warning)',
  error: 'var(--ud-error)',
  neutral: ui.neutral,
}

interface StatusPillProps {
  tone: PillTone
  /** 进行中流光动画（running 态使用） */
  pulsing?: boolean
  /** 前置图标，替代默认圆点（如环境胶囊的云图标） */
  icon?: ReactNode
  /** 不渲染圆点（纯文字胶囊，如命名空间标签） */
  dot?: boolean
  /** 强调态：加深描边与字重（用于当前选中环境等） */
  active?: boolean
  /** 原生 title 提示（Tooltip 未包裹时的轻量说明） */
  title?: string
  children: ReactNode
}

// forwardRef：Tooltip 等需要挂 ref 的包裹层可直接使用，无需额外包 span
const StatusPill = forwardRef<HTMLSpanElement, StatusPillProps>(function StatusPill(
  { tone, pulsing, icon, dot = true, active, title, children },
  ref,
) {
  const cls = [
    'ud-pill',
    `ud-pill-${tone}`,
    pulsing ? 'ud-pill-pulsing' : '',
    active ? 'ud-pill-active' : '',
  ]
    .filter(Boolean)
    .join(' ')
  return (
    <span
      ref={ref}
      className={cls}
      data-tone={tone}
      title={title}
      style={{ '--ud-pill-color': toneColor[tone] } as CSSProperties}
    >
      {icon ? (
        <span className="ud-pill-icon" aria-hidden="true">
          {icon}
        </span>
      ) : dot ? (
        <span className="ud-pill-dot" />
      ) : null}
      {children}
    </span>
  )
})

export default StatusPill
