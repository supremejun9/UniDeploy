import { createRef } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest'
import LogViewer from './LogViewer'
import type { LogViewerHandle } from './LogViewer'
import { LINE_HEIGHT, visibleRange } from '../utils/logWindowing'

let viewportSpy: MockInstance | undefined

/** jsdom 无真实布局：mock 视口高度让 windowing 可测；spy 统一在 afterEach 恢复 */
const mockViewport = (h: number) => {
  viewportSpy?.mockRestore()
  viewportSpy = vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(h)
  return viewportSpy
}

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

  afterEach(() => {
    viewportSpy?.mockRestore()
    viewportSpy = undefined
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
    const mark = screen.getByText('ERROR')
    expect(mark.tagName).toBe('MARK')
    const row = mark.closest('[data-log-row]')
    expect(row).not.toBeNull()
    expect(row).toHaveStyle({ background: 'rgba(229, 192, 123, 0.14)' })
    vi.useRealTimers()
  })

  it('showLineNumbers：每行前置行号且内容不变，行号列 sticky 恒可见', () => {
    render(<LogViewer lines={['alpha', 'beta']} showLineNumbers height={200} />)
    expect(screen.getByText('1')).toBeInTheDocument()
    expect(screen.getByText('alpha')).toBeInTheDocument()
    expect(screen.getByText('2')).toBeInTheDocument()
    expect(screen.getByText('beta')).toBeInTheDocument()
    const lineno = screen.getByText('1')
    expect(lineno).toHaveStyle({ position: 'sticky', left: 0 })
    expect(lineno).toHaveClass('ud-log-lineno')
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

  it('容器 resize：ResizeObserver 触发后视口高度重算，卸载时 disconnect', () => {
    let roCallback: ResizeObserverCallback | undefined
    const disconnect = vi.fn()
    const roSpy = vi.spyOn(window, 'ResizeObserver').mockImplementation((callback) => {
      roCallback = callback
      return { observe: vi.fn(), unobserve: vi.fn(), disconnect } as unknown as ResizeObserver
    })
    mockViewport(400)
    const { container, unmount } = render(
      <LogViewer lines={Array.from({ length: 100 }, (_, i) => `r-${i}`)} />,
    )
    expect(container.querySelectorAll('[data-log-row]').length).toBe(30)
    mockViewport(800)
    act(() => {
      roCallback?.([], {} as ResizeObserver)
    })
    expect(container.querySelectorAll('[data-log-row]').length).toBe(50)
    unmount()
    expect(disconnect).toHaveBeenCalled()
    roSpy.mockRestore()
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

  it('Enter 跳当前视口之后下一条匹配，末尾回绕第一条', () => {
    vi.useFakeTimers()
    mockViewport(400)
    const lines = Array.from({ length: 60 }, (_, i) =>
      i === 5 || i === 20 || i === 40 ? 'hit here' : `row-${i}`,
    )
    const { container } = render(<LogViewer lines={lines} />)
    const pre = container.querySelector('pre') as HTMLElement
    const input = screen.getByPlaceholderText('搜索日志…')
    fireEvent.change(input, { target: { value: 'hit' } })
    act(() => {
      vi.advanceTimersByTime(200)
    })
    expect(screen.getByText('3 行匹配')).toBeInTheDocument()
    // antd 底层 rc-input 以 keyUp Enter 复位 keyLock，模拟真实键盘需成对派发
    const pressEnter = () => {
      fireEvent.keyDown(input, { key: 'Enter' })
      fireEvent.keyUp(input, { key: 'Enter' })
    }
    pressEnter()
    expect(pre.scrollTop).toBe(5 * LINE_HEIGHT)
    pressEnter()
    expect(pre.scrollTop).toBe(20 * LINE_HEIGHT)
    pressEnter()
    expect(pre.scrollTop).toBe(40 * LINE_HEIGHT)
    // 已到最后一条匹配：回绕到第一条
    pressEnter()
    expect(pre.scrollTop).toBe(5 * LINE_HEIGHT)
    vi.useRealTimers()
  })

  it('无匹配时 Enter 不动作', () => {
    vi.useFakeTimers()
    render(<LogViewer lines={['alpha', 'beta']} />)
    const input = screen.getByPlaceholderText('搜索日志…')
    fireEvent.change(input, { target: { value: 'zzz' } })
    act(() => {
      vi.advanceTimersByTime(200)
    })
    fireEvent.keyDown(input, { key: 'Enter' })
    fireEvent.keyUp(input, { key: 'Enter' })
    expect((document.querySelector('pre') as HTMLElement).scrollTop).toBe(0)
    vi.useRealTimers()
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

describe('LogViewer 外部工具栏模式（PodLogsModal 沉浸式终端）', () => {
  it('toolbar=false：无内嵌搜索/按钮，受控 keyword 高亮命中行，句柄可跳转下一匹配', () => {
    vi.useFakeTimers()
    const onMatchCount = vi.fn()
    const ref = createRef<LogViewerHandle>()
    const lines = ['INFO a error', 'INFO b', 'ERROR mid error', 'INFO c']
    const { container } = render(
      <LogViewer
        ref={ref}
        lines={lines}
        toolbar={false}
        keyword="error"
        onMatchCount={onMatchCount}
        height={200}
      />,
    )
    // 内嵌工具栏收敛到外部：搜索框 / 复制 / 下载按钮均不再渲染
    expect(screen.queryByPlaceholderText('搜索日志…')).toBeNull()
    expect(screen.queryByRole('button', { name: /复制全部/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /下载/ })).toBeNull()
    // 终端铺满容器：无预留工具栏的顶部 padding
    expect(container.querySelector('pre')).toHaveStyle({ paddingTop: '12px' })
    act(() => {
      vi.advanceTimersByTime(200)
    })
    // 匹配计数经 onMatchCount 上报（外部工具栏展示），命中行黄色底纹且行内关键词以 <mark> 高亮
    expect(onMatchCount).toHaveBeenCalledWith(2, false)
    const row = container.querySelector('[data-log-row="2"]')
    expect(row).not.toBeNull()
    expect(row).toHaveTextContent('ERROR mid error')
    expect(row).toHaveStyle({ background: 'rgba(229, 192, 123, 0.14)' })
    // 命令句柄：从视口行 0 跳到下一条匹配（行 2）
    const pre = container.querySelector('pre') as HTMLElement
    ref.current?.jumpToNextMatch()
    expect(pre.scrollTop).toBe(2 * LINE_HEIGHT)
    vi.useRealTimers()
  })
})
