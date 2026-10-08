import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import NotFoundPage from './NotFoundPage'

describe('NotFoundPage', () => {
  it('渲染 404 渐变字与返回按钮', () => {
    render(<NotFoundPage />)
    expect(screen.getByTestId('notfound-404')).toBeInTheDocument()
    expect(screen.getByText('页面不存在或已被移动')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: '返回首页' })).toHaveAttribute(
      'href',
      '/dashboard',
    )
  })
})
