import { useCallback, useEffect, useRef, useState } from 'react'

/** 单终端最大保留行数：超出丢弃最旧行，避免万行日志拖垮渲染与内存 */
export const MAX_LOG_LINES = 5000
/** 日志合帧周期：高频流式帧在窗口内合并为一次 setState，降低重渲染频率 */
const LOG_FLUSH_INTERVAL_MS = 50

function capLines(lines: string[]): string[] {
  return lines.length > MAX_LOG_LINES ? lines.slice(-MAX_LOG_LINES) : lines
}

/**
 * 流式日志行缓冲：WS/轮询高频追加先入 ref 缓冲，按 50ms 合帧 setState；
 * 同时硬截断到最近 MAX_LOG_LINES 行。replace/reset 立即生效并清空缓冲。
 */
export function useBatchedLogLines() {
  const [lines, setLines] = useState<string[]>([])
  const pendingRef = useRef<string[]>([])
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current)
      timerRef.current = null
    }
  }, [])

  const flush = useCallback(() => {
    clearTimer()
    if (pendingRef.current.length === 0) return
    const batch = pendingRef.current
    pendingRef.current = []
    setLines((prev) => capLines(prev.concat(batch)))
  }, [clearTimer])

  const appendLines = useCallback(
    (incoming: string | string[]) => {
      const batch = typeof incoming === 'string' ? [incoming] : incoming
      if (batch.length === 0) return
      const pending = pendingRef.current
      pending.push(...batch)
      if (pending.length > MAX_LOG_LINES) {
        pending.splice(0, pending.length - MAX_LOG_LINES)
      }
      if (timerRef.current === null) {
        timerRef.current = setTimeout(flush, LOG_FLUSH_INTERVAL_MS)
      }
    },
    [flush],
  )

  const replaceLines = useCallback(
    (next: string[]) => {
      clearTimer()
      pendingRef.current = []
      setLines(capLines(next))
    },
    [clearTimer],
  )

  const resetLines = useCallback(() => {
    clearTimer()
    pendingRef.current = []
    setLines([])
  }, [clearTimer])

  useEffect(() => clearTimer, [clearTimer])

  return { lines, appendLines, replaceLines, resetLines, flushLines: flush }
}
