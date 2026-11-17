import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import ErrorBoundary from './ErrorBoundary'

// 声明返回 ReactNode：组件函数只抛错也必须满足 JSX 元素类型约束
function Bomb({ message }: { message: string }): ReactNode {
  throw new Error(message)
}

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('ErrorBoundary', () => {
  it('无异常时正常渲染子树', () => {
    render(
      <ErrorBoundary>
        <div>正常内容</div>
      </ErrorBoundary>,
    )
    expect(screen.getByText('正常内容')).toBeInTheDocument()
  })

  it('渲染异常时显示兜底页与错误信息', () => {
    render(
      <ErrorBoundary>
        <Bomb message="store 炸了" />
      </ErrorBoundary>,
    )
    expect(screen.getByText('页面出现异常')).toBeInTheDocument()
    expect(screen.getByText('store 炸了')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '返回仪表盘' })).toBeInTheDocument()
  })

  it('点击重置清空错误态并跳转仪表盘', () => {
    const location = { href: '', hash: '#/settings' }
    Object.defineProperty(window, 'location', { value: location, writable: true })

    render(
      <ErrorBoundary>
        <Bomb message="boom" />
      </ErrorBoundary>,
    )
    expect(screen.getByText('页面出现异常')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '返回仪表盘' }))
    expect(location.href).toBe('/dashboard')
    expect(location.hash).toBe('')

    // 真实语义：重置伴随整页跳转 /dashboard，错误态随之消亡（此处不模拟重复渲染）
  })

  it('传入 onReset 时重置仅清错误态并回调，不跳转仪表盘', () => {
    const location = { href: '', hash: '#/records' }
    Object.defineProperty(window, 'location', { value: location, writable: true })
    const onReset = vi.fn()
    const { rerender } = render(
      <ErrorBoundary key="epoch-0" onReset={onReset} resetLabel="重试画布">
        <Bomb message="boom" />
      </ErrorBoundary>,
    )
    expect(screen.getByText('页面出现异常')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '重试画布' }))
    expect(onReset).toHaveBeenCalledTimes(1)
    expect(location.href).toBe('')

    // 重置回调由父组件换 key 重挂载边界（class boundary 对同 key 子树
    // 会立刻重新捕获抛错），新纪元健康子树正常渲染
    rerender(
      <ErrorBoundary key="epoch-1" onReset={onReset} resetLabel="重试画布">
        <div>画布内容</div>
      </ErrorBoundary>,
    )
    expect(screen.getByText('画布内容')).toBeInTheDocument()
  })
})
