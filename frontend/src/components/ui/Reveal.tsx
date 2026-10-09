import type { CSSProperties, ReactNode } from 'react'
import { useReveal } from '../../theme/hooks'

// 入场编排包装：进入视口后挂 .ud-reveal-in，delay 为该元素的 stagger 毫秒
export default function Reveal({
  children,
  delay = 0,
  className,
}: {
  children: ReactNode
  delay?: number
  className?: string
}) {
  const { ref, visible } = useReveal<HTMLDivElement>()
  const cls = ['ud-reveal', visible ? 'ud-reveal-in' : '', className ?? '']
    .filter(Boolean)
    .join(' ')
  return (
    <div ref={ref} className={cls} style={{ '--ud-reveal-delay': `${delay}ms` } as CSSProperties}>
      {children}
    </div>
  )
}
