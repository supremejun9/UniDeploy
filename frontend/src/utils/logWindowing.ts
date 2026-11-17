/** 等高行高：12px 字号 × 1.7 行高取整；windowing 与占位总高都基于它 */
export const LINE_HEIGHT = 20

/** 可视行区间 [start, end)：等高 windowing 纯函数，供单测与渲染共用 */
export function visibleRange(
  scrollTop: number,
  clientHeight: number,
  total: number,
  overscan = 10,
): { start: number; end: number } {
  const start = Math.max(0, Math.floor(scrollTop / LINE_HEIGHT) - overscan)
  const end = Math.min(total, Math.ceil((scrollTop + clientHeight) / LINE_HEIGHT) + overscan)
  return { start, end }
}
