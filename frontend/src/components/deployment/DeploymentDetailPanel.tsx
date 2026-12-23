import { useState } from 'react'
import type { CSSProperties, ReactNode } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AuditOutlined, FileTextOutlined, ProfileOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Input,
  Modal,
  Popconfirm,
  Space,
  Spin,
  Steps,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import type { ColumnsType } from 'antd/es/table'
import dayjs from 'dayjs'
import {
  cancelDeployment,
  confirmDeploymentWrite,
  getDeploymentApproval,
  getDeploymentStatus,
} from '../../api/deployments'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm, isAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { ResourceNode } from '../../types/deployment'
import { deploymentActive, queuePositionText } from '../../types/deployment'
import FailedDeploymentPanel from './FailedDeploymentPanel'
import DeploymentDiagnosticsModal from './DeploymentDiagnosticsModal'
import type { DiagnosticsMode } from './DeploymentDiagnosticsModal'
import EmptyState from '../EmptyState'
import StatusTag from '../StatusTag'
import GlassCard from '../ui/GlassCard'
import StatusPill from '../ui/StatusPill'
import { argoTone } from '../ui/statusMeta'
import { fontMono, ui } from '../../theme/tokens'

const DEPLOY_STEP_ITEMS = [
  { title: '发起部署' },
  { title: '确认写入' },
  { title: 'ArgoCD 同步' },
  { title: 'Pod 就绪' },
]

const metaGridStyle: CSSProperties = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fit, minmax(170px, 1fr))',
  gap: '16px 24px',
  padding: 16,
  background: ui.faintBg,
  border: ui.border,
  borderRadius: 12,
}

function MetaItem({ label, mono, children }: { label: string; mono?: boolean; children: ReactNode }) {
  return (
    <div>
      <div style={{ fontSize: 12, color: ui.textTertiary, marginBottom: 4 }}>{label}</div>
      <div
        style={{
          fontSize: 13,
          fontWeight: 600,
          color: ui.textPrimary,
          fontFamily: mono ? fontMono : undefined,
        }}
      >
        {children}
      </div>
    </div>
  )
}

interface Props {
  deploymentId: string
  /** 传入后展示「收起详情」，用于控制台内嵌场景；独立页面不传 */
  onClose?: () => void
}

/**
 * 部署状态详情：状态时间线、只读元信息、ArgoCD 实时状态与资源树。
 * 控制台内嵌与 /deployments/:id 独立页共用，避免两套口径。
 */
export default function DeploymentDetailPanel({ deploymentId, onClose }: Props) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canVerifyWrite = isAdminUser(user) && hasPerm(user, permissions, PERM.DeploymentsView)
  const canCancelDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const [writeEvidence, setWriteEvidence] = useState<{ id: string; reason: string } | null>(null)
  const [diagnosis, setDiagnosis] = useState<DiagnosticsMode | null>(null)

  const {
    data: status,
    isFetching: statusLoading,
    error: statusError,
    refetch: refetchStatus,
  } = useQuery({
    queryKey: ['deployment-status', deploymentId],
    queryFn: () => getDeploymentStatus(deploymentId),
    enabled: !!deploymentId,
    refetchInterval: 60000, // 60s 兜底：常态由 SSE 推送驱动（useSSEInvalidation）
  })

  const confirmWriteMutation = useMutation({
    mutationFn: ({ id, reason }: { id: string; reason: string }) => confirmDeploymentWrite(id, reason),
    onSuccess: () => {
      setWriteEvidence(null)
      message.success('已核验本次写入，发布结果仍以部署记录为准')
    },
    onError: (error) => {
      setWriteEvidence((evidence) => evidence && { ...evidence, reason: '' })
      message.error(extractErrorMessage(error))
    },
    onSettled: async (_, __, { id }) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['deployment-status', id] }),
        queryClient.invalidateQueries({ queryKey: ['deployments'] }),
      ])
    },
  })

  const awaitingApproval = status?.record.status === 'pending_approval'
  const { data: approval } = useQuery({
    queryKey: ['deployment-approval', deploymentId],
    queryFn: () => getDeploymentApproval(deploymentId),
    enabled: !!deploymentId && awaitingApproval,
    refetchInterval: 60000,
  })

  const cancelMutation = useMutation({
    mutationFn: cancelDeployment,
    onSuccess: (updatedRecord) => {
      if (updatedRecord.status === 'rejected') {
        message.success('已撤回部署申请，审批单已关闭')
      } else if (record?.status === 'pending' || record?.status === 'running') {
        message.success('已中止部署并释放发布锁；如需恢复旧版本请点击「回滚」')
      } else {
        message.success('已取消部署')
      }
      refetchStatus()
      void queryClient.invalidateQueries({ queryKey: ['deployments'] })
      void queryClient.invalidateQueries({ queryKey: ['applications'] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const resourceColumns: ColumnsType<ResourceNode> = [
    { title: '类型', dataIndex: 'kind', width: 100 },
    { title: '名称', dataIndex: 'name', ellipsis: true },
    { title: '命名空间', dataIndex: 'namespace', width: 112, responsive: ['md'], ellipsis: true },
    {
      title: '健康',
      dataIndex: 'health',
      width: 120,
      render: (h: string) => <StatusPill tone={argoTone('health', h)}>{h}</StatusPill>,
    },
    {
      // 双按钮 + 单元格内边距实际需要 ~212px：196px 会在 1440px 视口裁掉「查看 Events」尾字
      title: '操作诊断',
      key: 'diagnosis',
      width: 216,
      align: 'right',
      fixed: 'right',
      render: () => (
        <Space size={6}>
          <Button size="small" icon={<FileTextOutlined />} onClick={() => setDiagnosis('logs')}>
            查看日志
          </Button>
          <Button size="small" icon={<ProfileOutlined />} onClick={() => setDiagnosis('events')}>
            查看 Events
          </Button>
        </Space>
      ),
    },
  ]

  const record = status?.record
  const unconfirmedWrite = status?.unconfirmed_write
  const verifyWriteOpen = !!(
    canVerifyWrite &&
    !statusError &&
    unconfirmedWrite &&
    writeEvidence?.id === deploymentId
  )
  const writeReason = writeEvidence?.reason.trim() ?? ''
  const canSubmitWrite =
    verifyWriteOpen &&
    !statusLoading &&
    writeReason.length > 0 &&
    new TextEncoder().encode(writeReason).length <= 1000
  const stepIndex = !record ? 0 : record.status === 'success' ? 4 : status?.applied_at ? 2 : 1
  const deployFailed =
    record?.status === 'failed' || record?.status === 'rejected' || record?.status === 'rollback'
  const unhealthyResources = (status?.resources ?? []).filter(
    (r) => r.health === 'Degraded' || r.health === 'Missing',
  )
  const inFlightAnomaly =
    !!record &&
    (record.status === 'pending' || record.status === 'running') &&
    (status?.argocd?.health === 'Degraded' ||
      status?.argocd?.health === 'Missing' ||
      unhealthyResources.length > 0)

  return (
    <>
      <GlassCard
        id="deployment-details"
        role="region"
        aria-label="部署状态"
        tabIndex={-1}
        title="部署状态"
        style={{ marginTop: 16 }}
        extra={
          <Space wrap>
            {statusLoading && <Spin size="small" />}
            {onClose && (
              <Button size="small" onClick={onClose}>
                收起详情
              </Button>
            )}
            {canCancelDeploy && !unconfirmedWrite && (record?.status === 'pending_approval' || record?.status === 'approved') && (
              <Popconfirm
                title="取消部署"
                description="取消后将释放该应用在此环境的在途互斥，确定取消？"
                okText="取消部署"
                okButtonProps={{ danger: true }}
                cancelText="返回"
                onConfirm={() => cancelMutation.mutate(deploymentId)}
              >
                <Button size="small" danger loading={cancelMutation.isPending}>
                  取消部署
                </Button>
              </Popconfirm>
            )}
            {canCancelDeploy && !unconfirmedWrite && (record?.status === 'pending' || record?.status === 'running') && (
              <Popconfirm
                title="中止进行中的部署？"
                description="中止后会立即标记本次部署失败并释放发布锁，不再等待超时，但不会自动回滚集群现状；如需恢复旧版本请在中止后执行「回滚」。"
                okText="确认中止"
                okButtonProps={{ danger: true }}
                cancelText="返回"
                overlayStyle={{ maxWidth: 340 }}
                onConfirm={() => cancelMutation.mutate(deploymentId)}
              >
                <Button size="small" danger loading={cancelMutation.isPending}>
                  中止部署
                </Button>
              </Popconfirm>
            )}
          </Space>
        }
      >
        {statusError && (
          <Alert
            type="error"
            showIcon
            message={`部署详情加载失败：${extractErrorMessage(statusError)}`}
            action={
              <Button size="small" onClick={() => refetchStatus()}>
                重试
              </Button>
            }
            style={{ marginBottom: 16 }}
          />
        )}
        {unconfirmedWrite ? (
          <Alert
            type="warning"
            showIcon
            message={status?.error ?? '本次写入结果待确认'}
            description="核验只读取本次操作的回执，不重发请求；结果未确认前保留该应用在此环境的发布互斥。"
            action={
              canVerifyWrite &&
              !statusError && (
                <Button
                  size="small"
                  disabled={statusLoading || confirmWriteMutation.isPending}
                  onClick={() => setWriteEvidence({ id: deploymentId, reason: '' })}
                >
                  核验发布回执
                </Button>
              )
            }
            style={{ marginBottom: 16 }}
          />
        ) : (
          status?.error && (
            <Alert type="warning" showIcon message={status.error} style={{ marginBottom: 16 }} />
          )
        )}
        {inFlightAnomaly && (
          <Alert
            type="warning"
            showIcon
            style={{ marginBottom: 16 }}
            message="部署仍在进行，但已检测到异常"
            description={`${
              status?.argocd?.health === 'Degraded' || status?.argocd?.health === 'Missing'
                ? `ArgoCD 健康状态为 ${status.argocd.health}；`
                : ''
            }${
              unhealthyResources.length > 0
                ? `${unhealthyResources.length} 个资源处于 Degraded / Missing。`
                : ''
            }建议立即查看下方资源诊断或 Pod 日志，必要时点击右上角「中止部署」释放发布锁并回滚。`}
          />
        )}
        {awaitingApproval && (
          <Alert
            type="info"
            showIcon
            icon={<AuditOutlined />}
            style={{ marginBottom: 16 }}
            message={
              <Space wrap>
                <span>等待审批中，已通知审批人：</span>
                {(approval?.approvers ?? []).map((name) => (
                  <Tag key={name} color="purple">
                    {name}
                  </Tag>
                ))}
                {approval?.expires_at && (
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    审批截止：{dayjs(approval.expires_at).format('YYYY-MM-DD HH:mm')}
                    （超时自动拒绝）
                  </Typography.Text>
                )}
              </Space>
            }
            description="审批人批准后将自动执行部署；也可前往「待审批」页面查看详情。"
          />
        )}
        {record && (
          <>
            <Steps
              size="small"
              current={stepIndex}
              status={deployFailed ? 'error' : 'process'}
              items={DEPLOY_STEP_ITEMS}
              style={{ marginBottom: 20 }}
            />
            <div style={metaGridStyle}>
              <MetaItem label="状态">
                <StatusTag status={record.status} text={queuePositionText(record)} />
              </MetaItem>
              <MetaItem label="应用">
                {record.application?.name ?? (
                  <Tooltip title={record.application_id}>
                    已删除应用 {record.application_id.slice(0, 8)}
                  </Tooltip>
                )}
              </MetaItem>
              <MetaItem label="环境">
                {record.environment?.name ??
                  (record.environment_id ? (
                    <Tooltip title={record.environment_id}>环境已删除</Tooltip>
                  ) : (
                    '-'
                  ))}
              </MetaItem>
              <MetaItem label="命名空间" mono>
                {record.namespace || record.application?.name || '-'}
              </MetaItem>
              <MetaItem label="镜像版本" mono>
                {record.image_tag}
              </MetaItem>
              {record.image_digest && (
                <MetaItem label="镜像 Digest" mono>
                  <Tooltip title={record.image_digest}>
                    <Typography.Text copyable={{ text: record.image_digest }} style={{ fontSize: 12 }}>
                      {record.image_digest.length > 24
                        ? `${record.image_digest.slice(0, 22)}…`
                        : record.image_digest}
                    </Typography.Text>
                  </Tooltip>
                </MetaItem>
              )}
              {record.git_commit_sha && (
                <MetaItem label="GitOps Commit" mono>
                  <Tooltip title={record.git_commit_sha}>
                    <Typography.Text copyable={{ text: record.git_commit_sha }} style={{ fontSize: 12 }}>
                      {record.git_commit_sha.slice(0, 8)}
                    </Typography.Text>
                  </Tooltip>
                </MetaItem>
              )}
              {record.promoted_from_id && (
                <MetaItem label="晋升来源" mono>
                  <Link to={`/deployments/${record.promoted_from_id}`}>
                    #{record.promoted_from_id.slice(0, 8)}
                  </Link>
                </MetaItem>
              )}
              <MetaItem label="ArgoCD 应用" mono>
                {record.argocd_application_name || '-'}
              </MetaItem>
              <MetaItem label="操作人">{record.operator}</MetaItem>
              <MetaItem label="开始时间" mono>
                {record.started_at ? dayjs(record.started_at).format('YYYY-MM-DD HH:mm:ss') : '-'}
              </MetaItem>
              {status?.applied_at && (
                <MetaItem label="写入确认时间" mono>
                  {dayjs(status.applied_at).format('YYYY-MM-DD HH:mm:ss')}
                </MetaItem>
              )}
              <MetaItem label="结束时间" mono>
                {record.finished_at
                  ? dayjs(record.finished_at).format('YYYY-MM-DD HH:mm:ss')
                  : '-'}
              </MetaItem>
              <MetaItem label="描述">{record.description || '-'}</MetaItem>
            </div>
            {!unconfirmedWrite && status?.argocd && (
              <Space style={{ margin: '16px 0 8px' }}>
                <span>ArgoCD 实时状态：</span>
                <StatusPill
                  tone={
                    status.argocd.health === 'Healthy'
                      ? 'success'
                      : status.argocd.health === 'Degraded'
                        ? 'error'
                        : 'running'
                  }
                >
                  Health: {status.argocd.health}
                </StatusPill>
                <StatusPill
                  tone={
                    status.argocd.sync === 'Synced'
                      ? 'success'
                      : status.argocd.sync === 'Unknown'
                        ? 'neutral'
                        : 'warning'
                  }
                >
                  Sync: {status.argocd.sync}
                </StatusPill>
              </Space>
            )}
            {record.status === 'failed' ? (
              <FailedDeploymentPanel
                deploymentId={record.id}
                errorMessage={record.error_message}
                applicationId={record.application_id}
                environmentId={record.environment_id}
                onNavigate={(path) => navigate(path)}
              />
            ) : (
              !unconfirmedWrite && (
                <Table<ResourceNode>
                  rowKey={(n) => `${n.kind}/${n.namespace}/${n.name}`}
                  size="small"
                  tableLayout="fixed"
                  scroll={{ x: 700 }}
                  columns={resourceColumns}
                  dataSource={status?.resources ?? []}
                  loading={statusLoading && !status}
                  pagination={false}
                  locale={{
                    emptyText: (
                      <EmptyState description="该部署暂无资源树，部署开始后自动出现" kind="detail" />
                    ),
                  }}
                />
              )
            )}
          </>
        )}
      </GlassCard>

      <Modal
        title="核验发布回执"
        open={verifyWriteOpen}
        okText="提交核验"
        cancelText="取消"
        confirmLoading={confirmWriteMutation.isPending}
        closable={!confirmWriteMutation.isPending}
        maskClosable={false}
        cancelButtonProps={{ disabled: confirmWriteMutation.isPending }}
        okButtonProps={{ disabled: !canSubmitWrite }}
        onCancel={() => {
          if (!confirmWriteMutation.isPending) setWriteEvidence(null)
        }}
        onOk={() => {
          if (canSubmitWrite && writeEvidence && !confirmWriteMutation.isPending) {
            confirmWriteMutation.mutate({ id: writeEvidence.id, reason: writeReason })
          }
        }}
      >
        <p>仅核验原发布请求的 ArgoCD 回执，不重发请求，也不直接标记发布成功。</p>
        <Input.TextArea
          aria-label="核验依据或工单编号"
          placeholder="核验依据或工单编号（请勿填写凭据，最多 1000 字节）"
          value={writeEvidence?.reason ?? ''}
          onChange={(event) => {
            const reason = event.target.value
            setWriteEvidence((evidence) => evidence && { ...evidence, reason })
          }}
          disabled={confirmWriteMutation.isPending}
          rows={2}
        />
      </Modal>

      <DeploymentDiagnosticsModal
        deploymentId={deploymentId}
        open={diagnosis !== null}
        mode={diagnosis ?? 'logs'}
        active={!!status?.record && deploymentActive(status.record.status)}
        pipelineRunId={status?.record?.pipeline_run_id}
        onClose={() => setDiagnosis(null)}
      />
    </>
  )
}
