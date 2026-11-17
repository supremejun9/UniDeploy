import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckOutlined, CloseOutlined } from '@ant-design/icons'
import { Button, Input, Space, Statistic, Tag, Typography, message } from 'antd'
import { approveNodeApproval, getNodeApproval, rejectNodeApproval } from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import { useAuthStore } from '../../../stores/authStore'

interface ApprovalPanelProps {
  runId: string
  nodeRunId: string
  /** 审批动作成功后回调（运行画布刷新节点状态） */
  onChanged?: () => void
}

const APPROVAL_STATUS_TAG: Record<string, { color: string; text: string }> = {
  pending: { color: 'gold', text: '等待审批' },
  approved: { color: 'green', text: '已通过' },
  rejected: { color: 'red', text: '已拒绝' },
  expired: { color: 'default', text: '已超时' },
}

/**
 * 审批操作面板（节点日志抽屉内嵌）：审批单状态 + 剩余时间倒计时 + 通过/拒绝。
 * pending 时 10s 轮询兜底审批单状态推进（放行后节点转 success 由 SSE/轮询同步画布）。
 */
export default function ApprovalPanel({ runId, nodeRunId, onChanged }: ApprovalPanelProps) {
  const queryClient = useQueryClient()
  const [comment, setComment] = useState('')
  const [acting, setActing] = useState(false)
  // 审批权限：当前用户名命中审批人列表，或其角色命中（approvers 可能含角色名）
  const user = useAuthStore((s) => s.user)

  const approvalQuery = useQuery({
    queryKey: ['pipeline-node-approval', runId, nodeRunId],
    queryFn: () => getNodeApproval(runId, nodeRunId),
    refetchInterval: (query) => (query.state.data?.status === 'pending' ? 10000 : false),
  })
  const approval = approvalQuery.data
  if (approvalQuery.isLoading) {
    return <Typography.Text type="secondary">加载审批单…</Typography.Text>
  }
  if (!approval) {
    return null
  }
  const tag = APPROVAL_STATUS_TAG[approval.status] ?? APPROVAL_STATUS_TAG.pending
  const pending = approval.status === 'pending'
  const canOperate =
    !!user && (approval.approvers.includes(user.username) || approval.approvers.includes(user.role))

  const decide = async (action: 'approve' | 'reject') => {
    if (action === 'reject' && !comment.trim()) {
      message.warning('拒绝时必须填写原因')
      return
    }
    setActing(true)
    try {
      if (action === 'approve') {
        await approveNodeApproval(runId, nodeRunId, comment)
        message.success('已通过，流水线继续执行')
      } else {
        await rejectNodeApproval(runId, nodeRunId, comment)
        message.success('已拒绝，该节点将标记失败')
      }
      await queryClient.invalidateQueries({ queryKey: ['pipeline-node-approval', runId, nodeRunId] })
      onChanged?.()
    } catch (err) {
      message.error(extractErrorMessage(err))
    } finally {
      setActing(false)
    }
  }

  return (
    <div
      data-testid="approval-panel"
      style={{
        border: '1px solid var(--ud-chip-border)',
        borderRadius: 10,
        padding: '10px 14px',
        display: 'flex',
        flexDirection: 'column',
        gap: 8,
        background: 'var(--ud-node-bg-soft)',
      }}
    >
      <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
        <Tag color={tag.color} data-testid="approval-status" style={{ marginInlineEnd: 0 }}>
          {tag.text}
        </Tag>
        {pending && (
          <Statistic.Countdown
            data-testid="approval-countdown"
            title=""
            value={new Date(approval.expires_at).getTime()}
            format="D 天 HH:mm:ss"
            valueStyle={{ fontSize: 14 }}
          />
        )}
        <Typography.Text type="secondary" style={{ fontSize: 12, marginLeft: 'auto' }}>
          审批人：{approval.approvers.join(', ')}
        </Typography.Text>
      </div>
      {approval.comment && (
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          意见：{approval.comment}
          {approval.approved_by ? `（${approval.approved_by}）` : approval.rejected_by ? `（${approval.rejected_by}）` : ''}
        </Typography.Text>
      )}
      {pending && !canOperate && (
        <Typography.Text type="secondary" data-testid="approval-forbidden" style={{ fontSize: 12 }}>
          当前用户不在审批人列表，无法操作
        </Typography.Text>
      )}
      {pending && canOperate && (
        <>
          <Input
            data-testid="approval-comment"
            size="small"
            placeholder="审批意见（拒绝时必填）"
            value={comment}
            onChange={(e) => setComment(e.target.value)}
          />
          <Space>
            <Button
              data-testid="approval-approve"
              size="small"
              type="primary"
              icon={<CheckOutlined />}
              loading={acting}
              onClick={() => void decide('approve')}
            >
              通过
            </Button>
            <Button
              data-testid="approval-reject"
              size="small"
              danger
              icon={<CloseOutlined />}
              loading={acting}
              onClick={() => void decide('reject')}
            >
              拒绝
            </Button>
          </Space>
        </>
      )}
    </div>
  )
}
