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
  Button,
  Descriptions,
  Drawer,
  Form,
  Input,
  Modal,
  Space,
  Statistic,
  Steps,
  Table,
  Tag,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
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

function ApprovalDrawer({
  record,
  onClose,
}: {
  record: DeploymentRecord
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const [rejectOpen, setRejectOpen] = useState(false)
  const [form] = Form.useForm<{ comment: string }>()

  // 写操作按钮级权限：无 approvals:approve / approvals:reject 权限时禁用并悬浮提示
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canApprove = hasPerm(user, permissions, PERM.ApprovalsApprove)
  const canReject = hasPerm(user, permissions, PERM.ApprovalsReject)

  const { data: approval } = useQuery({
    queryKey: ['approval-detail', record.id],
    queryFn: () => getDeploymentApproval(record.id),
  })

  const invalidate = async () => {
    await queryClient.invalidateQueries({ queryKey: ['pending-approvals'] })
    await queryClient.invalidateQueries({ queryKey: ['approval-detail', record.id] })
  }

  const approveMutation = useMutation({
    mutationFn: (comment?: string) => approveDeployment(record.id, comment),
    onSuccess: async () => {
      message.success('已批准，部署开始执行')
      await invalidate()
      onClose()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const rejectMutation = useMutation({
    mutationFn: (comment: string) => rejectDeployment(record.id, comment),
    onSuccess: async () => {
      message.success('已拒绝该部署申请')
      await invalidate()
      onClose()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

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
          {canApprove ? (
            <Button
              type="primary"
              icon={<CheckOutlined />}
              loading={approveMutation.isPending}
              onClick={() => approveMutation.mutate(undefined)}
            >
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
            <Button danger icon={<CloseOutlined />} onClick={() => setRejectOpen(true)}>
              拒绝
            </Button>
          ) : (
            <DisabledWithReason reason="当前账号无审批权限（approvals:reject），请联系管理员">
              <Button danger icon={<CloseOutlined />} disabled>
                拒绝
              </Button>
            </DisabledWithReason>
          )}
        </Space>
      }
    >
      <Descriptions bordered size="small" column={1}>
        <Descriptions.Item label="应用">{record.application?.name ?? record.application_id}</Descriptions.Item>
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
            <Descriptions.Item label="剩余时间">
              {approval && <ApprovalCountdown expiresAt={approval.expires_at} />}
            </Descriptions.Item>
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

      <Modal
        title="拒绝部署申请"
        open={rejectOpen}
        onCancel={() => setRejectOpen(false)}
        onOk={async () => {
          const values = await form.validateFields()
          rejectMutation.mutate(values.comment.trim())
        }}
        confirmLoading={rejectMutation.isPending}
        okText="确认拒绝"
        okButtonProps={{ danger: true }}
        cancelText="取消"
        destroyOnHidden
      >
        <Form form={form} layout="vertical">
          <Form.Item
            name="comment"
            label="拒绝原因"
            rules={[{ required: true, message: '拒绝原因不能为空' }]}
          >
            <Input.TextArea rows={3} maxLength={200} showCount placeholder="如：镜像版本不正确，请重新构建" />
          </Form.Item>
        </Form>
      </Modal>
    </Drawer>
  )
}

export default function PendingApprovalsPage() {
  const navigate = useNavigate()
  const [detail, setDetail] = useState<DeploymentRecord | null>(null)

  const { data, isFetching, refetch } = useQuery({
    queryKey: ['pending-approvals'],
    queryFn: () => listDeployments({ status: 'pending_approval', page: 1, page_size: 50 }),
    refetchInterval: 60000, // 60s 兜底：常态由 SSE 推送驱动（useSSEInvalidation）
  })

  const items = useMemo(() => data?.items ?? [], [data])

  const columns: ColumnsType<DeploymentRecord> = [
    {
      title: '应用',
      key: 'application',
      width: 150,
      render: (_, r) => r.application?.name ?? r.application_id,
    },
    {
      title: '环境',
      dataIndex: ['environment', 'name'],
      width: 100,
      render: (_, r) => r.environment?.name ?? r.environment_id,
    },
    {
      title: '镜像 Tag',
      dataIndex: 'image_tag',
      width: 130,
      render: (tag: string) => (
        <Typography.Text code className="ud-mono">
          {tag}
        </Typography.Text>
      ),
    },
    { title: '发起人', dataIndex: 'operator', width: 110 },
    {
      title: '发起时间',
      dataIndex: 'created_at',
      width: 170,
      render: (v: string) => <RelativeTime value={v} />,
    },
    {
      title: '申请说明',
      dataIndex: 'description',
      ellipsis: true,
      responsive: ['lg'],
    },
  ]

  return (
    <div>
      <PageHeader
        title="待审批"
        subtitle="需要审批人放行的部署申请，批准后自动执行"
        extra={
          <Button icon={<ReloadOutlined />} onClick={() => refetch()} loading={isFetching}>
            刷新
          </Button>
        }
      />
      <GlassCard
        title={
          <Space>
            <AuditOutlined />
            <span>待审批部署申请</span>
            {items.length > 0 && <StatusPill tone="warning">{items.length} 项待处理</StatusPill>}
          </Space>
        }
      >
      {items.length === 0 && !isFetching ? (
        <EmptyState
          description="当前没有待审批的申请，去【部署控制台】发起一个？"
          action={{ label: '前往部署控制台', onClick: () => navigate('/deployments') }}
          kind="approval"
        />
      ) : (
        <Table<DeploymentRecord>
          rowKey="id"
          size="middle"
          scroll={{ x: 'max-content' }}
          columns={columns}
          dataSource={items}
          loading={isFetching && !data}
          pagination={{ pageSize: 15, hideOnSinglePage: true }}
          onRow={(record) => ({
            onClick: () => setDetail(record),
            // 行点击需键盘可达：Enter/Space 打开审批详情
            onKeyDown: (e) => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault()
                setDetail(record)
              }
            },
            role: 'button',
            tabIndex: 0,
            'aria-label': `查看 ${record.application?.name ?? record.application_id} 的审批详情`,
            style: { cursor: 'pointer' },
          })}
          locale={{ emptyText: '当前没有待审批的部署申请' }}
        />
      )}
      {detail && <ApprovalDrawer record={detail} onClose={() => setDetail(null)} />}
      </GlassCard>
    </div>
  )
}
