import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import ShortcutsModal from './ShortcutsModal'

describe('ShortcutsModal', () => {
  it('open=false 不渲染', () => {
    render(<ShortcutsModal open={false} onClose={() => {}} />)
    expect(screen.queryByTestId('shortcuts-modal')).toBeNull()
  })

  it('open=true 渲染键位清单：撤销/重做/删除/连线/并行等条目', () => {
    render(<ShortcutsModal open onClose={() => {}} />)
    expect(screen.getByTestId('shortcuts-modal')).toBeTruthy()
    expect(screen.getByText('撤销')).toBeTruthy()
    expect(screen.getByText('重做')).toBeTruthy()
    expect(screen.getByText('删除选中节点')).toBeTruthy()
    expect(screen.getByText('建立依赖：同阶段=串行，跨阶段仅限自左向右')).toBeTruthy()
    expect(screen.getByText('向当前阶段追加节点；不连线即并行')).toBeTruthy()
    expect(screen.getByText('双击画布空白居中该点')).toBeTruthy()
  })

  it('点击关闭按钮回调 onClose', () => {
    const onClose = vi.fn()
    render(<ShortcutsModal open onClose={onClose} />)
    fireEvent.click(screen.getByRole('button', { name: /close|关闭/i }))
    expect(onClose).toHaveBeenCalled()
  })
})
