import { act, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { useCountUp, useReveal } from './hooks'

function CountUpProbe({ target }: { target: number }) {
  const value = useCountUp(target)
  return <span data-testid="count">{value}</span>
}

describe('useCountUp', () => {
  it('从 0 滚动到目标值', async () => {
    render(<CountUpProbe target={128} />)
    const el = screen.getByTestId('count')
    // 动画起点
    expect(Number(el.textContent)).toBeLessThan(128)
    // rAF 推进后收敛到目标值
    await waitFor(() => expect(Number(el.textContent)).toBe(128), { timeout: 3000 })
  })

  it('目标值变化后从当前值续滚到新值', async () => {
    const { rerender } = render(<CountUpProbe target={10} />)
    await waitFor(() => expect(screen.getByTestId('count')).toHaveTextContent('10'))
    rerender(<CountUpProbe target={12} />)
    // 中间某刻不应回 0 重滚
    await waitFor(() => {
      const v = Number(screen.getByTestId('count').textContent)
      expect(v).toBeGreaterThanOrEqual(10)
    })
    await waitFor(() => expect(screen.getByTestId('count')).toHaveTextContent('12'))
  })

  it('收敛后目标值下调也续滚收敛到新值', async () => {
    const { rerender } = render(<CountUpProbe target={10} />)
    await waitFor(() => expect(screen.getByTestId('count')).toHaveTextContent('10'))
    rerender(<CountUpProbe target={0} />)
    await waitFor(() => expect(screen.getByTestId('count')).toHaveTextContent('0'))
  })
})

describe('useReveal', () => {
  it('jsdom 无 IntersectionObserver 时兜底为立即可见', async () => {
    const origIO = globalThis.IntersectionObserver
    // @ts-expect-error 模拟 jsdom 缺失
    delete globalThis.IntersectionObserver
    try {
      function Probe() {
        const { ref, visible } = useReveal<HTMLDivElement>()
        return (
          <div ref={ref} data-testid="box" data-visible={visible}>
            内容
          </div>
        )
      }
      render(<Probe />)
      await waitFor(() =>
        expect(screen.getByTestId('box')).toHaveAttribute('data-visible', 'true'),
      )
    } finally {
      globalThis.IntersectionObserver = origIO
    }
  })

  it('存在 IntersectionObserver 时进入视口后置 visible（回调直调验证）', async () => {
    const observers: { cb: IntersectionObserverCallback; el: Element }[] = []
    class FakeIO {
      cb: IntersectionObserverCallback
      constructor(cb: IntersectionObserverCallback) {
        this.cb = cb
      }
      observe(el: Element) {
        observers.push({ cb: this.cb, el })
      }
      disconnect() {}
      unobserve() {}
    }
    // @ts-expect-error 测试桩
    globalThis.IntersectionObserver = FakeIO
    try {
      function Probe() {
        const { ref, visible } = useReveal<HTMLDivElement>()
        return (
          <div ref={ref} data-testid="box" data-visible={visible}>
            内容
          </div>
        )
      }
      render(<Probe />)
      expect(observers).toHaveLength(1)
      // 模拟进入视口
      act(() => {
        observers[0].cb(
          [{ isIntersecting: true } as IntersectionObserverEntry],
          {} as IntersectionObserver,
        )
      })
      await waitFor(() =>
        expect(screen.getByTestId('box')).toHaveAttribute('data-visible', 'true'),
      )
    } finally {
      // @ts-expect-error 清理测试桩
      delete globalThis.IntersectionObserver
      observers.length = 0
    }
  })
})
