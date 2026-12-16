import { act, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import NodeLogDrawer from './NodeLogDrawer'
import type { PipelineRunNodeView } from '../../../types/pipeline'

vi.mock('../../../api/pods', () => ({ fetchWsTicket: vi.fn().mockResolvedValue('t') }))
vi.mock('../../../api/pipelines', () => ({ buildNodeLogsWebSocketUrl: vi.fn(() => 'ws://localhost/zone') }))

// WebSocket stub：捕获实例，测试中手动推送日志帧（无消息时组件挂起等待，不报错）。
// stub 放 beforeEach（而非模块顶层）——afterEach unstub 后每个用例重新注入，杜绝泄漏
const wsInstances: Array<{
  onmessage: ((e: { data: string }) => void) | null
  onclose: (() => void) | null
}> = []
class WsStub {
  onmessage: ((e: { data: string }) => void) | null = null
  onerror: (() => void) | null = null
  onclose: (() => void) | null = null
  constructor() {
    wsInstances.push(this)
  }
  close() {}
}
beforeEach(() => {
  vi.stubGlobal('WebSocket', WsStub)
})

// 防 stub 泄漏到同文件后续新增的真实 WebSocket 用例
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  wsInstances.length = 0
})

const failedView = {
  id: 'rn-1',
  run_id: 'run-1',
  node_id: 'n-1',
  node_name: 'build-1',
  node_type: 'buildkit',
  config_snapshot: {},
  status: 'failed',
  external_ref: '',
  started_at: null,
  finished_at: null,
  duration_seconds: null,
  outputs: {},
  failure_detail: {
    stage: 'run',
    category: 'exec',
    summary: '退出码 1：脚本执行失败',
    source: 'platform',
    occurred_at: '2026-01-01T00:00:00Z',
  },
} as unknown as PipelineRunNodeView

describe('NodeLogDrawer 日志快照', () => {
  it('同一节点更新为终态时保留日志和原连接', async () => {
    const liveView: PipelineRunNodeView = { ...failedView, status: 'running', external_ref: 'job-1' }
    const onClose = vi.fn()
    const { rerender } = render(<NodeLogDrawer node={liveView} onClose={onClose} />)
    await waitFor(() => expect(wsInstances).toHaveLength(1))
    act(() => wsInstances[0].onmessage?.({ data: JSON.stringify({ type: 'log', content: 'building…' }) }))
    expect(await screen.findByText('building…')).toBeInTheDocument()
    rerender(<NodeLogDrawer node={{ ...liveView, status: 'failed', finished_at: '2026-01-01T00:01:00Z' }} onClose={onClose} />)
    expect(await screen.findByText('已结束 · 快照')).toBeInTheDocument()
    expect(screen.getByText('building…')).toBeInTheDocument()
    expect(wsInstances).toHaveLength(1)
  })

  it('failed 节点打开时展示 failure_detail 摘要与行号日志', async () => {
    render(<NodeLogDrawer node={failedView} onClose={() => {}} />)
    expect(await screen.findByText('退出码 1：脚本执行失败')).toBeInTheDocument()
    await waitFor(() => expect(wsInstances.length).toBeGreaterThan(0))
    act(() => {
      wsInstances[0]?.onmessage?.({ data: JSON.stringify({ type: 'log', content: 'ERROR: exit code 1' }) })
    })
    expect(await screen.findByText('ERROR: exit code 1')).toBeInTheDocument()
    expect(document.querySelector('.ud-log-lineno')).toBeInTheDocument()
    expect(screen.getByText('1')).toBeInTheDocument()
  })

  it('连接意外断开时保留日志并延迟重连', async () => {
    vi.useFakeTimers()
    render(<NodeLogDrawer node={failedView} onClose={() => {}} />)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0)
    })
    expect(wsInstances).toHaveLength(1)
    act(() => wsInstances[0].onmessage?.({ data: JSON.stringify({ type: 'log', content: 'before-drop' }) }))
    act(() => wsInstances[0].onclose?.())
    await act(async () => {
      await vi.advanceTimersByTimeAsync(100)
    })
    expect(screen.getByText('before-drop')).toBeInTheDocument()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3100)
    })
    expect(wsInstances).toHaveLength(2)
    expect(screen.getByText('before-drop')).toBeInTheDocument()
  })
})
