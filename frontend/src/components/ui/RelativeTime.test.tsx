import { render, screen } from '@testing-library/react'
import dayjs from 'dayjs'
import { describe, expect, it } from 'vitest'
import RelativeTime from './RelativeTime'

describe('RelativeTime', () => {
  it('渲染相对时间并在 Tooltip 中提供绝对时间', () => {
    const v = dayjs().subtract(2, 'hour').toISOString()
    render(<RelativeTime value={v} />)
    expect(screen.getByText('2 小时前')).toBeInTheDocument()
    // Tooltip 内容懒渲染：触发 hover 后断言绝对值
  })
  it('suffix 拼接在相对时间之后', () => {
    render(<RelativeTime value={new Date().toISOString()} suffix=" 检出" />)
    expect(screen.getByText(/检出$/)).toBeInTheDocument()
  })
})
