import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import GlassCard from './GlassCard'

describe('GlassCard', () => {
  it('渲染 children 并挂玻璃工具类', () => {
    render(<GlassCard>卡片内容</GlassCard>)
    expect(screen.getByText('卡片内容')).toBeInTheDocument()
    const card = screen.getByText('卡片内容').closest('.ant-card')
    expect(card).toHaveClass('ud-glass')
  })

  it('hoverable 挂浮起类', () => {
    render(<GlassCard hoverable>悬停卡</GlassCard>)
    const card = screen.getByText('悬停卡').closest('.ant-card')
    expect(card).toHaveClass('ud-glass-hover')
  })

  it('透传 className', () => {
    render(<GlassCard className="extra">透传</GlassCard>)
    const card = screen.getByText('透传').closest('.ant-card')
    expect(card).toHaveClass('extra')
  })

  it('透传 antd Card 属性（title/extra）', () => {
    render(
      <GlassCard title="卡题" extra={<span data-testid="card-extra">操</span>}>
        内容
      </GlassCard>,
    )
    expect(screen.getByText('卡题')).toBeInTheDocument()
    expect(screen.getByTestId('card-extra')).toBeInTheDocument()
  })
})
