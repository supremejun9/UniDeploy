// 轻量动效 hooks：reduced-motion 优先，不引入第三方动画库
import { useEffect, useRef, useState, type RefObject } from 'react'

function usePrefersReducedMotion(): boolean {
  const [reduced, setReduced] = useState(
    () => window.matchMedia('(prefers-reduced-motion: reduce)').matches,
  )
  useEffect(() => {
    const mq = window.matchMedia('(prefers-reduced-motion: reduce)')
    const onChange = () => setReduced(mq.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])
  return reduced
}

// 数字滚动增长：从 0 缓动到 target；reduced-motion 时直接显示目标值
export function useCountUp(
  target: number,
  options?: { duration?: number; enabled?: boolean; precision?: number },
): number {
  const reduced = usePrefersReducedMotion()
  const duration = options?.duration ?? 800
  const enabled = options?.enabled ?? true
  const precision = options?.precision ?? 0
  // 当前显示值：target 变化时从这里续滚，不回 0 重滚
  const fromRef = useRef(0)
  const [value, setValue] = useState(enabled && !reduced ? 0 : target)

  useEffect(() => {
    if (!enabled || reduced) {
      fromRef.current = target
      setValue(target)
      return
    }
    let raf = 0
    // 动画起点取首帧 rAF 时间戳：jsdom 与浏览器的 rAF/performance.now 基准可能不同
    let start: number | null = null
    const from = fromRef.current
    const tick = (now: number) => {
      if (start === null) start = now
      const p = Math.min(Math.max((now - start) / duration, 0), 1)
      const eased = 1 - Math.pow(1 - p, 3)
      const rounded = Number((from + (target - from) * eased).toFixed(precision))
      // 动画保留指标精度，并限制在起点与终点之间，避免取整越界后再回落。
      const next = p < 1
        ? Math.min(Math.max(from, target), Math.max(Math.min(from, target), rounded))
        : target
      fromRef.current = next
      setValue(next)
      if (p < 1) raf = requestAnimationFrame(tick)
    }
    raf = requestAnimationFrame(tick)
    return () => cancelAnimationFrame(raf)
  }, [target, duration, enabled, reduced, precision])

  return value
}

// 入场可见性：进入视口后置 visible 一次（不回退）；observer 缺失时兜底立即可见
export function useReveal<T extends HTMLElement>(options?: {
  threshold?: number
}): { ref: RefObject<T>; visible: boolean } {
  const ref = useRef<T>(null)
  const [visible, setVisible] = useState(false)

  useEffect(() => {
    const el = ref.current
    if (!el) return
    if (typeof IntersectionObserver === 'undefined') {
      setVisible(true)
      return
    }
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          setVisible(true)
          io.disconnect()
        }
      },
      { threshold: options?.threshold ?? 0.15 },
    )
    io.observe(el)
    return () => io.disconnect()
  }, [options?.threshold])

  return { ref, visible }
}
