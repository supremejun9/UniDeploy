import { act, fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import ResizableTable from './ResizableTable'

const columns = [
  { title: '应用', dataIndex: 'name', width: 160 },
  { title: '环境', dataIndex: 'environment', width: 110 },
  { title: '操作', key: 'actions', width: 100, fixed: 'right' as const },
]
const rows = [{ id: '1', name: 'unideploy', environment: 'zh' }]
const table = <ResizableTable rowKey="id" columns={columns} dataSource={rows} pagination={false} />

describe('ResizableTable', () => {
  it('调整列宽后保留数据，并支持恢复默认', () => {
    render(table)
    const handle = screen.getByRole('separator', { name: '调整应用列宽' })
    fireEvent.keyDown(handle, { key: 'ArrowRight' })
    expect(handle).toHaveAttribute('aria-valuenow', '170')
    expect(screen.getByText('unideploy')).toBeInTheDocument()
    expect(screen.queryByText('恢复默认列宽')).not.toBeInTheDocument()
    expect(screen.queryByRole('separator', { name: '调整操作列宽' })).not.toBeInTheDocument()
    fireEvent.keyDown(handle, { key: 'Home' })
    expect(handle).toHaveAttribute('aria-valuenow', '160')
  })

  it('宽屏拖动后面的列不重新分配前面自适应列的宽度', () => {
    let measure: (entries: unknown[]) => void = () => {}
    vi.stubGlobal('ResizeObserver', class {
      constructor(callback: typeof measure) { measure = callback }
      observe() {}
      disconnect() {}
    })
    try {
      render(<ResizableTable columns={[
        { title: '应用', dataIndex: 'name', width: 160, ellipsis: true },
        { title: '环境', dataIndex: 'environment', width: 110 },
        { title: '操作', key: 'actions', width: 100, fixed: 'right' },
      ]} dataSource={rows} rowKey="id" pagination={false} />)
      act(() => measure([{ contentRect: { width: 600 } }]))
      const app = screen.getByRole('separator', { name: '调整应用列宽' })
      const environment = screen.getByRole('separator', { name: '调整环境列宽' })
      expect(app).toHaveAttribute('aria-valuenow', '390')
      fireEvent.keyDown(environment, { key: 'ArrowRight' })
      expect(app).toHaveAttribute('aria-valuenow', '390')
      expect(environment).toHaveAttribute('aria-valuenow', '120')
      fireEvent.keyDown(environment, { key: 'ArrowLeft' })
      fireEvent.keyDown(environment, { key: 'ArrowLeft' })
      expect(app).toHaveAttribute('aria-valuenow', '390')
      expect(environment).toHaveAttribute('aria-valuenow', '100')
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('限制最小列宽，双击只恢复当前列', () => {
    render(table)
    const app = screen.getByRole('separator', { name: '调整应用列宽' })
    const environment = screen.getByRole('separator', { name: '调整环境列宽' })
    for (let i = 0; i < 30; i++) fireEvent.keyDown(app, { key: 'ArrowLeft' })
    expect(app).toHaveAttribute('aria-valuenow', '104')
    fireEvent.keyDown(environment, { key: 'ArrowRight' })
    fireEvent.doubleClick(app)
    expect(app).toHaveAttribute('aria-valuenow', '160')
    expect(environment).toHaveAttribute('aria-valuenow', '120')
  })

  it('重新进入页面使用默认布局，列宽不写入浏览器存储', () => {
    const first = render(table)
    fireEvent.keyDown(screen.getByRole('separator', { name: '调整应用列宽' }), {
      key: 'ArrowRight',
    })
    first.unmount()
    render(table)
    expect(screen.getByRole('separator', { name: '调整应用列宽' })).toHaveAttribute(
      'aria-valuenow',
      '160',
    )
    expect(localStorage.length).toBe(0)
  })
})
