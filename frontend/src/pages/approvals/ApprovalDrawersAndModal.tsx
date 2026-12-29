import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AuditOutlined, CheckOutlined, CloseOutlined, PartitionOutlined } from '@ant-design/icons'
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
  Tag,
  Typography,
  message,
} from 'antd'
import dayjs from 'dayjs'
import {
  approveDeployment,
  getDeploymentApproval,
  rejectDeployment,
} from '../../api/deployments'
import { approveNodeApproval, rejectNodeApproval } from '../../api/pipelines'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import DisabledWithReason from '../../components/DisabledWithReason'
import DiffView from '../../components/takeover/DiffView'
import RelativeTime from '../../components/ui/RelativeTime'
import StatusPill from '../../components/ui/StatusPill'
import { ui } from '../../theme/tokens'
import type { DeploymentRecord } from '../../types/deployment'
import type { PipelineApprovalItem } from '../../types/pipeline'
import {
  URGENT_THRESHOLD_MS,
  formatApprovalAppName,
  resolveDeploymentChangeTypeMeta,
  type ApprovalTab,
  type DecisionTarget,
} from './approvalHelpers'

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

export function ApprovalDrawer({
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
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canApprove = hasPerm(user, permissions, PERM.ApprovalsApprove)
  const canReject = hasPerm(user, permissions, PERM.ApprovalsReject)
  const isSelfInitiated = !!user?.username && !!record.operator && record.operator === user.username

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

  const appName = formatApprovalAppName(record.application?.name, record.application_id)
  const changeMeta = resolveDeploymentChangeTypeMeta(record)
  const hasRenderedDiff = Boolean(record.rendered_diff?.trim())

  return (
    <Drawer
      title={
        <Space wrap>
          <AuditOutlined />
          <span>部署审批 · {appName}</span>
          <Tag color={changeMeta.color}>{changeMeta.label}</Tag>
          <Tag color="purple">{record.image_tag}</Tag>
        </Space>
      }
      open
      onClose={onClose}
      width={hasRenderedDiff ? 'min(780px, 95vw)' : 'min(540px, 94vw)'}
      destroyOnHidden
      footer={
        <div className="ud-approval-drawer-footer">
          <Button onClick={onClose}>关闭</Button>
          {isPending ? (
            <>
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
              {canApprove && !isSelfInitiated ? (
                <Button type="primary" icon={<CheckOutlined />} onClick={() => onDecide('approve')}>
                  批准
                </Button>
              ) : (
                <DisabledWithReason
                  reason={
                    isSelfInitiated
                      ? '不允许审批自己发起的部署（职责分离）'
                      : '当前账号无审批权限（approvals:approve），请联系管理员'
                  }
                >
                  <Button type="primary" icon={<CheckOutlined />} disabled>
                    批准
                  </Button>
                </DisabledWithReason>
              )}
            </>
          ) : (
            <StatusPill tone={decidedPill.tone}>{decidedPill.label}</StatusPill>
          )}
        </div>
      }
    >
      {isPending && isSelfInitiated && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message="职责分离（SoD）限制：该部署申请由当前账号发起，不能自批自发，请由其他审批人批准。"
        />
      )}
      <Descriptions bordered size="small" column={1}>
        <Descriptions.Item label="应用">{appName}</Descriptions.Item>
        <Descriptions.Item label="环境">
          {record.environment?.name ?? `环境 ${record.environment_id.slice(0, 8)}`}
        </Descriptions.Item>
        <Descriptions.Item label="变更类型">
          <Tag color={changeMeta.color} style={{ marginInlineEnd: 0 }}>
            {changeMeta.label}
          </Tag>
        </Descriptions.Item>
        <Descriptions.Item label="镜像 Tag">
          <Typography.Text code>{record.image_tag}</Typography.Text>
        </Descriptions.Item>
        {record.base_commit_sha && (
          <Descriptions.Item label="基线 Commit">
            <Typography.Text code>{record.base_commit_sha.slice(0, 8)}</Typography.Text>
          </Descriptions.Item>
        )}
        {record.pending_files && record.pending_files.length > 0 && (
          <Descriptions.Item label="待变更清单">
            <Space size={[4, 4]} wrap>
              {record.pending_files.map((f) => (
                <Tag key={f.path} color={f.delete ? 'red' : 'geekblue'}>
                  {f.path}
                  {f.delete ? '（删除）' : ''}
                </Tag>
              ))}
            </Space>
          </Descriptions.Item>
        )}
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
            {approval.approved_by && <Descriptions.Item label="批准人">{approval.approved_by}</Descriptions.Item>}
            {approval.rejected_by && <Descriptions.Item label="拒绝人">{approval.rejected_by}</Descriptions.Item>}
            {approval.comment && <Descriptions.Item label="审批意见">{approval.comment}</Descriptions.Item>}
          </>
        )}
      </Descriptions>

      {hasRenderedDiff && (
        <div style={{ marginTop: 16 }} data-testid="approval-rendered-diff">
          <Typography.Text strong style={{ display: 'block', marginBottom: 6, fontSize: 13 }}>
            最终渲染态 K8s YAML 变更预览（krusty Unified Diff）
          </Typography.Text>
          <DiffView diff={record.rendered_diff!} details={[]} />
        </div>
      )}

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

export function PipelineApprovalDrawer({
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

  const appName = formatApprovalAppName(item.application_name, item.application_id)

  return (
    <Drawer
      title={
        <Space wrap>
          <PartitionOutlined />
          <span>流水线审批 · {appName}</span>
          <Tag color="cyan">{item.node_name}</Tag>
        </Space>
      }
      open
      onClose={onClose}
      width="min(540px, 94vw)"
      destroyOnHidden
      footer={
        <div className="ud-approval-drawer-footer">
          <Button icon={<PartitionOutlined />} onClick={onOpenRun}>
            查看 DAG 运行
          </Button>
          <Button onClick={onClose}>关闭</Button>
          {isPending ? (
            <>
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
            </>
          ) : (
            <StatusPill tone={decidedPill.tone}>{decidedPill.label}</StatusPill>
          )}
        </div>
      }
    >
      {isPending && isSelfInitiated && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message="职责分离（SoD）限制：该流水线运行由当前账号触发，请由其他审批人批准。"
        />
      )}
      <Descriptions bordered size="small" column={1}>
        <Descriptions.Item label="应用">{appName}</Descriptions.Item>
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

export function DecisionModal({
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
        queryClient.invalidateQueries({ queryKey: ['deployments'] }),
        queryClient.invalidateQueries({ queryKey: ['pending-approvals-list'] }),
        queryClient.invalidateQueries({ queryKey: ['pending-pipeline-approvals-list'] }),
        queryClient.invalidateQueries({ queryKey: ['pipeline-node-approval'] }),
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
