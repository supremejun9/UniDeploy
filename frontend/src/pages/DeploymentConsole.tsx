import { useEffect, useMemo, useRef, useState } from 'react'
import type { CSSProperties, ReactNode } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { AuditOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Col,
  Input,
  Popconfirm,
  Row,
  Select,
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
import { listAllApplications } from '../api/applications'
import { listApplicationImages } from '../api/applications'
import { listEnvironments } from '../api/environments'
import {
  cancelDeployment,
  createDeployment,
  extractWorkloadChangeDetail,
  getDeploymentApproval,
  getDeploymentStatus,
} from '../api/deployments'
import { extractErrorMessage } from '../api/client'
import FailedDeploymentPanel from '../components/deployment/FailedDeploymentPanel'
import DeploymentDiagnosticsModal from '../components/deployment/DeploymentDiagnosticsModal'
import type { DiagnosticsMode } from '../components/deployment/DeploymentDiagnosticsModal'
import ProdDeployConfirmModal from '../components/deployment/ProdDeployConfirmModal'
import WorkloadChangeConfirmModal from '../components/deployment/WorkloadChangeConfirmModal'
import EmptyState from '../components/EmptyState'
import StatusTag from '../components/StatusTag'
import GlassCard from '../components/ui/GlassCard'
import GradientButton from '../components/ui/GradientButton'
import PageHeader from '../components/ui/PageHeader'
import StatusPill from '../components/ui/StatusPill'
import { colors, fontMono, glass } from '../theme/tokens'
import { useAuthStore } from '../stores/authStore'
import type { CreateDeploymentPayload, ResourceNode, WorkloadChangeDetail } from '../types/deployment'
import { queuePositionText } from '../types/deployment'

/** 步骤条固定四阶段：发起部署 → GitOps 提交 → ArgoCD 同步 → Pod 就绪 */
const DEPLOY_STEP_ITEMS = [
  { title: '发起部署' },
  { title: 'GitOps 提交' },
  { title: 'ArgoCD 同步' },
  { title: 'Pod 就绪' },
]

const formLabelStyle: CSSProperties = {
  fontSize: 12,
  fontWeight: 500,
  color: colors.textSecondary,
  marginBottom: 8,
}

const metaGridStyle: CSSProperties = {
  display: 'grid',
  gridTemplateColumns: 'repeat(auto-fit, minmax(170px, 1fr))',
  gap: '16px 24px',
  padding: 16,
  background: '#F8FAFC',
  border: glass.border,
  borderRadius: 12,
}

function MetaItem({ label, mono, children }: { label: string; mono?: boolean; children: ReactNode }) {
  return (
    <div>
      <div style={{ fontSize: 12, color: colors.textTertiary, marginBottom: 4 }}>{label}</div>
      <div
        style={{
          fontSize: 13,
          fontWeight: 600,
          color: colors.textPrimary,
          fontFamily: mono ? fontMono : undefined,
        }}
      >
        {children}
      </div>
    </div>
  )
}

export default function DeploymentConsolePage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const userId = useAuthStore((s) => s.user?.id)
  const resumeKey = userId ? `unideploy-last-deployment:${userId}` : null
  const hasPreset = searchParams.has('application') || searchParams.has('image')
  const [resumedDeploymentId, setResumedDeploymentId] = useState<string | null>(() => {
    if (!resumeKey || hasPreset) return null
    try {
      return sessionStorage.getItem(resumeKey)
    } catch {
      return null
    }
  })
  const formEdited = useRef(hasPreset)
  // 支持从构建记录页「部署」跳转预填：?application=<id>&image=<tag>
  const [applicationId, setApplicationId] = useState<string | undefined>(
    searchParams.get('application') ?? undefined,
  )
  const [environmentId, setEnvironmentId] = useState<string>()
  const [imageTag, setImageTag] = useState<string | undefined>(
    searchParams.get('image') ?? undefined,
  )
  const [description, setDescription] = useState('')
  // prod 二次确认：选择生产环境时点击部署先弹确认 Modal，确认后才真正发起
  const [confirmOpen, setConfirmOpen] = useState(false)
  // 资源表快捷诊断：'logs' | 'events' 指定弹层初始页签，null 关闭
  const [diagnosis, setDiagnosis] = useState<DiagnosticsMode | null>(null)
  // 40901 工作负载差异确认：接管应用迁移首部署需用户核对 diff 后带 force 重提交
  const [workloadChange, setWorkloadChange] = useState<WorkloadChangeDetail | null>(null)
  const lastDeployPayload = useRef<CreateDeploymentPayload | null>(null)
  // deploymentId 写入 URL 查询参数：刷新页面/分享链接后仍能继续跟踪在途部署
  const urlDeploymentId = searchParams.get('deployment')
  const deploymentId = urlDeploymentId ?? resumedDeploymentId
  const rememberDeployment = (id: string | null) => {
    setResumedDeploymentId(id)
    if (!resumeKey) return
    try {
      if (id) sessionStorage.setItem(resumeKey, id)
      else sessionStorage.removeItem(resumeKey)
    } catch {
      /* URL tracking still works when browser storage is unavailable. */
    }
  }
  const setDeploymentId = (id: string | null) => {
    rememberDeployment(id)
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (id) {
          next.set('deployment', id)
          next.delete('application')
          next.delete('image')
        } else {
          next.delete('deployment')
        }
        return next
      },
      { replace: true },
    )
  }

  // Restore a bare menu URL to the same shareable record URL after a return/refresh.
  useEffect(() => {
    if (!deploymentId || urlDeploymentId) return
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        next.set('deployment', deploymentId)
        return next
      },
      { replace: true },
    )
  }, [deploymentId, urlDeploymentId, setSearchParams])

  // 应用/镜像仅在初始跳转时作为预填参数，选择变化后即从 URL 清除，避免残留回填
  const consumePresetParams = () => {
    if (searchParams.has('application') || searchParams.has('image')) {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          next.delete('application')
          next.delete('image')
          return next
        },
        { replace: true },
      )
    }
  }

  const { data: apps } = useQuery({
    queryKey: ['applications-for-deploy'],
    queryFn: listAllApplications,
  })
  const selectedApp = (apps ?? []).find((app) => app.id === applicationId)
  const gitOpsApp = selectedApp?.takeover ? selectedApp : undefined

  const { data: environments } = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
  })

  const {
    data: remoteTags,
    isLoading: tagsLoading,
    error: tagsError,
  } = useQuery({
    queryKey: ['application-images', applicationId],
    queryFn: () => listApplicationImages(applicationId!),
    enabled: !!selectedApp,
  })

  const imageTagOptions = useMemo(() => {
    return (remoteTags ?? []).map((t) => ({
      label: `${t.tag}（${dayjs(t.created_at).format('YYYY-MM-DD HH:mm')}）`,
      value: t.tag,
    }))
  }, [remoteTags])

  const deployMutation = useMutation({
    mutationFn: createDeployment,
    onSuccess: (record) => {
      message.success('部署已发起，正在跟踪状态')
      setConfirmOpen(false)
      setWorkloadChange(null)
      setDeploymentId(record.id)
    },
    onError: (error) => {
      // 接管应用迁移首部署的安全校验（40901）：弹差异确认，而非普通报错
      const change = extractWorkloadChangeDetail(error)
      if (change) {
        setConfirmOpen(false)
        setWorkloadChange(change)
        return
      }
      message.error(extractErrorMessage(error))
    },
  })

  const submitDeployment = () => {
    if (!(applicationId && targetEnvironmentId && imageTag) || !selectedApp) return
    const payload: CreateDeploymentPayload = {
      application_id: applicationId,
      environment_id: targetEnvironmentId,
      image_tag: imageTag,
      description: description || undefined,
    }
    lastDeployPayload.current = payload
    deployMutation.mutate(payload)
  }

  // 用户核对 40901 差异后确认：带 force 重提交同一请求
  const confirmWorkloadChange = () => {
    if (!lastDeployPayload.current) {
      setWorkloadChange(null)
      return
    }
    deployMutation.mutate({ ...lastDeployPayload.current, force: true })
  }

  const {
    data: status,
    isFetching: statusLoading,
    error: statusError,
    refetch: refetchStatus,
  } = useQuery({
    queryKey: ['deployment-status', deploymentId],
    queryFn: () => getDeploymentStatus(deploymentId!),
    enabled: !!deploymentId,
    refetchInterval: 60000, // 60s 兜底：常态由 SSE 推送驱动（useSSEInvalidation）
  })

  // A persisted record is the source for restoring the form, never a new deployment request.
  useEffect(() => {
    const record = status?.record
    if (!record || record.id !== deploymentId) return
    setResumedDeploymentId(record.id)
    if (resumeKey) {
      try {
        sessionStorage.setItem(resumeKey, record.id)
      } catch {
        /* optional resume */
      }
    }
    if (formEdited.current) return
    setApplicationId(record.application_id)
    setEnvironmentId(record.environment_id)
    setImageTag(record.image_tag)
    setDescription(record.description ?? '')
  }, [status?.record, deploymentId, resumeKey])

  const awaitingApproval = status?.record.status === 'pending_approval'
  const { data: approval } = useQuery({
    queryKey: ['deployment-approval', deploymentId],
    queryFn: () => getDeploymentApproval(deploymentId!),
    enabled: !!deploymentId && awaitingApproval,
    refetchInterval: 60000, // 60s 兜底：常态由 SSE 推送驱动（useSSEInvalidation）
  })

  // 取消在途部署（pending_approval → rejected / approved → failed），立即释放应用×环境互斥
  const cancelMutation = useMutation({
    mutationFn: cancelDeployment,
    onSuccess: () => {
      message.success('部署已取消')
      refetchStatus()
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  const appOptions = (apps ?? []).map((a) => ({ label: a.name, value: a.id }))
  const selectedEnv = useMemo(
    () =>
      (environments ?? []).find(
        (e) => e.id === (gitOpsApp?.takeover?.environment_id ?? environmentId),
      ),
    [environments, environmentId, gitOpsApp],
  )
  const boundEnvironment = gitOpsApp?.takeover?.environment_id
  const targetEnvironmentId = boundEnvironment ?? environmentId
  const envOptions = (environments ?? [])
    .filter((e) => !boundEnvironment || e.id === boundEnvironment)
    .map((e) => ({ label: e.name, value: e.id }))
  const canDeploy = !!selectedApp && !!selectedEnv && !!imageTag

  const selectApplication = (id: string) => {
    if (id === applicationId) return
    formEdited.current = true
    setApplicationId(id)
    setImageTag(undefined)
    setEnvironmentId(undefined)
    setConfirmOpen(false)
    consumePresetParams()
  }

  const appName = (apps ?? []).find((a) => a.id === applicationId)?.name ?? ''
  const envName = selectedEnv?.name ?? ''

  // prod 环境先弹二次确认，非 prod 保持原体验直接发起
  const handleDeployClick = () => {
    if (!canDeploy) return
    if (selectedEnv?.is_production) {
      setConfirmOpen(true)
      return
    }
    submitDeployment()
  }

  const resourceColumns: ColumnsType<ResourceNode> = [
    { title: '类型', dataIndex: 'kind', width: 140 },
    { title: '名称', dataIndex: 'name' },
    { title: '命名空间', dataIndex: 'namespace', width: 140, responsive: ['md'] },
    {
      title: '健康',
      dataIndex: 'health',
      width: 120,
      render: (h: string) => (
        <StatusPill tone={h === 'Healthy' ? 'success' : h === 'Degraded' ? 'error' : 'running'}>
          {h}
        </StatusPill>
      ),
    },
    {
      title: '操作诊断',
      key: 'diagnosis',
      width: 220,
      align: 'right',
      render: () => (
        <Space size={8}>
          <Button size="small" onClick={() => setDiagnosis('logs')}>
            📄 查看日志
          </Button>
          <Button size="small" onClick={() => setDiagnosis('events')}>
            🕸 查看 Events
          </Button>
        </Space>
      ),
    },
  ]

  const record = status?.record
  // 步骤条推导：发起部署恒完成；GitOps 以开始执行为界；ArgoCD 看 Sync；
  // Pod 就绪看资源树全 Healthy（成功记录直接视为全绿）
  const gitopsCommitted = !!record?.started_at || !!record?.gitops_image
  const argoSynced = record?.status === 'success' || status?.argocd?.sync === 'Synced'
  const podsReady =
    record?.status === 'success' ||
    (!!status?.resources?.length && status.resources.every((r) => r.health === 'Healthy'))
  const stepIndex = !record
    ? 0
    : !gitopsCommitted
      ? 1
      : !argoSynced
        ? 2
        : !podsReady
          ? 3
          : 4
  const deployFailed =
    record?.status === 'failed' || record?.status === 'rejected' || record?.status === 'rollback'

  return (
    <div>
      <PageHeader
        title="部署控制台"
        subtitle="选择应用与镜像发起部署，全程跟踪发布状态"
      />
      <GlassCard title="🚀 发起部署">
        <Row gutter={[16, 16]}>
          <Col xs={24} md={8}>
            <div style={formLabelStyle}>选择应用</div>
            <Select
              style={{ width: '100%' }}
              showSearch
              optionFilterProp="label"
              placeholder="搜索并选择应用"
              value={applicationId}
              onChange={selectApplication}
              options={appOptions}
            />
          </Col>
          <Col xs={24} md={8}>
            <div style={formLabelStyle}>
              镜像版本
              <span style={{ fontSize: 11, fontWeight: 400, color: colors.textTertiary, marginLeft: 8 }}>
                来自应用镜像仓库，按推送时间倒序
              </span>
            </div>
            <Select
              style={{ width: '100%' }}
              placeholder={tagsLoading ? '正在拉取镜像列表…' : '选择镜像 Tag'}
              value={imageTag}
              onChange={(v) => {
                formEdited.current = true
                setImageTag(v)
                consumePresetParams()
              }}
              options={imageTagOptions}
              loading={tagsLoading}
              notFoundContent={tagsError ? extractErrorMessage(tagsError) : '暂无可用版本'}
            />
          </Col>
          <Col xs={24} md={8}>
            <div style={formLabelStyle}>目标环境</div>
            <Select
              style={{ width: '100%' }}
              placeholder="选择环境"
              value={targetEnvironmentId}
              onChange={(id) => {
                formEdited.current = true
                setEnvironmentId(id)
              }}
              options={envOptions}
              notFoundContent="暂无活跃环境"
            />
          </Col>
          <Col xs={24}>
            {selectedEnv?.require_approval && (
              <Alert
                type="warning"
                showIcon
                icon={<AuditOutlined />}
                message="该环境需要审批"
                description={`提交后将通知审批人（${(selectedEnv.default_approvers ?? []).join('、') || '未配置'}）批准后自动执行部署。`}
              />
            )}
          </Col>
          <Col xs={24}>
            <div style={formLabelStyle}>部署描述（可选）</div>
            <div style={{ display: 'flex', alignItems: 'center', gap: 16, flexWrap: 'wrap' }}>
              <Input
                style={{ flex: 1, minWidth: 220 }}
                placeholder="如：修复登录超时问题"
                value={description}
                onChange={(e) => {
                  formEdited.current = true
                  setDescription(e.target.value)
                }}
              />
              <GradientButton
                disabled={!canDeploy}
                loading={deployMutation.isPending}
                onClick={handleDeployClick}
                style={{ flexShrink: 0 }}
              >
                🚀 发起部署
              </GradientButton>
            </div>
          </Col>
        </Row>
        {tagsError && (
          <Alert
            type="warning"
            showIcon
            style={{ marginTop: 16 }}
            message={`镜像版本加载失败：${extractErrorMessage(tagsError)}`}
          />
        )}
      </GlassCard>

      {deploymentId && (
        <GlassCard
          title="部署状态"
          style={{ marginTop: 16 }}
          extra={
            <Space>
              {statusLoading && <Spin size="small" />}
              <Button size="small" onClick={() => setDeploymentId(null)}>
                收起详情
              </Button>
              {(record?.status === 'pending_approval' || record?.status === 'approved') && (
                <Popconfirm
                  title="取消部署"
                  description="取消后将释放该应用在此环境的在途互斥，确定取消？"
                  okText="取消部署"
                  okButtonProps={{ danger: true }}
                  cancelText="返回"
                  onConfirm={() => {
                    if (deploymentId) cancelMutation.mutate(deploymentId)
                  }}
                >
                  <Button size="small" danger loading={cancelMutation.isPending}>
                    取消部署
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
          {status?.error && (
            <Alert type="warning" showIcon message={status.error} style={{ marginBottom: 16 }} />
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
                <MetaItem label="应用">{record.application?.name ?? record.application_id}</MetaItem>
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
                <MetaItem label="ArgoCD 应用" mono>
                  {record.argocd_application_name || '-'}
                </MetaItem>
                <MetaItem label="操作人">{record.operator}</MetaItem>
                <MetaItem label="开始时间" mono>
                  {record.started_at ? dayjs(record.started_at).format('YYYY-MM-DD HH:mm:ss') : '-'}
                </MetaItem>
                <MetaItem label="结束时间" mono>
                  {record.finished_at
                    ? dayjs(record.finished_at).format('YYYY-MM-DD HH:mm:ss')
                    : '-'}
                </MetaItem>
                <MetaItem label="描述">{record.description || '-'}</MetaItem>
              </div>
              {status?.argocd && (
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
                // 失败下钻：Pod 状态 / Warning 事件 / 日志原位展示，免去跳转历史页
                <FailedDeploymentPanel deploymentId={record.id} />
              ) : (
                <Table<ResourceNode>
                  rowKey={(n) => `${n.kind}/${n.namespace}/${n.name}`}
                  size="small"
                  columns={resourceColumns}
                  dataSource={status?.resources ?? []}
                  loading={statusLoading && !status}
                  pagination={false}
                  locale={{
                    emptyText: (
                      <EmptyState description="该部署暂无资源树，部署开始后自动出现" />
                    ),
                  }}
                />
              )}
            </>
          )}
        </GlassCard>
      )}

      <ProdDeployConfirmModal
        open={confirmOpen}
        applicationName={appName}
        environmentName={envName}
        imageTag={imageTag ?? ''}
        approvers={selectedEnv?.default_approvers ?? []}
        requiresApproval={!!selectedEnv?.require_approval}
        loading={deployMutation.isPending}
        onConfirm={submitDeployment}
        onCancel={() => setConfirmOpen(false)}
      />

      <WorkloadChangeConfirmModal
        open={workloadChange !== null}
        detail={workloadChange}
        loading={deployMutation.isPending}
        onConfirm={confirmWorkloadChange}
        onCancel={() => setWorkloadChange(null)}
      />

      {deploymentId && (
        <DeploymentDiagnosticsModal
          deploymentId={deploymentId}
          open={diagnosis !== null}
          mode={diagnosis ?? 'logs'}
          onClose={() => setDiagnosis(null)}
        />
      )}
    </div>
  )
}
