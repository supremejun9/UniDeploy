import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AuditOutlined,
  CheckOutlined,
  CloseOutlined,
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

/** SLA：审批需在发起后 4 小时内处理，列表按剩余时间升序排 */
function approvalRemaining(createdAt: string): { text: string; urgent: boolean; expired: boolean } {
  const ms = dayjs(createdAt).add(4, 'hour').diff(dayjs())
  if (ms <= 0) return { text: '已超时', urgent: true, expired: true }
  const hours = Math.floor(ms / 3600000)
  const minutes = Math.floor((ms % 3600000) / 60000)
  return { text: `剩 ${hours}h ${minutes}m`, urgent: ms < 3600000, expired: false }
}

function ApprovalCountdown({ expiresAt }: { expiresAt: string }) {
  const ms = dayjs(expiresAt).diff(dayjs())
  if (ms <= 0) return <Typography.Text type="danger">已超时</Typography.Text>
  return (
    <Statistic.Timer
      type="countdown"
      value={dayjs(expiresAt).valueOf()}
      format="HH:mm:ss"
      suffix="内需处理"
      valueStyle={{ fontSize: 14, color: ms < URGENT_THRESHOLD_MS ? ui.errorText : undefined }}
    />
  )
}

/** 单条审批申请：变更摘要直接展开，操作收在行尾 */
function ApprovalRow({
  record,
  tab,
  canApprove,
  canReject,
  onOpen,
  onDecide,
}: {
  record: DeploymentRecord
  tab: ApprovalTab
  canApprove: boolean
  canReject: boolean
  onOpen: () => void
  onDecide: (action: 'approve' | 'reject') => void
}) {
  const pending = tab === 'pending'
  const remaining = approvalRemaining(record.created_at)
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
            <span
              className={remaining.expired ? 'ud-approval-overdue' : remaining.urgent ? 'ud-approval-urgent' : undefined}
            >
              {remaining.text}
            </span>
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
          {record.namespace && <span className="ud-approval-tag">目标 ns {record.namespace}</span>}
          <span className="ud-approval-tag">应用 {appName}</span>
          <span className="ud-approval-tag">{pending ? 'SLA 4 小时' : TAB_LABEL[tab]}</span>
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

/** 批准/拒绝意见弹窗：批准意见可选，拒绝原因必填 */
function DecisionModal({
  record,
  action,
  onClose,
}: {
  record: DeploymentRecord
  action: 'approve' | 'reject'
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const [form] = Form.useForm<{ comment: string }>()
  const approve = action === 'approve'

  const mutation = useMutation({
    mutationFn: (comment: string) =>
      approve ? approveDeployment(record.id, comment.trim() || undefined) : rejectDeployment(record.id, comment.trim()),
    onSuccess: async () => {
      message.success(approve ? '已批准，部署开始执行' : '已拒绝该部署申请')
      await queryClient.invalidateQueries({ queryKey: ['approvals'] })
      await queryClient.invalidateQueries({ queryKey: ['approval-detail', record.id] })
      onClose()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  return (
    <Modal
      title={approve ? '批准部署申请' : '拒绝部署申请'}
      open
      onCancel={onClose}
      onOk={async () => {
        const values = await form.validateFields()
        mutation.mutate(values.comment ?? '')
      }}
      confirmLoading={mutation.isPending}
      okText={approve ? '确认批准' : '确认拒绝'}
      okButtonProps={approve ? undefined : { danger: true }}
      cancelText="取消"
      destroyOnHidden
    >
      <Form form={form} layout="vertical">
        <Form.Item
          name="comment"
          label={approve ? '审批意见（可选）' : '拒绝原因'}
          rules={approve ? undefined : [{ required: true, message: '拒绝原因不能为空' }]}
        >
          <Input.TextArea
            rows={3}
            maxLength={200}
            showCount
            placeholder={approve ? '如：已验证镜像与回滚预案' : '如：镜像版本不正确，请重新构建'}
          />
        </Form.Item>
      </Form>
    </Modal>
  )
}

export default function PendingApprovalsPage() {
  const navigate = useNavigate()
  const [tab, setTab] = useState<ApprovalTab>('pending')
  const [detail, setDetail] = useState<DeploymentRecord | null>(null)
  const [decision, setDecision] = useState<{ record: DeploymentRecord; action: 'approve' | 'reject' } | null>(null)

  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canApprove = hasPerm(user, permissions, PERM.ApprovalsApprove)
  const canReject = hasPerm(user, permissions, PERM.ApprovalsReject)

  const { data, isFetching, isError, error, refetch } = useQuery({
    queryKey: ['approvals', tab],
    queryFn: () => listDeployments({ ...TAB_QUERY[tab], page: 1, page_size: 50 }),
    refetchInterval: tab === 'pending' ? 60000 : false, // 60s 兜底：常态由 SSE 推送驱动（useSSEInvalidation）
  })

  const items = useMemo(() => {
    const list = [...(data?.items ?? [])]
    return tab === 'pending'
      ? list.sort((a, b) => dayjs(a.created_at).valueOf() - dayjs(b.created_at).valueOf())
      : list.sort((a, b) => dayjs(b.updated_at).valueOf() - dayjs(a.updated_at).valueOf())
  }, [data, tab])

  const subtitle = useMemo(() => {
    if (tab !== 'pending') return `${items.length} 条${TAB_LABEL[tab]}的审批记录`
    if (items.length === 0) return '需要审批人放行的部署申请，批准后自动执行'
    return `${items.length} 条待处理 · 最早一条${approvalRemaining(items[0].created_at).text}`
  }, [items, tab])

  const openDecision = (record: DeploymentRecord, action: 'approve' | 'reject') => {
    setDecision({ record, action })
  }

  return (
    <div>
      <PageHeader
        title="待审批"
        subtitle={subtitle}
        extra={
          <Space wrap>
            <StatusPill tone="warning">SLA 4 小时</StatusPill>
            <Button icon={<ReloadOutlined />} onClick={() => refetch()} loading={isFetching}>
              刷新
            </Button>
          </Space>
        }
      />
      <GlassCard
        title={
          <Space>
            <AuditOutlined />
            <span>部署审批</span>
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
        {isError ? (
          <Alert
            type="error"
            showIcon
            message="审批列表加载失败"
            description={extractErrorMessage(error)}
            action={
              <Button size="small" onClick={() => void refetch()}>
                重试
              </Button>
            }
          />
        ) : items.length === 0 && !isFetching ? (
          tab === 'pending' ? (
            <EmptyState
              description="当前没有待审批的申请，去【部署控制台】发起一个？"
              action={{ label: '前往部署控制台', onClick: () => navigate('/deployments') }}
              kind="approval"
            />
          ) : (
            <EmptyState description={`暂无${TAB_LABEL[tab]}的审批记录`} kind="approval" />
          )
        ) : (
          <div className="ud-approval-list" aria-busy={isFetching}>
            {items.map((record) => (
              <ApprovalRow
                key={record.id}
                record={record}
                tab={tab}
                canApprove={canApprove}
                canReject={canReject}
                onOpen={() => setDetail(record)}
                onDecide={(action) => openDecision(record, action)}
              />
            ))}
          </div>
        )}
      </GlassCard>
      {detail && (
        <ApprovalDrawer
          record={detail}
          tab={tab}
          onClose={() => setDetail(null)}
          onDecide={(action) => openDecision(detail, action)}
        />
      )}
      {decision && (
        <DecisionModal
          key={`${decision.record.id}-${decision.action}`}
          record={decision.record}
          action={decision.action}
          onClose={() => {
            setDecision(null)
            setDetail(null)
          }}
        />
      )}
    </div>
  )
}
