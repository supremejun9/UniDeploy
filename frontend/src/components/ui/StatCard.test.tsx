import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import StatCard from './StatCard'

describe('StatCard', () => {
  it.each(['card', 'inline'] as const)('%s 百分比逐帧增长或下降，不越过目标值', (variant) => {
    let frameId = 0
    const frames = new Map<number, FrameRequestCallback>()
    vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
      frames.set(++frameId, callback)
      return frameId
    })
    vi.stubGlobal('cancelAnimationFrame', (id: number) => frames.delete(id))
    const { rerender } = render(
      <StatCard title="构建成功率" value={28.6} suffix="%" variant={variant} />,
    )
    const read = () => Number(screen.getByTestId('stat-value').textContent?.replace('%', ''))
    try {
      expect(read()).toBe(0)
      for (const value of [28.6, 29.2, 29.8, 28.6, 0, 100]) {
        const from = read()
        rerender(<StatCard title="部署成功率" value={value} suffix="%" variant={variant} />)
        const samples = [from]
        for (let time = 0; time <= 816; time += 16) {
          act(() => {
            const pending = [...frames.values()]
            frames.clear()
            pending.forEach((callback) => callback(time))
          })
          const current = read()
          expect(current).toBeGreaterThanOrEqual(Math.min(from, value))
          expect(current).toBeLessThanOrEqual(Math.max(from, value))
          expect((current - samples[samples.length - 1]) * Math.sign(value - from)).toBeGreaterThanOrEqual(0)
          samples.push(current)
        }
        expect(read()).toBe(value)
        expect(samples.some((sample) => sample !== from && sample !== value)).toBe(true)
        if (value === 28.6 && from === 0) {
          expect(samples.some((sample) => !Number.isInteger(sample))).toBe(true)
          expect(samples).not.toContain(29)
        }
      }
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('渲染标题与数值，数值最终收敛到目标', async () => {
    render(<StatCard title="在线应用" value={128} />)
    expect(screen.getByText('在线应用')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('stat-value')).toHaveTextContent('128'), {
      timeout: 3000,
    })
  })

  it('支持后缀与色点', () => {
    render(<StatCard title="成功率" value={99} suffix="%" tone="success" />)
    expect(screen.getByText('%')).toBeInTheDocument()
    expect(document.querySelector('.ud-pill-dot')).toBeInTheDocument()
  })

  it('非数字值（如 --）直接展示不滚动', () => {
    render(<StatCard title="待审批" value="--" />)
    expect(screen.getByTestId('stat-value')).toHaveTextContent('--')
  })

  it('trend 节点渲染在数值下方，onClick 整卡可点', async () => {
    const onClick = vi.fn()
    render(
      <StatCard
        title="今日部署"
        value={5}
        trend={<span data-testid="stat-trend">较昨日 +25%</span>}
        onClick={onClick}
      />,
    )
    expect(screen.getByTestId('stat-trend')).toBeInTheDocument()
    const card = screen.getByTestId('stat-value').closest('.ant-card')
    expect(card).toHaveClass('ud-glass-hover')
    await userEvent.click(screen.getByTestId('stat-value'))
    expect(onClick).toHaveBeenCalledTimes(1)
  })
})
