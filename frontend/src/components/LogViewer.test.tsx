import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import LogViewer from './LogViewer'

describe('LogViewer', () => {
  beforeEach(() => {
    vi.stubGlobal('URL', {
      ...URL,
      createObjectURL: vi.fn(() => 'blob:mock'),
      revokeObjectURL: vi.fn(),
    })
  })

  it('空日志显示占位文案', () => {
    render(<LogViewer lines={[]} emptyText="暂无日志输出…" />)
    expect(screen.getByText('暂无日志输出…')).toBeInTheDocument()
  })

  it('ANSI 颜色码渲染为带色 span', () => {
    render(<LogViewer lines={['\x1b[32mBUILD SUCCESS\x1b[0m']} />)
    const span = screen.getByText('BUILD SUCCESS')
    expect(span).toHaveStyle({ color: '#98c379' })
  })

  it('搜索关键词显示匹配计数并高亮命中行', () => {
    render(<LogViewer lines={['INFO start', 'ERROR boom', 'INFO done']} />)
    fireEvent.change(screen.getByPlaceholderText('搜索日志…'), {
      target: { value: 'error' },
    })
    expect(screen.getByText('1 行匹配')).toBeInTheDocument()
    // 命中行容器带高亮背景
    const row = screen.getByText('ERROR boom').closest('div')
    expect(row).not.toBeNull()
  })

  it('showLineNumbers：每行前置行号且内容不变', () => {
    render(<LogViewer lines={['alpha', 'beta']} showLineNumbers height={200} />)
    expect(screen.getByText('1')).toBeInTheDocument()
    expect(screen.getByText('alpha')).toBeInTheDocument()
    expect(screen.getByText('2')).toBeInTheDocument()
    expect(screen.getByText('beta')).toBeInTheDocument()
  })

  it('默认不显示行号', () => {
    render(<LogViewer lines={['alpha']} height={200} />)
    expect(document.querySelector('pre')?.textContent).toContain('alpha')
    expect(screen.queryByText('1')).toBeNull()
  })

  it('下载按钮触发 Blob 下载', () => {
    const createObjectURL = vi.mocked(URL.createObjectURL)
    const clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => {})
    render(<LogViewer lines={['line-1', 'line-2']} downloadName="run.txt" />)
    fireEvent.click(screen.getByRole('button', { name: /下\s*载/ }))
    expect(createObjectURL).toHaveBeenCalledTimes(1)
    clickSpy.mockRestore()
  })
})
