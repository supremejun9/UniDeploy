import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import PageHeader from './PageHeader'

describe('PageHeader', () => {
  it('渲染标题、副标题与右侧操作', () => {
    render(
      <PageHeader title="部署总览" subtitle="全环境发布状态一览" extra={<button>操作</button>} />,
    )
    expect(screen.getByText('部署总览')).toBeInTheDocument()
    expect(screen.getByText('全环境发布状态一览')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '操作' })).toBeInTheDocument()
  })

  it('副标题可省略', () => {
    render(<PageHeader title="应用管理" />)
    expect(screen.getByText('应用管理')).toBeInTheDocument()
    expect(screen.queryByText(/一览/)).not.toBeInTheDocument()
  })
})
