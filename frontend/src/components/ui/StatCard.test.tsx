import { render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import StatCard from './StatCard'

describe('StatCard', () => {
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
})
