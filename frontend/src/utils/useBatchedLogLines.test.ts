import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { MAX_LOG_LINES, useBatchedLogLines } from './useBatchedLogLines'

afterEach(() => {
  vi.useRealTimers()
})

describe('useBatchedLogLines', () => {
  it('同一窗口内的多帧追加合并为一次更新', () => {
    vi.useFakeTimers()
    const { result } = renderHook(() => useBatchedLogLines())
    act(() => {
      result.current.appendLines('line-1')
      result.current.appendLines(['line-2', 'line-3'])
    })
    expect(result.current.lines).toEqual([])
    act(() => vi.advanceTimersByTime(60))
    expect(result.current.lines).toEqual(['line-1', 'line-2', 'line-3'])
  })

  it('超过上限只保留最近 MAX_LOG_LINES 行', () => {
    vi.useFakeTimers()
    const { result } = renderHook(() => useBatchedLogLines())
    act(() => result.current.replaceLines(Array.from({ length: MAX_LOG_LINES }, (_, i) => `old-${i}`)))
    act(() => result.current.appendLines(['new-1', 'new-2']))
    act(() => vi.advanceTimersByTime(60))
    expect(result.current.lines).toHaveLength(MAX_LOG_LINES)
    expect(result.current.lines[0]).toBe('old-2')
    expect(result.current.lines[result.current.lines.length - 1]).toBe('new-2')
  })

  it('reset 清空缓冲与已渲染行，丢弃未 flush 的帧', () => {
    vi.useFakeTimers()
    const { result } = renderHook(() => useBatchedLogLines())
    act(() => result.current.appendLines(['stale']))
    act(() => result.current.resetLines())
    act(() => vi.advanceTimersByTime(60))
    expect(result.current.lines).toEqual([])
  })
})
