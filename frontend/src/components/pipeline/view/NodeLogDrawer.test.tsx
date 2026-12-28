import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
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

  it('切换节点时重置「仅看错误」过滤状态，且开启过滤后日志为空也不会禁用解除按钮', async () => {
    const nodeA: PipelineRunNodeView = { ...failedView, id: 'rn-a', node_name: 'build-a' }
    const nodeB: PipelineRunNodeView = { ...failedView, id: 'rn-b', node_name: 'build-b', status: 'success', failure_detail: null }
    const { rerender } = render(<NodeLogDrawer node={nodeA} onClose={() => {}} />)
    await waitFor(() => expect(wsInstances).toHaveLength(1))
    act(() => {
      wsInstances[0].onmessage?.({ data: JSON.stringify({ type: 'log', content: 'info line' }) })
      wsInstances[0].onmessage?.({ data: JSON.stringify({ type: 'log', content: 'ERROR: boom' }) })
    })
    expect(await screen.findByText('ERROR: boom')).toBeInTheDocument()
    const filterBtn = screen.getByRole('button', { name: /仅看错误/ })
    fireEvent.click(filterBtn)
    expect(screen.queryByText('info line')).not.toBeInTheDocument()
    expect(filterBtn).toBeEnabled()

    // 切换到无错误行的新节点后，过滤自动复位，完整展示普通日志
    rerender(<NodeLogDrawer node={nodeB} onClose={() => {}} />)
    await waitFor(() => expect(wsInstances).toHaveLength(2))
    act(() => {
      wsInstances[1].onmessage?.({ data: JSON.stringify({ type: 'log', content: 'all good ok' }) })
    })
    expect(await screen.findByText('all good ok')).toBeInTheDocument()
  })

  it('仅 argocd_deploy 节点展示「查看部署详情」跳转按钮，ssh_deploy 不误链接部署详情', async () => {
    const onOpenDeployment = vi.fn()
    const argoNode: PipelineRunNodeView = {
      ...failedView,
      id: 'rn-argo',
      node_name: 'deploy-argo',
      node_type: 'argocd_deploy',
      external_ref: 'dep-uuid-123',
    }
    const sshNode: PipelineRunNodeView = {
      ...failedView,
      id: 'rn-ssh',
      node_name: 'deploy-ssh',
      node_type: 'ssh_deploy',
      external_ref: 'k8s-job-ssh-1',
    }
    const { rerender } = render(
      <NodeLogDrawer node={argoNode} onClose={() => {}} onOpenDeployment={onOpenDeployment} />,
    )
    await waitFor(() => expect(wsInstances).toHaveLength(1))
    act(() => {
      wsInstances[0].onmessage?.({ data: JSON.stringify({ type: 'error', reason: 'ws_unsupported' }) })
    })
    const btn = await screen.findByRole('button', { name: /查看部署详情/ })
    fireEvent.click(btn)
    expect(onOpenDeployment).toHaveBeenCalledWith('dep-uuid-123')

    rerender(
      <NodeLogDrawer node={sshNode} onClose={() => {}} onOpenDeployment={onOpenDeployment} />,
    )
    await waitFor(() => expect(wsInstances).toHaveLength(2))
    act(() => {
      wsInstances[1].onmessage?.({ data: JSON.stringify({ type: 'error', reason: 'ws_unsupported' }) })
    })
    await screen.findByTestId('node-log-notice')
    expect(screen.queryByRole('button', { name: /查看部署详情/ })).not.toBeInTheDocument()
  })
})
