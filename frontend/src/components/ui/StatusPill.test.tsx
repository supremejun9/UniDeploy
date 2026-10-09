import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import StatusPill from './StatusPill'

describe('StatusPill', () => {
  it('渲染文本与语义 tone', () => {
    render(<StatusPill tone="success">运行中</StatusPill>)
    const pill = screen.getByText('运行中').closest('.ud-pill')
    expect(pill).toHaveAttribute('data-tone', 'success')
    expect(pill).toBeInTheDocument()
  })

  it('pulsing 修饰进行中流光', () => {
    render(
      <StatusPill tone="running" pulsing>
        部署中
      </StatusPill>,
    )
    expect(screen.getByText('部署中').closest('.ud-pill')).toHaveClass('ud-pill-pulsing')
  })

  it('五种 tone 都可渲染', () => {
    ;(['success', 'running', 'warning', 'error', 'neutral'] as const).forEach((tone) => {
      render(<StatusPill tone={tone}>{tone}</StatusPill>)
      expect(screen.getByText(tone).closest('.ud-pill')).toHaveAttribute('data-tone', tone)
    })
  })
})
