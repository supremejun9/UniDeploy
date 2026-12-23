import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AuditOutlined,
  CheckOutlined,
  CloseOutlined,
  PartitionOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Descriptions,
  Drawer,
  Form,
  Input,
  Modal,
  Space,
  Statistic,
  Steps,
  Tabs,
  Tag,
  Typography,
  message,
} from 'antd'
import dayjs from 'dayjs'
import EmptyState from '../components/EmptyState'
import {
  approveDeployment,
  getDeploymentApproval,
  listDeployments,
  rejectDeployment,
} from '../api/deployments'
import {
  approveNodeApproval,
  listPipelineApprovals,
  rejectNodeApproval,
} from '../api/pipelines'
import { extractErrorMessage } from '../api/client'
import { PERM, hasPerm } from '../auth/permissions'
import { useAuthStore } from '../stores/authStore'
import DisabledWithReason from '../components/DisabledWithReason'
import GlassCard from '../components/ui/GlassCard'
import PageHeader from '../components/ui/PageHeader'
import StatusPill from '../components/ui/StatusPill'
import RelativeTime from '../components/ui/RelativeTime'
import { ui } from '../theme/tokens'
import type { DeploymentRecord } from '../types/deployment'
import type { PipelineApprovalItem } from '../types/pipeline'

const URGENT_THRESHOLD_MS = 4 * 3600000

type ApprovalTab = 'pending' | 'approved' | 'rejected'

const TAB_QUERY: Record<ApprovalTab, { status?: string; approval_status?: 'approved' | 'rejected' }> = {
  pending: { status: 'pending_approval' },
  // 审批通过后部署记录会迅速流转 pending→running→success，必须按审批单状态查而非 deployment.status='approved'
  approved: { approval_status: 'approved' },
  rejected: { approval_status: 'rejected' },
}

const TAB_LABEL: Record<ApprovalTab, string> = {
  pending: '待我审批',
  approved: '已通过',
  rejected: '已拒绝',
}

/** 4 小时响应 SLA 预警提示（仅提示响应节奏，与真实审批过期时间 expires_at 区分） */
function slaWarning(createdAt: string): { text: string; breached: boolean } | null {
  const ms = dayjs(createdAt).add(4, 'hour').diff(dayjs())
  if (ms <= 0) return { text: '已超 4h 响应 SLA', breached: true }
  if (ms < 3600000) return { text: '临近 4h 响应 SLA', breached: false }
  return null
}

/** 真实审批过期倒计时（严格对齐 approval.expires_at） */
function expiryRemaining(expiresAt?: string | null): { text: string; urgent: boolean; expired: boolean } | null {
  if (!expiresAt) return null
  const ms = dayjs(expiresAt).diff(dayjs())
  if (ms <= 0) return { text: '已过期', urgent: true, expired: true }
  const totalMinutes = Math.floor(ms / 60000)
  const days = Math.floor(totalMinutes / (24 * 60))
  const hours = Math.floor((totalMinutes % (24 * 60)) / 60)
  const minutes = totalMinutes % 60
  const label = days > 0 ? `距过期 ${days}天 ${hours}h` : `距过期 ${hours}h ${minutes}m`
  return { text: label, urgent: ms < URGENT_THRESHOLD_MS, expired: false }
}

function ApprovalCountdown({ expiresAt }: { expiresAt: string }) {
  const ms = dayjs(expiresAt).diff(dayjs())
  if (ms <= 0) return <Typography.Text type="danger">已过期</Typography.Text>
  return (
    <Statistic.Timer
      type="countdown"
      value={dayjs(expiresAt).valueOf()}
      format="D 天 HH:mm:ss"
      suffix="后过期"
      valueStyle={{ fontSize: 14, color: ms < URGENT_THRESHOLD_MS ? ui.errorText : undefined }}
    />
  )
}

/** 单条审批申请：变更摘要直接展开，操作收在行尾 */
function ApprovalRow({
  record,
  tab,
  expiresAt,
  canApprove,
  canReject,
  onOpen,
  onDecide,
}: {
  record: DeploymentRecord
  tab: ApprovalTab
  expiresAt?: string
  canApprove: boolean
  canReject: boolean
  onOpen: () => void
  onDecide: (action: 'approve' | 'reject') => void
}) {
  const pending = tab === 'pending'
  const expiry = expiryRemaining(expiresAt)
  const sla = pending ? slaWarning(record.created_at) : null
  // 应用被删除后只剩 UUID：截短展示并保留完整 ID 悬浮/复制，避免裸 UUID 铺满卡片
  const appName = record.application?.name ?? `已删除应用 ${record.application_id.slice(0, 8)}`
  const envName = record.environment?.name ?? record.environment_id
  const tone = tab === 'approved' ? 'success' : tab === 'rejected' ? 'error' : 'warning'
  const toneText = tab === 'approved' ? '已通过' : tab === 'rejected' ? '已拒绝' : '待审批'

  return (
    <div
      className="ud-approval-row"
      role="button"
      tabIndex={0}
      aria-label={`查看 ${appName} 的审批详情`}
      onClick={onOpen}
      onKeyDown={(event) => {
        if (event.key === 'Enter' || event.key === ' ') {
          event.preventDefault()
          onOpen()
        }
      }}
    >
      <div className="ud-approval-state">
        <StatusPill tone={tone}>{toneText}</StatusPill>
      </div>
      <div className="ud-approval-main">
        <div className="ud-approval-title">
          <strong>{appName}</strong>
          <span className="ud-approval-sep">·</span>
          <span>{envName}</span>
          <span className="ud-approval-sep">·</span>
          <Typography.Text code className="ud-mono">
            {record.image_tag}
          </Typography.Text>
        </div>
        <div className="ud-approval-meta">
          <span>申请人 {record.operator || '—'}</span>
          <span>{dayjs(record.created_at).format('MM-DD HH:mm')} 提交</span>
          {pending ? (
            <>
              {expiry && (
                <span
                  className={expiry.expired ? 'ud-approval-overdue' : expiry.urgent ? 'ud-approval-urgent' : undefined}
                >
                  {expiry.text}
                </span>
              )}
              {sla && (
                <Tag color={sla.breached ? 'orange' : 'gold'} style={{ marginInlineEnd: 0 }}>
                  {sla.text}
                </Tag>
              )}
            </>
          ) : (
            <span>{dayjs(record.updated_at).format('MM-DD HH:mm')} 处理</span>
          )}
        </div>
        <div className="ud-approval-change">
          变更：镜像 {record.image_tag} · 目标环境 {envName}
          {record.description?.trim() ? (
            <span className="ud-approval-desc">说明“{record.description.trim()}”</span>
          ) : (
            <span className="ud-approval-desc ud-approval-nodesc">暂无变更说明</span>
          )}
        </div>
        <div className="ud-approval-tags">
          <span className="ud-approval-tag">部署审批</span>
          {record.promoted_from_id && (
            <Tag color="blue" style={{ margin: 0 }}>
              晋升自 #{record.promoted_from_id.slice(0, 8)}
            </Tag>
          )}
          {record.image_digest && (
            <Tag style={{ margin: 0 }} title={record.image_digest}>
              Digest {record.image_digest.replace(/^sha256:/, '').slice(0, 12)}
            </Tag>
          )}
          {record.git_commit_sha && (
            <Tag style={{ margin: 0 }}>Commit {record.git_commit_sha.slice(0, 7)}</Tag>
          )}
          {record.namespace && <span className="ud-approval-tag">目标 ns {record.namespace}</span>}
          <span className="ud-approval-tag">应用 {appName}</span>
          <span className="ud-approval-tag">{pending ? '建议 4h 内响应' : TAB_LABEL[tab]}</span>
        </div>
      </div>
      {pending && (
        <div className="ud-approval-actions" onClick={(event) => event.stopPropagation()}>
          {canReject ? (
            <Button size="small" icon={<CloseOutlined />} onClick={() => onDecide('reject')}>
              拒绝
            </Button>
          ) : (
            <DisabledWithReason reason="当前账号无审批权限（approvals:reject），请联系管理员">
              <Button size="small" icon={<CloseOutlined />} disabled>
                拒绝
              </Button>
            </DisabledWithReason>
          )}
          {canApprove ? (
            <Button type="primary" size="small" icon={<CheckOutlined />} onClick={() => onDecide('approve')}>
              批准
            </Button>
          ) : (
            <DisabledWithReason reason="当前账号无审批权限（approvals:approve），请联系管理员">
              <Button type="primary" size="small" icon={<CheckOutlined />} disabled>
                批准
              </Button>
            </DisabledWithReason>
          )}
        </div>
      )}
    </div>
  )
}

function ApprovalDrawer({
  record,
  tab,
  onClose,
  onDecide,
}: {
  record: DeploymentRecord
  tab: ApprovalTab
  onClose: () => void
  onDecide: (action: 'approve' | 'reject') => void
}) {
  // 写操作按钮级权限：无 approvals:approve / approvals:reject 权限时禁用并悬浮提示
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canApprove = hasPerm(user, permissions, PERM.ApprovalsApprove)
  const canReject = hasPerm(user, permissions, PERM.ApprovalsReject)

  const { data: approval } = useQuery({
    queryKey: ['approval-detail', record.id],
    queryFn: () => getDeploymentApproval(record.id),
  })

  const isPending = record.status === 'pending_approval' && (!approval || approval.status === 'pending')
  const decidedStatus =
    approval?.status && approval.status !== 'pending'
      ? approval.status
      : tab === 'approved' || record.status === 'approved'
        ? 'approved'
        : 'rejected'
  const decidedPill =
    decidedStatus === 'approved'
      ? { tone: 'success' as const, label: '已通过' }
      : decidedStatus === 'expired'
        ? { tone: 'warning' as const, label: '已过期' }
        : { tone: 'error' as const, label: '已拒绝' }

  return (
    <Drawer
      title={
        <Space>
          <AuditOutlined />
          <span>部署审批 · {record.application?.name ?? record.application_id}</span>
          <Tag color="purple">{record.image_tag}</Tag>
        </Space>
      }
      open
      onClose={onClose}
      width={520}
      destroyOnHidden
      footer={
        <Space style={{ float: 'right' }}>
          <Button onClick={onClose}>关闭</Button>
          {isPending ? (
            <>
              {canApprove ? (
                <Button type="primary" icon={<CheckOutlined />} onClick={() => onDecide('approve')}>
                  批准
                </Button>
              ) : (
                <DisabledWithReason reason="当前账号无审批权限（approvals:approve），请联系管理员">
                  <Button type="primary" icon={<CheckOutlined />} disabled>
                    批准
                  </Button>
                </DisabledWithReason>
              )}
              {canReject ? (
                <Button danger icon={<CloseOutlined />} onClick={() => onDecide('reject')}>
                  拒绝
                </Button>
              ) : (
                <DisabledWithReason reason="当前账号无审批权限（approvals:reject），请联系管理员">
                  <Button danger icon={<CloseOutlined />} disabled>
                    拒绝
                  </Button>
                </DisabledWithReason>
              )}
            </>
          ) : (
            <StatusPill tone={decidedPill.tone}>{decidedPill.label}</StatusPill>
          )}
        </Space>
      }
    >
      <Descriptions bordered size="small" column={1}>
        <Descriptions.Item label="应用">
          {record.application?.name ?? `已删除应用 ${record.application_id.slice(0, 8)}`}
        </Descriptions.Item>
        <Descriptions.Item label="环境">{record.environment?.name ?? record.environment_id}</Descriptions.Item>
        <Descriptions.Item label="镜像 Tag">
          <Typography.Text code>{record.image_tag}</Typography.Text>
        </Descriptions.Item>
        <Descriptions.Item label="发起人">{record.operator}</Descriptions.Item>
        <Descriptions.Item label="发起时间">
          <RelativeTime value={record.created_at} />
        </Descriptions.Item>
        <Descriptions.Item label="申请说明">{record.description || '-'}</Descriptions.Item>
        {approval && (
          <>
            <Descriptions.Item label="审批人">
              <Space wrap>
                {approval.approvers.map((name) => (
                  <Tag key={name} color="purple">
                    {name}
                  </Tag>
                ))}
              </Space>
            </Descriptions.Item>
            {approval.status === 'pending' ? (
              <Descriptions.Item label="剩余时间">
                <ApprovalCountdown expiresAt={approval.expires_at} />
              </Descriptions.Item>
            ) : (
              <Descriptions.Item label="处理时间">
                {dayjs(record.updated_at).format('YYYY-MM-DD HH:mm')}
              </Descriptions.Item>
            )}
          </>
        )}
      </Descriptions>

      {/* R22 多级审批链步骤进度：无链时 steps 为空不渲染 */}
      {approval?.steps && approval.steps.length > 0 && (
        <div style={{ marginTop: 16 }}>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            审批链进度（第 {approval.current_step ?? '-'} / {approval.steps.length} 步）
          </Typography.Text>
          <Steps
            direction="vertical"
            size="small"
            style={{ marginTop: 8 }}
            items={approval.steps.map((step) => {
              const members = [...step.approver_user_ids, ...step.approver_roles]
              const modeText = step.mode === 'all' ? '需全员通过' : '一人通过即可'
              let status: 'wait' | 'process' | 'finish' | 'error' = 'wait'
              let description = `${modeText} · ${members.join('、')}`
              if (step.status === 'approved') {
                status = 'finish'
                description += ` · 由 ${step.decided_by ?? ''} 通过`
              } else if (step.status === 'rejected') {
                status = 'error'
                description += ` · 由 ${step.decided_by ?? ''} 拒绝${step.comment ? `（${step.comment}）` : ''}`
              } else if (step.status === 'expired') {
                status = 'error'
                description += ' · 已超时'
              } else if (step.status === 'skipped') {
                description += ' · 已跳过'
              } else if (approval.status === 'pending' && approval.current_step === step.step_order) {
                status = 'process'
              }
              return { title: `第 ${step.step_order} 步`, description, status }
            })}
          />
        </div>
      )}
    </Drawer>
  )
}

/** 单条 DAG 流水线审批节点申请行（S4 统一审批中心） */
function PipelineApprovalRow({
  item,
  tab,
  canApprove,
  canReject,
  currentUsername,
  onOpen,
  onOpenRun,
  onDecide,
}: {
  item: PipelineApprovalItem
  tab: ApprovalTab
  canApprove: boolean
  canReject: boolean
  currentUsername?: string
  onOpen: () => void
  onOpenRun: () => void
  onDecide: (action: 'approve' | 'reject') => void
}) {
  const pending = tab === 'pending'
  const isSelfInitiated = !!currentUsername && !!item.triggered_by && item.triggered_by === currentUsername
  const appName = item.application_name || `应用 ${item.application_id.slice(0, 8)}`
  const tone = tab === 'approved' ? 'success' : tab === 'rejected' ? 'error' : 'warning'
  const toneText = tab === 'approved' ? '已通过' : tab === 'rejected' ? '已拒绝' : '待审批'
  const expiry = expiryRemaining(item.expires_at)
  const sla = pending ? slaWarning(item.created_at) : null

  return (
    <div
      className="ud-approval-row"
      role="button"
      tabIndex={0}
      aria-label={`查看流水线 ${appName} · ${item.node_name} 的审批详情`}
      onClick={onOpen}
      onKeyDown={(event) => {
        if (event.key === 'Enter' || event.key === ' ') {
          event.preventDefault()
          onOpen()
        }
      }}
    >
      <div className="ud-approval-state">
        <StatusPill tone={tone}>{toneText}</StatusPill>
      </div>
      <div className="ud-approval-main">
        <div className="ud-approval-title">
          <Tag color="cyan" icon={<PartitionOutlined />} style={{ marginRight: 2 }}>
            流水线审批
          </Tag>
          <strong>{appName}</strong>
          <span className="ud-approval-sep">·</span>
          <Typography.Text code className="ud-mono">
            {item.node_name}
          </Typography.Text>
        </div>
        <div className="ud-approval-meta">
          <span>触发人 {item.triggered_by || '—'}</span>
          <span>{dayjs(item.created_at).format('MM-DD HH:mm')} 提交</span>
          {pending ? (
            <>
              {expiry && (
                <span className={expiry.expired ? 'ud-approval-overdue' : expiry.urgent ? 'ud-approval-urgent' : undefined}>
                  {expiry.text}
                </span>
              )}
              {sla && (
                <Tag color={sla.breached ? 'orange' : 'gold'} style={{ marginInlineEnd: 0 }}>
                  {sla.text}
                </Tag>
              )}
            </>
          ) : (
            <span>{dayjs(item.updated_at).format('MM-DD HH:mm')} 处理</span>
          )}
        </div>
        <div className="ud-approval-change">
          审批人：{item.approvers.length > 0 ? item.approvers.join('、') : '—'}
          {item.comment?.trim() ? (
            <span className="ud-approval-desc">意见“{item.comment.trim()}”</span>
          ) : null}
        </div>
        <div className="ud-approval-tags">
          <span className="ud-approval-tag">DAG 节点审批</span>
          <span className="ud-approval-tag">应用 {appName}</span>
          <span className="ud-approval-tag">节点 {item.node_name}</span>
        </div>
      </div>
      <div className="ud-approval-actions" onClick={(event) => event.stopPropagation()}>
        <Button size="small" icon={<PartitionOutlined />} onClick={onOpenRun}>
          查看运行
        </Button>
        {pending && (
          <>
            {canReject ? (
              <Button size="small" icon={<CloseOutlined />} onClick={() => onDecide('reject')}>
                拒绝
              </Button>
            ) : (
              <DisabledWithReason reason="当前账号无审批权限（approvals:reject），请联系管理员">
                <Button size="small" icon={<CloseOutlined />} disabled>
                  拒绝
                </Button>
              </DisabledWithReason>
            )}
            {canApprove && !isSelfInitiated ? (
              <Button type="primary" size="small" icon={<CheckOutlined />} onClick={() => onDecide('approve')}>
                批准
              </Button>
            ) : (
              <DisabledWithReason
                reason={
                  isSelfInitiated
                    ? '不允许审批自己发起的流水线运行（职责分离）'
                    : '当前账号无审批权限（approvals:approve），请联系管理员'
                }
              >
                <Button type="primary" size="small" icon={<CheckOutlined />} disabled>
                  批准
                </Button>
              </DisabledWithReason>
            )}
          </>
        )}
      </div>
    </div>
  )
}

/** DAG 流水线审批详情抽屉 */
function PipelineApprovalDrawer({
  item,
  onClose,
  onOpenRun,
  onDecide,
}: {
  item: PipelineApprovalItem
  onClose: () => void
  onOpenRun: () => void
  onDecide: (action: 'approve' | 'reject') => void
}) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canApprove = hasPerm(user, permissions, PERM.ApprovalsApprove)
  const canReject = hasPerm(user, permissions, PERM.ApprovalsReject)
  const isSelfInitiated = !!user?.username && !!item.triggered_by && item.triggered_by === user.username
  const isPending = item.status === 'pending'
  const decidedPill =
    item.status === 'approved'
      ? { tone: 'success' as const, label: '已通过' }
      : item.status === 'expired'
        ? { tone: 'warning' as const, label: '已过期' }
        : { tone: 'error' as const, label: '已拒绝' }

  return (
    <Drawer
      title={
        <Space>
          <PartitionOutlined />
          <span>流水线审批 · {item.application_name || item.application_id}</span>
          <Tag color="cyan">{item.node_name}</Tag>
        </Space>
      }
      open
      onClose={onClose}
      width={520}
      destroyOnHidden
      footer={
        <Space style={{ float: 'right' }}>
          <Button icon={<PartitionOutlined />} onClick={onOpenRun}>
            查看 DAG 运行
          </Button>
          <Button onClick={onClose}>关闭</Button>
          {isPending ? (
            <>
              {canApprove && !isSelfInitiated ? (
                <Button type="primary" icon={<CheckOutlined />} onClick={() => onDecide('approve')}>
                  批准
                </Button>
              ) : (
                <DisabledWithReason
                  reason={
                    isSelfInitiated
                      ? '不允许审批自己发起的流水线运行（职责分离）'
                      : '当前账号无审批权限（approvals:approve），请联系管理员'
                  }
                >
                  <Button type="primary" icon={<CheckOutlined />} disabled>
                    批准
                  </Button>
                </DisabledWithReason>
              )}
              {canReject ? (
                <Button danger icon={<CloseOutlined />} onClick={() => onDecide('reject')}>
                  拒绝
                </Button>
              ) : (
                <DisabledWithReason reason="当前账号无审批权限（approvals:reject），请联系管理员">
                  <Button danger icon={<CloseOutlined />} disabled>
                    拒绝
                  </Button>
                </DisabledWithReason>
              )}
            </>
          ) : (
            <StatusPill tone={decidedPill.tone}>{decidedPill.label}</StatusPill>
          )}
        </Space>
      }
    >
      <Descriptions bordered size="small" column={1}>
        <Descriptions.Item label="应用">
          {item.application_name || `已删除应用 ${item.application_id.slice(0, 8)}`}
        </Descriptions.Item>
        <Descriptions.Item label="审批节点">
          <Typography.Text code>{item.node_name}</Typography.Text>
        </Descriptions.Item>
        <Descriptions.Item label="触发人">{item.triggered_by || '—'}</Descriptions.Item>
        <Descriptions.Item label="发起时间">
          <RelativeTime value={item.created_at} />
        </Descriptions.Item>
        <Descriptions.Item label="审批人">
          <Space wrap>
            {item.approvers.map((name) => (
              <Tag key={name} color="cyan">
                {name}
              </Tag>
            ))}
          </Space>
        </Descriptions.Item>
        {isPending ? (
          <Descriptions.Item label="剩余时间">
            <ApprovalCountdown expiresAt={item.expires_at} />
          </Descriptions.Item>
        ) : (
          <Descriptions.Item label="处理时间">
            {dayjs(item.updated_at).format('YYYY-MM-DD HH:mm')}
          </Descriptions.Item>
        )}
        {item.approved_by && <Descriptions.Item label="批准人">{item.approved_by}</Descriptions.Item>}
        {item.rejected_by && <Descriptions.Item label="拒绝人">{item.rejected_by}</Descriptions.Item>}
        {item.comment && <Descriptions.Item label="审批意见">{item.comment}</Descriptions.Item>}
      </Descriptions>
    </Drawer>
  )
}

type DecisionTarget =
  | { kind: 'deployment'; record: DeploymentRecord; action: 'approve' | 'reject' }
  | { kind: 'pipeline'; item: PipelineApprovalItem; action: 'approve' | 'reject' }

/** 批准/拒绝意见弹窗：批准意见可选，拒绝原因必填（统一支持部署审批与 DAG 流水线审批） */
function DecisionModal({
  target,
  onClose,
  onSuccess,
}: {
  target: DecisionTarget
  onClose: () => void
  onSuccess: () => void
}) {
  const queryClient = useQueryClient()
  const [form] = Form.useForm<{ comment: string }>()
  const approve = target.action === 'approve'

  const mutation = useMutation<unknown, Error, string>({
    mutationFn: async (comment: string) => {
      if (target.kind === 'pipeline') {
        const { item } = target
        return approve
          ? approveNodeApproval(item.run_id, item.node_run_id, item.attempt, comment.trim() || undefined)
          : rejectNodeApproval(item.run_id, item.node_run_id, item.attempt, comment.trim())
      }
      const { record } = target
      return approve
        ? approveDeployment(record.id, comment.trim() || undefined)
        : rejectDeployment(record.id, comment.trim())
    },
    onSuccess: async () => {
      message.success(
        target.kind === 'pipeline'
          ? approve
            ? '已批准，流水线继续执行下游节点'
            : '已拒绝该流水线审批节点'
          : approve
            ? '已批准，部署开始执行'
            : '已拒绝该部署申请',
      )
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['approvals'] }),
        queryClient.invalidateQueries({ queryKey: ['pipeline-approvals'] }),
        queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] }),
        target.kind === 'deployment'
          ? queryClient.invalidateQueries({ queryKey: ['approval-detail', target.record.id] })
          : queryClient.invalidateQueries({ queryKey: ['pipeline-run-nodes', target.item.run_id] }),
      ])
      onSuccess()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <Modal
      title={
        target.kind === 'pipeline'
          ? approve
            ? '批准流水线节点'
            : '拒绝流水线节点'
          : approve
            ? '批准部署申请'
            : '拒绝部署申请'
      }
      open
      onCancel={onClose}
      onOk={() => form.submit()}
      confirmLoading={mutation.isPending}
      okText={approve ? '确认批准' : '确认拒绝'}
      okButtonProps={approve ? undefined : { danger: true }}
      cancelText="取消"
      destroyOnHidden
    >
      <Form
        form={form}
        layout="vertical"
        onFinish={(values) => mutation.mutate(values.comment ?? '')}
      >
        <Form.Item
          name="comment"
          label={approve ? '审批意见（可选）' : '拒绝原因'}
          rules={approve ? undefined : [{ required: true, whitespace: true, message: '拒绝原因不能为空' }]}
        >
          <Input.TextArea
            rows={3}
            maxLength={200}
            showCount
            placeholder={approve ? '如：已验证构建产物与变更范围' : '如：镜像版本或变更窗口不符合要求'}
          />
        </Form.Item>
      </Form>
    </Modal>
  )
}

type UnifiedApproval =
  | { kind: 'deployment'; key: string; createdAt: string; updatedAt: string; record: DeploymentRecord }
  | { kind: 'pipeline'; key: string; createdAt: string; updatedAt: string; item: PipelineApprovalItem }

export default function PendingApprovalsPage() {
  const navigate = useNavigate()
  const [tab, setTab] = useState<ApprovalTab>('pending')
  const [detail, setDetail] = useState<
    | { kind: 'deployment'; record: DeploymentRecord }
    | { kind: 'pipeline'; item: PipelineApprovalItem }
    | null
  >(null)
  const [decision, setDecision] = useState<DecisionTarget | null>(null)

  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canApprove = hasPerm(user, permissions, PERM.ApprovalsApprove)
  const canReject = hasPerm(user, permissions, PERM.ApprovalsReject)
  const canDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)

  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['approvals', tab],
    queryFn: () => listDeployments({ ...TAB_QUERY[tab], page: 1, page_size: 50 }),
    refetchInterval: tab === 'pending' ? 60000 : false, // 60s 兜底：常态由 SSE 推送驱动（useSSEInvalidation）
  })

  const pipelineQuery = useQuery({
    queryKey: ['pipeline-approvals', tab],
    queryFn: () => listPipelineApprovals({ status: tab, page: 1, page_size: 50 }),
    refetchInterval: tab === 'pending' ? 60000 : false,
    retry: false,
  })

  // 待审批部署单拉取审批详情（与抽屉共用 ['approval-detail', id] 缓存），以真实 approval.expires_at 驱动列表倒计时
  const pendingDeployIds = useMemo(
    () => (tab === 'pending' ? (data?.items ?? []).map((r) => r.id) : []),
    [tab, data?.items],
  )
  const approvalDetailQueries = useQueries({
    queries: pendingDeployIds.map((deployId) => ({
      queryKey: ['approval-detail', deployId],
      queryFn: () => getDeploymentApproval(deployId),
      retry: false,
      staleTime: 30_000,
    })),
  })
  const expiresAtByDeploymentId = useMemo(() => {
    const map = new Map<string, string>()
    pendingDeployIds.forEach((deployId, index) => {
      const expiresAt = approvalDetailQueries[index]?.data?.expires_at
      if (expiresAt) map.set(deployId, expiresAt)
    })
    return map
  }, [pendingDeployIds, approvalDetailQueries])

  const items = useMemo<UnifiedApproval[]>(() => {
    const merged: UnifiedApproval[] = [
      ...(data?.items ?? []).map((record) => ({
        kind: 'deployment' as const,
        key: `deploy:${record.id}`,
        createdAt: record.created_at,
        updatedAt: record.updated_at,
        record,
      })),
      ...(pipelineQuery.data?.items ?? []).map((item) => ({
        kind: 'pipeline' as const,
        key: `pipeline:${item.id}`,
        createdAt: item.created_at,
        updatedAt: item.updated_at,
        item,
      })),
    ]
    return tab === 'pending'
      ? merged.sort((a, b) => dayjs(a.createdAt).valueOf() - dayjs(b.createdAt).valueOf())
      : merged.sort((a, b) => dayjs(b.updatedAt).valueOf() - dayjs(a.updatedAt).valueOf())
  }, [data, pipelineQuery.data, tab])

  const loadingAny = isFetching || pipelineQuery.isFetching
  const refetchAll = () => {
    void refetch()
    void pipelineQuery.refetch()
  }

  const subtitle = useMemo(() => {
    if (tab !== 'pending') return `${items.length} 条${TAB_LABEL[tab]}的审批记录`
    if (items.length === 0) return '统一处理部署发布审批与 DAG 流水线人工审批，批准后自动继续执行'
    const first = items[0]
    const firstExpiresAt =
      first.kind === 'pipeline'
        ? first.item.expires_at
        : expiresAtByDeploymentId.get(first.record.id)
    const exp = expiryRemaining(firstExpiresAt)
    return exp
      ? `${items.length} 条待处理 · 最早一条${exp.text}`
      : `${items.length} 条待处理 · 最早提交于 ${dayjs(first.createdAt).format('MM-DD HH:mm')}`
  }, [items, tab, expiresAtByDeploymentId])

  return (
    <div>
      <PageHeader
        title="待审批"
        subtitle={subtitle}
        extra={
          <Space wrap>
            <StatusPill tone="warning">SLA 4 小时</StatusPill>
            <Button icon={<ReloadOutlined />} onClick={refetchAll} loading={loadingAny}>
              刷新
            </Button>
          </Space>
        }
      />
      <GlassCard
        title={
          <Space>
            <AuditOutlined />
            <span>审批中心（部署与流水线）</span>
          </Space>
        }
      >
        <Tabs
          activeKey={tab}
          onChange={(key) => {
            setDetail(null)
            setTab(key as ApprovalTab)
          }}
          items={(['pending', 'approved', 'rejected'] as ApprovalTab[]).map((key) => ({
            key,
            label: key === 'pending' && items.length > 0 && tab === key
              ? `${TAB_LABEL[key]} · ${items.length}`
              : TAB_LABEL[key],
          }))}
        />
        {isError && items.length === 0 ? (
          <Alert
            type="error"
            showIcon
            message="审批列表加载失败"
            description={extractErrorMessage(error)}
            action={
              <Button size="small" onClick={refetchAll}>
                重试
              </Button>
            }
          />
        ) : (
          <>
            {isError && (
              <Alert
                type="error"
                showIcon
                style={{ marginBottom: 12 }}
                message="部署审批列表加载失败，当前仅展示流水线审批"
                description={extractErrorMessage(error)}
                action={
                  <Button size="small" onClick={() => void refetch()}>
                    重试
                  </Button>
                }
              />
            )}
            {pipelineQuery.isError && (
              <Alert
                type="warning"
                showIcon
                style={{ marginBottom: 12 }}
                message="流水线审批列表加载失败，当前仅展示部署审批"
                action={
                  <Button size="small" onClick={() => void pipelineQuery.refetch()}>
                    重试
                  </Button>
                }
              />
            )}
            {items.length === 0 && !loadingAny ? (
              tab === 'pending' ? (
                <EmptyState
                  description={
                    canDeploy
                      ? '当前没有待审批的部署或流水线申请，去「部署控制台」发起一个？'
                      : '当前没有待审批的部署或流水线申请'
                  }
                  action={
                    canDeploy
                      ? { label: '前往部署控制台', onClick: () => navigate('/deployments') }
                      : undefined
                  }
                  kind="approval"
                />
              ) : (
                <EmptyState description={`暂无${TAB_LABEL[tab]}的审批记录`} kind="approval" />
              )
            ) : (
              <div className="ud-approval-list" aria-busy={loadingAny}>
                {items.map((entry) =>
                  entry.kind === 'deployment' ? (
                    <ApprovalRow
                      key={entry.key}
                      record={entry.record}
                      tab={tab}
                      expiresAt={expiresAtByDeploymentId.get(entry.record.id)}
                      canApprove={canApprove}
                      canReject={canReject}
                      onOpen={() => setDetail({ kind: 'deployment', record: entry.record })}
                      onDecide={(action) => setDecision({ kind: 'deployment', record: entry.record, action })}
                    />
                  ) : (
                    <PipelineApprovalRow
                      key={entry.key}
                      item={entry.item}
                      tab={tab}
                      canApprove={canApprove}
                      canReject={canReject}
                      currentUsername={user?.username}
                      onOpen={() => setDetail({ kind: 'pipeline', item: entry.item })}
                      onOpenRun={() => navigate(`/pipelines/dag-runs/${entry.item.run_id}`)}
                      onDecide={(action) => setDecision({ kind: 'pipeline', item: entry.item, action })}
                    />
                  ),
                )}
              </div>
            )}
          </>
        )}
      </GlassCard>
      {detail?.kind === 'deployment' && (
        <ApprovalDrawer
          record={detail.record}
          tab={tab}
          onClose={() => setDetail(null)}
          onDecide={(action) => setDecision({ kind: 'deployment', record: detail.record, action })}
        />
      )}
      {detail?.kind === 'pipeline' && (
        <PipelineApprovalDrawer
          item={detail.item}
          onClose={() => setDetail(null)}
          onOpenRun={() => navigate(`/pipelines/dag-runs/${detail.item.run_id}`)}
          onDecide={(action) => setDecision({ kind: 'pipeline', item: detail.item, action })}
        />
      )}
      {decision && (
        <DecisionModal
          key={`${decision.kind}-${decision.kind === 'deployment' ? decision.record.id : decision.item.id}-${decision.action}`}
          target={decision}
          onClose={() => setDecision(null)}
          onSuccess={() => {
            setDecision(null)
            setDetail(null)
          }}
        />
      )}
    </div>
  )
}
