import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import PrimaryButton from './PrimaryButton'

describe('PrimaryButton', () => {
  it('渲染品牌主按钮并触发点击', async () => {
    const onClick = vi.fn()
    render(<PrimaryButton onClick={onClick}>＋ 发起部署</PrimaryButton>)
    const btn = screen.getByRole('button', { name: '＋ 发起部署' })
    expect(btn).toHaveClass('ud-primary-btn')
    await userEvent.click(btn)
    expect(onClick).toHaveBeenCalledTimes(1)
  })

  it('调用方 className 与主按钮类共存', () => {
    render(<PrimaryButton className="w-full">共存</PrimaryButton>)
    // antd 对两个汉字 children 自动插空格，渲染为「共 存」
    const btn = screen.getByRole('button', { name: /共\s*存/ })
    expect(btn).toHaveClass('ud-primary-btn')
    expect(btn).toHaveClass('w-full')
  })
})
