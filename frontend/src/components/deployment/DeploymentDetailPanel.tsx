import { useEffect, useMemo, useState } from 'react'
import type { CSSProperties, ReactNode } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AuditOutlined,
  CameraOutlined,
  CloudServerOutlined,
  FileTextOutlined,
  PartitionOutlined,
  ProfileOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Input,
  Modal,
  Popconfirm,
  Segmented,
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
  abortCanary,
  cancelDeployment,
  confirmDeploymentWrite,
  getDeploymentApproval,
  getDeploymentStatus,
  promoteCanary,
} from '../../api/deployments'
import { extractErrorMessage } from '../../api/client'
import { PERM, hasPerm, isAdminUser } from '../../auth/permissions'
import { useAuthStore } from '../../stores/authStore'
import type { ResourceNode } from '../../types/deployment'
import { deploymentActive, queuePositionText } from '../../types/deployment'
import FailedDeploymentPanel from './FailedDeploymentPanel'
import DeploymentDiagnosisAlert, { PostWatchStatusTag } from './DeploymentDiagnosisAlert'
import DeploymentDiagnosticsModal from './DeploymentDiagnosticsModal'
import type { DiagnosticsMode } from './DeploymentDiagnosticsModal'
import DeploymentSnapshotSection from './DeploymentSnapshotSection'
import EmptyState from '../EmptyState'
import StatusTag from '../StatusTag'
import GlassCard from '../ui/GlassCard'
import StatusPill from '../ui/StatusPill'
import { argoTone } from '../ui/statusMeta'
import { fontMono, ui } from '../../theme/tokens'
import { formatDuration } from '../../utils/format'

const DEPLOY_STEP_ITEMS = [
  { title: '发起部署' },
  { title: '确认写入' },
  { title: 'ArgoCD 同步' },
  { title: 'Pod 就绪' },
]

const DEPLOY_APPROVAL_STEP_ITEMS = [
  { title: '发起部署' },
  { title: '审批放行' },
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
  /** 查询成功后通知宿主记住在途部署 ID，避免宿主重复订阅同一 query */
  onRecordLoaded?: (id: string) => void
}

/**
 * 部署状态详情：状态时间线、只读元信息、ArgoCD 实时状态与资源树。
 * 控制台内嵌与 /deployments/:id 独立页共用，避免两套口径。
 */
export default function DeploymentDetailPanel({ deploymentId, onClose, onRecordLoaded }: Props) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canVerifyWrite = isAdminUser(user) && hasPerm(user, permissions, PERM.DeploymentsView)
  const canCancelDeploy = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const [writeEvidence, setWriteEvidence] = useState<{ id: string; reason: string } | null>(null)
  const [diagnosis, setDiagnosis] = useState<DiagnosticsMode | null>(null)
  // 视图模式：存在发布终态快照时默认看「当时发布快照」，用户可一键切「当前集群实时状态」对照
  const [viewModeOverride, setViewModeOverride] = useState<'snapshot' | 'live' | null>(null)
  useEffect(() => {
    setViewModeOverride(null)
  }, [deploymentId])

  const {
    data: status,
    isFetching: statusLoading,
    error: statusError,
    refetch: refetchStatus,
  } = useQuery({
    queryKey: ['deployment-status', deploymentId],
    queryFn: () => getDeploymentStatus(deploymentId),
    enabled: !!deploymentId,
    refetchInterval: (query) => {
      const s = query.state.data?.record.status
      if (!s) return 60000
      return s === 'success' || s === 'failed' || s === 'rejected' || s === 'rollback'
        ? false
        : 60000
    },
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
  const { data: polledApproval } = useQuery({
    queryKey: ['deployment-approval', deploymentId],
    queryFn: () => getDeploymentApproval(deploymentId),
    enabled: !!deploymentId && awaitingApproval && !status?.approval,
    refetchInterval: 60000,
  })
  const approval = status?.approval ?? polledApproval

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

  const promoteCanaryMutation = useMutation({
    mutationFn: () => promoteCanary(deploymentId),
    onSuccess: (res) => {
      message.success('金丝雀验证通过，已触发全量放行发布')
      void queryClient.invalidateQueries({ queryKey: ['deployment-status', deploymentId] })
      void queryClient.invalidateQueries({ queryKey: ['deployments'] })
      void queryClient.invalidateQueries({ queryKey: ['applications'] })
      if (res.rollout_deployment?.id) {
        navigate(`/deployments/${res.rollout_deployment.id}`)
      } else {
        void refetchStatus()
      }
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const abortCanaryMutation = useMutation({
    mutationFn: () => abortCanary(deploymentId),
    onSuccess: () => {
      message.success('已中止金丝雀验证并清理金丝雀工作负载')
      void refetchStatus()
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
  const snapshot = status?.snapshot ?? null
  const isTerminal =
    !!record &&
    (record.status === 'success' ||
      record.status === 'failed' ||
      record.status === 'rollback' ||
      record.status === 'rejected')
  const activeViewMode: 'snapshot' | 'live' =
    viewModeOverride ?? (snapshot ? 'snapshot' : 'live')

  useEffect(() => {
    if (record?.id) onRecordLoaded?.(record.id)
  }, [record?.id, onRecordLoaded])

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

  // 区分含审批流与直接发布流，消除原先 pending_approval 误高亮「确认写入」及 success index=4 越界问题
  const hasApprovalFlow =
    record?.status === 'pending_approval' ||
    record?.status === 'approved' ||
    Boolean(approval)
  const stepItems = hasApprovalFlow ? DEPLOY_APPROVAL_STEP_ITEMS : DEPLOY_STEP_ITEMS
  const stepIndex = useMemo(() => {
    if (!record) return 0
    if (hasApprovalFlow) {
      if (record.status === 'pending_approval' || record.status === 'rejected') return 1
      if (record.status === 'success') return 4
      if (status?.argocd?.sync === 'Synced' && status?.applied_at) return 4
      if (status?.applied_at || (record.status === 'running' && !unconfirmedWrite)) return 3
      return 2
    }
    if (record.status === 'rejected') return 0
    if (record.status === 'success') return 3
    if (status?.argocd?.sync === 'Synced' && status?.applied_at) return 3
    if (status?.applied_at || (record.status === 'running' && !unconfirmedWrite)) return 2
    return 1
  }, [record, hasApprovalFlow, status?.argocd?.sync, status?.applied_at, unconfirmedWrite])

  const deployFailed =
    record?.status === 'failed' || record?.status === 'rejected' || record?.status === 'rollback'
  const stepsStatus: 'error' | 'finish' | 'process' = deployFailed
    ? 'error'
    : record?.status === 'success'
      ? 'finish'
      : 'process'

  const sortedResources = useMemo(() => {
    const list = [...(status?.resources ?? [])]
    const rank = (h?: string) =>
      h === 'Degraded' || h === 'Missing' ? 0 : h === 'Progressing' || h === 'Suspended' ? 1 : 2
    return list.sort((a, b) => rank(a.health) - rank(b.health))
  }, [status?.resources])

  const unhealthyResources = sortedResources.filter(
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
            {record.canary_enabled && record.canary_status === 'verifying' && (
              <Alert
                type="info"
                showIcon
                data-testid="canary-verification-banner"
                style={{ marginBottom: 16 }}
                message="1 台金丝雀实例验证中"
                description={
                  <span>
                    临时金丝雀工作负载{' '}
                    <Typography.Text code>
                      {record.canary_workload_name || `${record.application?.name || 'app'}-canary`}
                    </Typography.Text>{' '}
                    已就绪，请核验业务日志与监控指标后决定全量放行或中止回退。
                  </span>
                }
                action={
                  canCancelDeploy ? (
                    <Space>
                      <Popconfirm
                        title="确认全量放行？"
                        description="将清理临时金丝雀实例，并正式向主工作负载推送本次验证镜像。"
                        okText="确认全量放行"
                        cancelText="取消"
                        onConfirm={() => promoteCanaryMutation.mutate()}
                      >
                        <Button
                          size="small"
                          type="primary"
                          loading={promoteCanaryMutation.isPending}
                          disabled={abortCanaryMutation.isPending}
                        >
                          全量放行
                        </Button>
                      </Popconfirm>
                      <Popconfirm
                        title="确认中止回退？"
                        description="将立即清理金丝雀工作负载，主工作负载保持原有版本不受影响。"
                        okText="确认中止"
                        okButtonProps={{ danger: true }}
                        cancelText="取消"
                        onConfirm={() => abortCanaryMutation.mutate()}
                      >
                        <Button
                          size="small"
                          danger
                          loading={abortCanaryMutation.isPending}
                          disabled={promoteCanaryMutation.isPending}
                        >
                          中止回退
                        </Button>
                      </Popconfirm>
                    </Space>
                  ) : undefined
                }
              />
            )}
            {record.post_watch_status === 'alerted' && (
              <Alert
                type="error"
                showIcon
                data-testid="post-watch-alert"
                style={{ marginBottom: 16 }}
                message="上线后 5 分钟观察期异常告警"
                description={
                  record.post_watch_message ||
                  '上线后 5 分钟观察期内检测到 Pod 异常重启、OOM 或健康检查失败，请立即排查或回滚。'
                }
              />
            )}
            <Steps
              size="small"
              current={stepIndex}
              status={stepsStatus}
              items={stepItems}
              style={{ marginBottom: 20 }}
            />
            <div style={metaGridStyle}>
              <MetaItem label="状态">
                <Space size={6} wrap>
                  <StatusTag status={record.status} text={queuePositionText(record)} />
                  {record.canary_enabled && (
                    <Tag
                      color={
                        record.canary_status === 'promoted'
                          ? 'success'
                          : record.canary_status === 'aborted'
                            ? 'default'
                            : 'gold'
                      }
                      style={{ marginInlineEnd: 0 }}
                    >
                      {record.canary_status === 'promoted'
                        ? '金丝雀已放行'
                        : record.canary_status === 'aborted'
                          ? '金丝雀已中止'
                          : '金丝雀验证'}
                    </Tag>
                  )}
                </Space>
              </MetaItem>
              {record.post_watch_status && (
                <MetaItem label="5 分钟上线观察">
                  <PostWatchStatusTag
                    status={record.post_watch_status}
                    until={record.post_watch_until}
                    message={record.post_watch_message}
                  />
                </MetaItem>
              )}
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
              {record.gitops_image && record.gitops_image !== record.image_tag && (
                <MetaItem label="完整镜像" mono>
                  <Tooltip title={record.gitops_image}>
                    <Typography.Text
                      copyable={{ text: record.gitops_image }}
                      ellipsis
                      style={{ fontSize: 12, maxWidth: '100%' }}
                    >
                      {record.gitops_image}
                    </Typography.Text>
                  </Tooltip>
                </MetaItem>
              )}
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
              {record.path && (
                <MetaItem label="GitOps 路径" mono>
                  <Tooltip title={`${record.target_revision ? `${record.target_revision} · ` : ''}${record.path}`}>
                    <Typography.Text ellipsis style={{ fontSize: 12, maxWidth: '100%' }}>
                      {record.path}
                    </Typography.Text>
                  </Tooltip>
                </MetaItem>
              )}
              {record.pipeline_run_id && (
                <MetaItem label="来源流水线" mono>
                  <Link to={`/pipelines/dag-runs/${record.pipeline_run_id}`}>
                    <PartitionOutlined style={{ marginRight: 4 }} />
                    #{record.pipeline_run_id.slice(0, 8)}
                  </Link>
                </MetaItem>
              )}
              {record.rollback_from && (
                <MetaItem label="回滚来源" mono>
                  <Link to={`/deployments/${record.rollback_from}`}>
                    #{record.rollback_from.slice(0, 8)}
                  </Link>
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
              {record.duration_seconds != null && (
                <MetaItem label="耗时" mono>
                  {formatDuration(record.duration_seconds)}
                </MetaItem>
              )}
              <MetaItem label="描述">{record.description || '-'}</MetaItem>
            </div>

            {record.status === 'failed' && (
              <DeploymentDiagnosisAlert
                key={record.id}
                deploymentId={record.id}
                diagnosis={record.diagnosis}
                onDiagnosed={() => {
                  void queryClient.invalidateQueries({ queryKey: ['deployment-status', deploymentId] })
                }}
                style={{ marginTop: 14 }}
              />
            )}

            {approval && !awaitingApproval && (
              <div
                data-testid="deployment-approval-audit"
                style={{
                  marginTop: 12,
                  padding: '10px 14px',
                  borderRadius: 10,
                  background: ui.faintBg,
                  border: ui.border,
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  flexWrap: 'wrap',
                  gap: 8,
                  fontSize: 12.5,
                }}
              >
                <Space wrap size={8}>
                  <AuditOutlined style={{ color: ui.primaryText }} />
                  <Typography.Text strong>审批审计</Typography.Text>
                  <Tag
                    color={
                      approval.status === 'approved'
                        ? 'success'
                        : approval.status === 'rejected'
                          ? 'error'
                          : 'warning'
                    }
                    style={{ margin: 0 }}
                  >
                    {approval.status === 'approved'
                      ? '已批准'
                      : approval.status === 'rejected'
                        ? '已拒绝'
                        : approval.status === 'expired'
                          ? '已超时'
                          : '待审批'}
                  </Tag>
                  {(approval.approved_by || approval.rejected_by) && (
                    <span style={{ color: ui.textSecondary }}>
                      裁决人：<b>{approval.approved_by ?? approval.rejected_by}</b>
                    </span>
                  )}
                  {approval.comment && (
                    <span style={{ color: ui.textSecondary }}>意见：{approval.comment}</span>
                  )}
                </Space>
                <span style={{ fontFamily: fontMono, fontSize: 12, color: ui.textTertiary }}>
                  发起于 {dayjs(approval.created_at).format('YYYY-MM-DD HH:mm')}
                </span>
              </div>
            )}

            {isTerminal && (
              <div
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  flexWrap: 'wrap',
                  gap: 10,
                  marginTop: 16,
                  paddingTop: 14,
                  borderTop: ui.border,
                }}
              >
                <Segmented
                  value={activeViewMode}
                  onChange={(v) => setViewModeOverride(v as 'snapshot' | 'live')}
                  options={[
                    {
                      value: 'snapshot',
                      label: (
                        <Space size={5}>
                          <CameraOutlined />
                          <span>当时发布快照</span>
                        </Space>
                      ),
                      disabled: !snapshot,
                    },
                    {
                      value: 'live',
                      label: (
                        <Space size={5}>
                          <CloudServerOutlined />
                          <span>当前集群实时状态</span>
                        </Space>
                      ),
                    },
                  ]}
                />
                {!snapshot ? (
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    该历史记录早于发布快照上线，当前展示的是集群实时状态（可能已随后续发布变化）
                  </Typography.Text>
                ) : activeViewMode === 'live' ? (
                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                    正在查看当前集群实时状态，点击左侧可随时切回「当时发布快照」
                  </Typography.Text>
                ) : null}
              </div>
            )}

            {activeViewMode === 'snapshot' && snapshot ? (
              <DeploymentSnapshotSection key={record.id} snapshot={snapshot} />
            ) : (
              <>
                {!unconfirmedWrite && status?.argocd && (
                  <Space style={{ margin: '16px 0 8px' }} wrap>
                    <span>ArgoCD 实时状态：</span>
                    <StatusPill tone={argoTone('health', status.argocd.health)}>
                      Health: {status.argocd.health}
                    </StatusPill>
                    <StatusPill tone={argoTone('sync', status.argocd.sync)}>
                      Sync: {status.argocd.sync}
                    </StatusPill>
                  </Space>
                )}
                {record.status === 'failed' && (
                  <FailedDeploymentPanel
                    deploymentId={record.id}
                    errorMessage={record.error_message}
                    diagnosis={record.diagnosis}
                    hideServerDiagnosis
                    applicationId={record.application_id}
                    environmentId={record.environment_id}
                    onNavigate={(path) => navigate(path)}
                  />
                )}
                {!unconfirmedWrite && (record.status !== 'failed' || sortedResources.length > 0) && (
                  <div style={record.status === 'failed' ? { marginTop: 14 } : { marginTop: 12 }}>
                    <div
                      style={{
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        marginBottom: 8,
                        flexWrap: 'wrap',
                        gap: 8,
                      }}
                    >
                      <Typography.Text strong style={{ fontSize: 13 }}>
                        {record.status === 'failed'
                          ? 'ArgoCD 实时资源树（异常资源已置顶）'
                          : 'ArgoCD 实时资源树（当前集群）'}
                      </Typography.Text>
                      <Space size={6}>
                        <Button size="small" icon={<FileTextOutlined />} onClick={() => setDiagnosis('logs')}>
                          当前 Pod 日志
                        </Button>
                        <Button size="small" icon={<ProfileOutlined />} onClick={() => setDiagnosis('events')}>
                          当前 K8s Events
                        </Button>
                      </Space>
                    </div>
                    <Table<ResourceNode>
                      rowKey={(n) => `${n.kind}/${n.namespace}/${n.name}`}
                      size="small"
                      scroll={{ x: 'max-content' }}
                      columns={resourceColumns}
                      dataSource={sortedResources}
                      loading={statusLoading && !status}
                      pagination={false}
                      locale={{
                        emptyText: (
                          <EmptyState description="当前集群暂无 ArgoCD 资源树（可切回「当时发布快照」查看历史现场）" kind="detail" />
                        ),
                      }}
                    />
                  </div>
                )}
              </>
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
