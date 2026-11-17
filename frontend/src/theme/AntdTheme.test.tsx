import { render, screen } from '@testing-library/react'
import { Button, Pagination, theme } from 'antd'
import { beforeEach, describe, expect, it } from 'vitest'
import AntdTheme from './AntdTheme'
import { useThemeStore } from '../stores/themeStore'

function Probe() {
  const { token } = theme.useToken()
  return (
    <div>
      <span data-testid="primary">{token.colorPrimary}</span>
      <span data-testid="radius">{token.borderRadius}</span>
      <span data-testid="container-bg">{token.colorBgContainer}</span>
      <span data-testid="text-base">{token.colorText}</span>
      <Button type="primary">主按钮</Button>
    </div>
  )
}

describe('AntdTheme', () => {
  beforeEach(() => {
    useThemeStore.setState({ mode: 'light' })
    document.documentElement.removeAttribute('data-theme')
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

  it('浅色模式容器为实色白（alpha.container）', () => {
    render(
      <AntdTheme>
        <Probe />
      </AntdTheme>,
    )
    expect(screen.getByTestId('container-bg')).toHaveTextContent(/^#ffffff$/i)
  })

  it('暗色模式切 darkAlgorithm：容器底派生为深色', () => {
    useThemeStore.setState({ mode: 'dark' })
    render(
      <AntdTheme>
        <Probe />
      </AntdTheme>,
    )
    const bg = screen.getByTestId('container-bg').textContent ?? ''
    expect(bg.toLowerCase()).not.toBe('#ffffff')
    // slate 系暗底：colorBgBase 锚定 slate-900 派生
    const rgb = bg.match(/rgba?\((\d+), (\d+), (\d+)/)
    if (rgb) {
      const [, r, g, b] = rgb.map(Number) as unknown as number[]
      expect(r).toBeLessThan(80)
      expect(g).toBeLessThan(80)
      expect(b).toBeLessThan(120)
    }
  })

  it('暗色模式正文文字派生为浅色（colorTextBase 不能钉死深色）', () => {
    useThemeStore.setState({ mode: 'dark' })
    render(
      <AntdTheme>
        <Probe />
      </AntdTheme>,
    )
    const text = (screen.getByTestId('text-base').textContent ?? '').toLowerCase()
    // antd token 输出 hex（如 #0f172a）——断言红色通道高于 slate-600（#475569），即正文为浅色
    const hex = text.match(/^#([0-9a-f]{2})/)?.[1]
    const rgb = text.match(/rgba?\((\d+),/)?.[1]
    const redChannel = hex ? parseInt(hex, 16) : rgb ? Number(rgb) : NaN
    expect(redChannel).toBeGreaterThan(120)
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
