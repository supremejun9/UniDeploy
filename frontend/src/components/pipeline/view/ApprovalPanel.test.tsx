import { describe, expect, it, vi, beforeEach } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import ApprovalPanel from './ApprovalPanel'
import { useAuthStore } from '../../../stores/authStore'
import type { PipelineNodeApproval } from '../../../types/pipeline'

const approval = (partial: Partial<PipelineNodeApproval>): PipelineNodeApproval => ({
  id: 'ap-1',
  run_id: 'run-1',
  node_run_id: 'node-1',
  status: 'pending',
  attempt: 0,
  approvers: ['alice', 'bob'],
  approved_by: null,
  rejected_by: null,
  comment: null,
  expires_at: new Date(Date.now() + 3600_000).toISOString(),
  created_at: new Date().toISOString(),
  updated_at: new Date().toISOString(),
  ...partial,
})

function withClient(ui: React.ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}

vi.mock('../../../api/pipelines', () => ({
  getNodeApproval: vi.fn(),
  approveNodeApproval: vi.fn(),
  rejectNodeApproval: vi.fn(),
}))

const APPROVAL_PERMS = ['approvals:view', 'approvals:approve', 'approvals:reject']

/** 以指定用户身份渲染（审批资格按 username/role 命中 approvers，操作按钮还要求审批权限键） */
function login(
  username: string,
  role: 'admin' | 'ops' | 'developer' = 'developer',
  permissions: string[] | null = APPROVAL_PERMS,
) {
  useAuthStore.getState().setAuth({ id: 'u1', username, email: '', role }, permissions)
}

describe('ApprovalPanel 审批面板', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    // 默认以审批人 alice 登录（approvers 含用户名）
    login('alice')
  })

  it('pending 单渲染倒计时、审批人与通过/拒绝按钮', async () => {
    const { getNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval).mockResolvedValue(approval({}))
    withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting />)
    expect(await screen.findByTestId('approval-panel')).toBeInTheDocument()
    expect(screen.getByText('等待审批')).toBeInTheDocument()
    expect(screen.getByTestId('approval-countdown')).toBeInTheDocument()
    expect(screen.getByText(/alice, bob/)).toBeInTheDocument()
    expect(screen.getByTestId('approval-approve')).toBeInTheDocument()
    expect(screen.getByTestId('approval-reject')).toBeInTheDocument()
  })

  it('节点已开始而审批单尚未创建时，继续轮询并显示后来取得的单据', async () => {
    const { getNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval)
      .mockRejectedValueOnce(new Error('审批单尚未创建'))
      .mockResolvedValue(approval({}))
    vi.useFakeTimers()
    const view = withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting />)
    try {
      await act(async () => vi.advanceTimersByTimeAsync(50))
      expect(screen.getByText('暂未取得审批单，稍后自动重试。')).toBeInTheDocument()
      expect(getNodeApproval).toHaveBeenCalledTimes(1)

      await act(async () => vi.advanceTimersByTimeAsync(10000))
      expect(getNodeApproval).toHaveBeenCalledTimes(2)
      expect(screen.getByTestId('approval-status')).toHaveTextContent('等待审批')
      expect(screen.getByTestId('approval-approve')).toBeEnabled()
    } finally {
      view.unmount()
      vi.useRealTimers()
    }
  })

  it('当前用户角色命中审批人列表时同样可操作', async () => {
    const { getNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval).mockResolvedValue(approval({ approvers: ['ops', 'carol'] }))
    login('zhang', 'ops')
    withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting />)
    await screen.findByTestId('approval-panel')
    expect(screen.getByTestId('approval-approve')).toBeInTheDocument()
    expect(screen.queryByTestId('approval-forbidden')).not.toBeInTheDocument()
  })

  it('用户名与角色均未命中审批人：隐藏操作按钮并提示无权限', async () => {
    const { getNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval).mockResolvedValue(approval({ approvers: ['alice', 'ops'] }))
    login('zhang', 'developer')
    withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting />)
    await screen.findByTestId('approval-panel')
    expect(screen.queryByTestId('approval-approve')).not.toBeInTheDocument()
    expect(screen.queryByTestId('approval-reject')).not.toBeInTheDocument()
    expect(screen.getByTestId('approval-forbidden')).toBeInTheDocument()
  })

  it('拒绝无意见被拦截；填写意见后调用 reject 并回调 onChanged', async () => {
    const { getNodeApproval, rejectNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval).mockResolvedValue(approval({}))
    vi.mocked(rejectNodeApproval).mockResolvedValue(approval({ status: 'rejected', rejected_by: 'alice', comment: '风险高' }))
    const onChanged = vi.fn()
    withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting onChanged={onChanged} />)
    await screen.findByTestId('approval-panel')
    fireEvent.click(screen.getByTestId('approval-reject'))
    expect(await screen.findByText(/拒绝时必须填写原因/)).toBeInTheDocument()
    expect(rejectNodeApproval).not.toHaveBeenCalled()
    fireEvent.change(screen.getByTestId('approval-comment'), { target: { value: '风险高' } })
    fireEvent.click(screen.getByTestId('approval-reject'))
    await waitFor(() => expect(rejectNodeApproval).toHaveBeenCalledWith('run-1', 'node-1', 0, '风险高'))
    await waitFor(() => expect(onChanged).toHaveBeenCalled())
  })

  it('命中审批人但缺 approvals:approve/reject 权限：隐藏操作按钮并提示无审批权限', async () => {
    const { getNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval).mockResolvedValue(approval({}))
    login('alice', 'developer', ['approvals:view'])
    withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting />)
    await screen.findByTestId('approval-panel')
    expect(screen.queryByTestId('approval-approve')).not.toBeInTheDocument()
    expect(screen.queryByTestId('approval-reject')).not.toBeInTheDocument()
    expect(screen.getByTestId('approval-forbidden')).toHaveTextContent('当前账号无审批权限')
  })

  it('终态单不渲染操作按钮，展示状态与意见', async () => {
    const { getNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval).mockResolvedValue(approval({ status: 'approved', approved_by: 'bob', comment: 'ok' }))
    withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting />)
    await screen.findByTestId('approval-panel')
    expect(screen.getByText('已通过')).toBeInTheDocument()
    expect(screen.queryByTestId('approval-approve')).not.toBeInTheDocument()
    expect(screen.getByText(/意见：ok/)).toBeInTheDocument()
  })

  it('多角色 user.roles 数组中任意角色命中审批人列表时允许操作', async () => {
    const { getNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval).mockResolvedValue(approval({ approvers: ['release-lead'] }))
    useAuthStore
      .getState()
      .setAuth(
        { id: 'u2', username: 'li', email: '', role: 'developer', roles: ['developer', 'release-lead'] } as never,
        APPROVAL_PERMS,
      )
    withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting />)
    await screen.findByTestId('approval-panel')
    expect(screen.getByTestId('approval-approve')).toBeInTheDocument()
    expect(screen.queryByTestId('approval-forbidden')).not.toBeInTheDocument()
  })

  it('S9：发起人本人查看审批面板时置灰禁用「通过」按钮，保留「拒绝」可用', async () => {
    const { getNodeApproval } = await import('../../../api/pipelines')
    vi.mocked(getNodeApproval).mockResolvedValue(approval({ approvers: ['alice'] }))
    login('alice', 'ops')
    withClient(<ApprovalPanel runId="run-1" nodeRunId="node-1" awaiting triggeredBy="alice" />)
    expect(await screen.findByTestId('approval-approve')).toBeDisabled()
    expect(screen.getByTestId('approval-reject')).toBeEnabled()
  })
})
