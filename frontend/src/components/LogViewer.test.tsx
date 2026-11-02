import { act, fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import LogViewer from './LogViewer'
import { LINE_HEIGHT, visibleRange } from '../utils/logWindowing'

/** jsdom 无真实布局：mock 视口高度让 windowing 可测 */
const mockViewport = (h: number) =>
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(h)

describe('visibleRange', () => {
  it('顶部：可见 20 行 + 下 overscan 10', () => {
    expect(visibleRange(0, 400, 30000)).toEqual({ start: 0, end: 30 })
  })

  it('中部：上下各留 overscan', () => {
    expect(visibleRange(10000, 400, 30000)).toEqual({ start: 490, end: 530 })
  })

  it('底部：end 收敛到总行数', () => {
    expect(visibleRange(599980, 400, 30000)).toEqual({ start: 29989, end: 30000 })
  })

  it('短列表：区间不超过总行数', () => {
    expect(visibleRange(0, 400, 3)).toEqual({ start: 0, end: 3 })
  })
})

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

  it('搜索 debounce：立即改关键词不计数，200ms 后计数并高亮命中行', () => {
    vi.useFakeTimers()
    render(<LogViewer lines={['INFO start', 'ERROR boom', 'INFO done']} />)
    fireEvent.change(screen.getByPlaceholderText('搜索日志…'), {
      target: { value: 'error' },
    })
    expect(screen.queryByText(/行匹配/)).toBeNull()
    act(() => {
      vi.advanceTimersByTime(200)
    })
    expect(screen.getByText('1 行匹配')).toBeInTheDocument()
    const row = screen.getByText('ERROR boom').closest('[data-log-row]')
    expect(row).not.toBeNull()
    expect(row).toHaveStyle({ background: 'rgba(229, 192, 123, 0.14)' })
    vi.useRealTimers()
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

  it('3 万行只渲染可见窗口，滚动后仍 ≤42 行 DOM', () => {
    mockViewport(400)
    const lines = Array.from({ length: 30000 }, (_, i) => `line-${i}`)
    const { container } = render(<LogViewer lines={lines} />)
    expect(container.querySelectorAll('[data-log-row]').length).toBeLessThanOrEqual(42)
    const pre = container.querySelector('pre') as HTMLElement
    fireEvent.scroll(pre, { target: { scrollTop: 300000 } })
    expect(container.querySelectorAll('[data-log-row]').length).toBeLessThanOrEqual(42)
    // 窗口内行内容正确
    expect(screen.getByText('line-15000')).toBeInTheDocument()
  })

  it('follow 模式追加行自动滚到底；手动上滚出现按钮，点击回底', () => {
    const scrollSpy = vi
      .spyOn(HTMLElement.prototype, 'scrollHeight', 'get')
      .mockReturnValue(600000)
    const { rerender, container } = render(<LogViewer lines={['a', 'b']} />)
    const pre = container.querySelector('pre') as HTMLElement
    rerender(<LogViewer lines={['a', 'b', 'c']} />)
    expect(pre.scrollTop).toBe(600000)
    // 手动上滚：远离底部 → 出现"滚动到底部"
    fireEvent.scroll(pre, { target: { scrollTop: 100000 } })
    expect(screen.getByRole('button', { name: /滚动到底部/ })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /滚动到底部/ }))
    expect(pre.scrollTop).toBe(3 * LINE_HEIGHT)
    scrollSpy.mockRestore()
  })

  it('超长行不折行：行与容器均 whiteSpace pre，容器可横向滚动', () => {
    const long = 'x'.repeat(2000)
    const { container } = render(<LogViewer lines={[long]} />)
    expect(container.querySelector('pre')).toHaveStyle({
      whiteSpace: 'pre',
      overflow: 'auto',
    })
    const row = container.querySelector('[data-log-row]') as HTMLElement
    expect(row).toHaveStyle({ whiteSpace: 'pre' })
    expect(screen.getByText(long)).toBeInTheDocument()
  })

  it('匹配计数封顶前 50000 行并附提示', () => {
    vi.useFakeTimers()
    const lines = Array.from({ length: 51000 }, (_, i) =>
      i === 7 ? 'needle here' : 'miss',
    )
    render(<LogViewer lines={lines} />)
    fireEvent.change(screen.getByPlaceholderText('搜索日志…'), {
      target: { value: 'needle' },
    })
    act(() => {
      vi.advanceTimersByTime(200)
    })
    expect(screen.getByText('1 行匹配（前 50000 行）')).toBeInTheDocument()
    vi.useRealTimers()
  })
})
