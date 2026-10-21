import { act, render, screen } from '@testing-library/react'
import { Button, Pagination, theme } from 'antd'
import { describe, expect, it } from 'vitest'
import AntdTheme from './AntdTheme'
import { useThemeStore } from '../stores/themeStore'

function Probe() {
  const { token } = theme.useToken()
  return (
    <div>
      <span data-testid="primary">{token.colorPrimary}</span>
      <span data-testid="radius">{token.borderRadius}</span>
      <span data-testid="container">{token.colorBgContainer}</span>
      <Button type="primary">主按钮</Button>
    </div>
  )
}

describe('AntdTheme', () => {
  it('深浅色切换同步组件与页面主题，并保存偏好', () => {
    useThemeStore.setState({ mode: 'light' })
    render(
      <AntdTheme>
        <Probe />
      </AntdTheme>,
    )
    act(() => useThemeStore.getState().toggle())
    expect(document.documentElement.dataset.theme).toBe('dark')
    expect(screen.getByTestId('container')).toHaveTextContent(/^#222228$/i)
    expect(localStorage.getItem('ud.theme-mode')).toBe('dark')
    act(() => useThemeStore.getState().toggle())
    expect(document.documentElement.dataset.theme).toBe('light')
    expect(screen.getByTestId('container')).toHaveTextContent(/^#ffffff$/i)
    expect(localStorage.getItem('ud.theme-mode')).toBe('light')
  })
  it('antd token 使用克制中性主色与圆角', () => {
    render(
      <AntdTheme>
        <Probe />
      </AntdTheme>,
    )
    // antd 内部会把 token 颜色统一规范化为小写
    expect(screen.getByTestId('primary')).toHaveTextContent(/^#2563eb$/i)
    expect(screen.getByTestId('radius')).toHaveTextContent(/^8$/)
    expect(screen.getByRole('button', { name: '主按钮' })).toBeInTheDocument()
  })

  it('中文 locale 生效（antd 内置文案）', () => {
    // ConfigProvider zhCN 下内置文案为中文；size changer 选中项 title 由
    // locale.items_per_page 组合（en_US 下为 "10 / Page"），常驻 DOM 无需展开下拉
    render(
      <AntdTheme>
        <Pagination total={100} showSizeChanger />
      </AntdTheme>,
    )
    expect(screen.getByTitle('10 条/页')).toBeInTheDocument()
    expect(screen.getByTitle('上一页')).toBeInTheDocument()
  })
})
