import { useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { isAxiosError } from 'axios'
import { CheckOutlined, CloseOutlined, CopyOutlined } from '@ant-design/icons'
import { Button, Input, Space, Statistic, Tag, Tooltip, Typography, message } from 'antd'
import { approveNodeApproval, getNodeApproval, rejectNodeApproval } from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import { useAuthStore } from '../../../stores/authStore'
import { PERM, hasPerm } from '../../../auth/permissions'

interface ApprovalPanelProps {
  runId: string
  nodeRunId: string
  awaiting: boolean
  /** S9：运行发起人用户名，用于职责分离（SoD）前端预置灰「通过」按钮 */
  triggeredBy?: string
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
 * 审批操作面板：审批单状态 + 剩余时间倒计时 + 通过/拒绝。
 * pending 时 10s 轮询兜底审批单状态推进（放行后节点转 success 由 SSE/轮询同步画布）。
 */
export default function ApprovalPanel({ runId, nodeRunId, awaiting, triggeredBy, onChanged }: ApprovalPanelProps) {
  const [draft, setDraft] = useState<{ key: string; comment: string }>()
  const [acting, setActing] = useState(false)
  const inFlight = useRef(false)
  // 审批权限：当前用户名/角色命中审批人列表（approvers 可能含角色名），且具备对应审批权限键
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)

  const approvalQuery = useQuery({
    queryKey: ['pipeline-node-approval', runId, nodeRunId],
    queryFn: () => getNodeApproval(runId, nodeRunId),
    refetchInterval: awaiting ? 10000 : false,
  })
  const approval = approvalQuery.data
  if (approvalQuery.isLoading) {
    return <Typography.Text type="secondary">加载审批单…</Typography.Text>
  }
  if (!approval) {
    return <Typography.Text type="secondary">{awaiting ? '暂未取得审批单，稍后自动重试。' : '未取得审批单。'}</Typography.Text>
  }
  const tag = APPROVAL_STATUS_TAG[approval.status] ?? APPROVAL_STATUS_TAG.pending
  const pending = approval.status === 'pending'
  const validAttempt = Number.isInteger(approval.attempt) && approval.attempt >= 0
  const userRoles = user?.roles?.length ? user.roles : user?.role ? [user.role] : []
  const isApprover =
    !!user &&
    (approval.approvers.includes(user.username) ||
      userRoles.some((r) => approval.approvers.includes(r)))
  const isSelfInitiated = !!user?.username && !!triggeredBy && triggeredBy === user.username
  const canApprove = isApprover && hasPerm(user, permissions, PERM.ApprovalsApprove) && !isSelfInitiated
  const canReject = isApprover && hasPerm(user, permissions, PERM.ApprovalsReject)
  const canOperate = isApprover && (hasPerm(user, permissions, PERM.ApprovalsApprove) || canReject)
  const scope = `${runId}:${nodeRunId}:${approval.attempt}`
  const comment = draft?.key === scope ? draft.comment : ''

  const decide = async (action: 'approve' | 'reject') => {
    if (inFlight.current || !awaiting || !pending || !canOperate || !validAttempt || approvalQuery.isError) return
    if (action === 'approve' && !canApprove) return
    if (action === 'reject' && !canReject) return
    if (action === 'reject' && !comment.trim()) {
      message.warning('拒绝时必须填写原因')
      return
    }
    inFlight.current = true
    setActing(true)
    try {
      if (action === 'approve') {
        await approveNodeApproval(runId, nodeRunId, approval.attempt, comment)
        message.success('已通过，流水线继续执行')
      } else {
        await rejectNodeApproval(runId, nodeRunId, approval.attempt, comment)
        message.success('已拒绝，该节点将标记失败')
      }
      setDraft(undefined)
      await approvalQuery.refetch()
      onChanged?.()
    } catch (err) {
      const status = isAxiosError(err) ? err.response?.status : undefined
      if (status === 409 || status === 404) {
        setDraft(undefined)
        message.warning('审批单或运行状态已变化，请核对当前轮次后重新操作。')
        await approvalQuery.refetch()
        onChanged?.()
      } else {
        message.error(extractErrorMessage(err))
      }
    } finally {
      inFlight.current = false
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
      <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: '4px 8px' }}>
        <Tag color={tag.color} data-testid="approval-status" style={{ marginInlineEnd: 0 }}>
          {tag.text}
        </Tag>
        {pending && (
          <Statistic.Timer
            data-testid="approval-countdown"
            type="countdown"
            title=""
            value={new Date(approval.expires_at).getTime()}
            format="D 天 HH:mm:ss"
            valueStyle={{ fontSize: 14 }}
          />
        )}
        {validAttempt && <Typography.Text type="secondary">第 {approval.attempt + 1} 轮</Typography.Text>}
        <Typography.Text type="secondary" style={{ fontSize: 12, overflowWrap: 'anywhere' }}>
          审批人：{approval.approvers.join(', ')}
        </Typography.Text>
        {pending && (
          <Button
            type="link"
            size="small"
            icon={<CopyOutlined />}
            data-testid="approval-copy-link"
            style={{ padding: 0, height: 'auto', fontSize: 12 }}
            onClick={async () => {
              const url = window.location.href
              const text = `【待审批】请协助审批流水线发布（审批人：${approval.approvers.join(' / ')}）：${url}`
              try {
                await navigator.clipboard.writeText(text)
                message.success('已复制催办文案与审批链接，可直接发给审批人')
              } catch {
                message.info(url)
              }
            }}
          >
            复制催办链接
          </Button>
        )}
      </div>
      {approval.comment && (
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          意见：{approval.comment}
          {approval.approved_by ? `（${approval.approved_by}）` : approval.rejected_by ? `（${approval.rejected_by}）` : ''}
        </Typography.Text>
      )}
      {pending && !isApprover && (
        <Typography.Text type="secondary" data-testid="approval-forbidden" style={{ fontSize: 12 }}>
          当前用户不在审批人列表，无法操作
        </Typography.Text>
      )}
      {pending && isApprover && !canOperate && (
        <Typography.Text type="secondary" data-testid="approval-forbidden" style={{ fontSize: 12 }}>
          当前账号无审批权限（approvals:approve / approvals:reject）
        </Typography.Text>
      )}
      {awaiting && (approvalQuery.isError || !validAttempt) && (
        <Typography.Text type="secondary">当前轮次尚未确认，等待刷新后再审批。</Typography.Text>
      )}
      {awaiting && pending && canOperate && validAttempt && !approvalQuery.isError && (
        <>
          <Input
            data-testid="approval-comment"
            size="small"
            placeholder="审批意见（拒绝时必填）"
            value={comment}
            disabled={acting}
            onChange={(e) => setDraft({ key: scope, comment: e.target.value })}
          />
          <Space>
            {isApprover && hasPerm(user, permissions, PERM.ApprovalsApprove) && (
              isSelfInitiated ? (
                <Tooltip title="不允许审批自己发起的流水线运行（职责分离）">
                  <span>
                    <Button
                      data-testid="approval-approve"
                      size="small"
                      type="primary"
                      icon={<CheckOutlined />}
                      disabled
                    >
                      通过
                    </Button>
                  </span>
                </Tooltip>
              ) : (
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
              )
            )}
            {canReject && (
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
            )}
          </Space>
        </>
      )}
    </div>
  )
}
