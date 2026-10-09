import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import GradientButton from './GradientButton'

describe('GradientButton', () => {
  it('渲染渐变主按钮并触发点击', async () => {
    const onClick = vi.fn()
    render(<GradientButton onClick={onClick}>＋ 发起部署</GradientButton>)
    const btn = screen.getByRole('button', { name: '＋ 发起部署' })
    expect(btn).toHaveClass('ud-gradient-btn')
    await userEvent.click(btn)
    expect(onClick).toHaveBeenCalledTimes(1)
  })

  it('调用方 className 与渐变类共存', () => {
    render(<GradientButton className="w-full">共存</GradientButton>)
    // antd 对两个汉字 children 自动插空格，渲染为「共 存」
    const btn = screen.getByRole('button', { name: /共\s*存/ })
    expect(btn).toHaveClass('ud-gradient-btn')
    expect(btn).toHaveClass('w-full')
  })
})
