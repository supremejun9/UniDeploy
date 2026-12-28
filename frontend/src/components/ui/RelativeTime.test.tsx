import { render, screen } from '@testing-library/react'
import dayjs from 'dayjs'
import { describe, expect, it } from 'vitest'
import RelativeTime from './RelativeTime'

describe('RelativeTime', () => {
  it('渲染相对时间并在 Tooltip 中提供绝对时间', () => {
    const v = dayjs().subtract(2, 'hour').toISOString()
    render(<RelativeTime value={v} />)
    expect(screen.getByText('2 小时前')).toBeInTheDocument()
  })

  it('suffix 拼接在相对时间之后', () => {
    render(<RelativeTime value={new Date().toISOString()} suffix=" 检出" />)
    expect(screen.getByText(/检出$/)).toBeInTheDocument()
  })

  it('无效或空时间字符串安全降级为 -，避免渲染 Invalid Date', () => {
    const { rerender } = render(<RelativeTime value="invalid-timestamp" />)
    expect(screen.getByText('-')).toBeInTheDocument()
    expect(screen.queryByText(/Invalid Date/i)).not.toBeInTheDocument()

    rerender(<RelativeTime value="" />)
    expect(screen.getByText('-')).toBeInTheDocument()
  })
})
