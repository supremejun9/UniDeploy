import { useEffect, useMemo, useRef, useState } from 'react'
import type { CSSProperties, ReactNode } from 'react'
import { useLocation, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AuditOutlined, FileTextOutlined, ProfileOutlined, RocketOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Col,
  Input,
  Modal,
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
  confirmDeploymentWrite,
  createDeployment,
  extractWorkloadChangeDetail,
  getDeploymentApproval,
  getDeploymentStatus,
} from '../api/deployments'
import { extractErrorMessage } from '../api/client'
import { PERM, hasPerm } from '../auth/permissions'
import FailedDeploymentPanel from '../components/deployment/FailedDeploymentPanel'
import DeploymentDiagnosticsModal from '../components/deployment/DeploymentDiagnosticsModal'
import type { DiagnosticsMode } from '../components/deployment/DeploymentDiagnosticsModal'
import ProdDeployConfirmModal from '../components/deployment/ProdDeployConfirmModal'
import WorkloadChangeConfirmModal from '../components/deployment/WorkloadChangeConfirmModal'
import EmptyState from '../components/EmptyState'
import StatusTag from '../components/StatusTag'
import GlassCard from '../components/ui/GlassCard'
import PrimaryButton from '../components/ui/PrimaryButton'
import PageHeader from '../components/ui/PageHeader'
import StatusPill from '../components/ui/StatusPill'
import { argoTone } from '../components/ui/statusMeta'
import { fontMono, ui } from '../theme/tokens'
import { useAuthStore } from '../stores/authStore'
import type { CreateDeploymentPayload, ResourceNode, WorkloadChangeDetail } from '../types/deployment'
import { deploymentActive, queuePositionText } from '../types/deployment'

const DEPLOY_STEP_ITEMS = [
  { title: '发起部署' },
  { title: '确认写入' },
  { title: 'ArgoCD 同步' },
  { title: 'Pod 就绪' },
]

const formLabelStyle: CSSProperties = {
  fontSize: 12,
  fontWeight: 500,
  color: ui.textSecondary,
  marginBottom: 8,
}

const requiredStyle: CSSProperties = {
  color: ui.dangerText,
  marginLeft: 2,
}

const missingSelectionText = (app: boolean, env: boolean, image: boolean): string => {
  const missing = [
    !app ? '应用' : '',
    !env ? '目标环境' : '',
    !image ? '镜像版本' : '',
  ].filter(Boolean)
  return missing.length > 0 ? `请先选择${missing.join('、')}` : ''
}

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

export default function DeploymentConsolePage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const { hash } = useLocation()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canVerifyWrite = user?.role === 'admin' && hasPerm(user, permissions, PERM.DeploymentsView)
  const userId = user?.id
  const [writeEvidence, setWriteEvidence] = useState<{ id: string; reason: string } | null>(null)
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
  useEffect(() => {
    if (!deploymentId || hash !== '#deployment-details') return
    const details = document.getElementById('deployment-details')
    details?.scrollIntoView({ block: 'start' })
    details?.focus({ preventScroll: true })
  }, [deploymentId, hash])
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
    setWriteEvidence(null)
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

  const deployMutation = useMutation({
    mutationFn: createDeployment,
    onSuccess: (record) => {
      message.success(
        record.status === 'pending_approval'
          ? '已提交审批，等待审批人处理'
          : '部署已发起，正在跟踪状态',
      )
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

  // 仅记住正在跟踪的部署 id；不回填发起表单，避免打开详情后误点重复部署。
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
    onSuccess: (record) => {
      message.success(
        record.status === 'rejected'
          ? '已撤回部署申请，审批单已关闭'
          : '已取消部署',
      )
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
  // 镜像 Tag 按目标环境的构建配置定位仓库（回退应用级初始值）
  const {
    data: remoteTags,
    isLoading: tagsLoading,
    error: tagsError,
  } = useQuery({
    queryKey: ['application-images', applicationId, targetEnvironmentId ?? ''],
    queryFn: () => listApplicationImages(applicationId!, 50, targetEnvironmentId),
    enabled: !!selectedApp && !!targetEnvironmentId,
  })
  const imageTagOptions = useMemo(() => {
    // 同一 Tag 可能因多环境仓库返回重复项：按 tag 去重，避免下拉出现两条相同版本
    const seen = new Set<string>()
    return (remoteTags ?? []).flatMap((t) => {
      if (seen.has(t.tag)) return []
      seen.add(t.tag)
      const size = t.size > 0 ? ` · ${(t.size / 1024 / 1024).toFixed(1)} MB` : ''
      return [
        {
          label: `${t.tag}（${dayjs(t.created_at).format('YYYY-MM-DD HH:mm')}${size}）`,
          value: t.tag,
        },
      ]
    })
  }, [remoteTags])

  const envOptions = (environments ?? [])
    .filter((e) => !boundEnvironment || e.id === boundEnvironment)
    .map((e) => ({ label: e.name, value: e.id }))
  const canDeploy = !!selectedApp && !!selectedEnv && !!imageTag

  const selectApplication = (id: string) => {
    if (id === applicationId) return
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
        <StatusPill tone={argoTone('health', h)}>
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
  const verifyWriteOpen = !!(canVerifyWrite && !statusError && unconfirmedWrite && writeEvidence?.id === deploymentId)
  const writeReason = writeEvidence?.reason.trim() ?? ''
  const canSubmitWrite = verifyWriteOpen && !statusLoading && writeReason.length > 0 && new TextEncoder().encode(writeReason).length <= 1000
  // Live health may still belong to the previous rollout.
  const stepIndex = !record ? 0 : record.status === 'success' ? 4 : status?.applied_at ? 2 : 1
  const deployFailed =
    record?.status === 'failed' || record?.status === 'rejected' || record?.status === 'rollback'
  // 在途部署的异常提前告警：状态仍在进行，但 ArgoCD / 资源健康已异常，避免等到超时才发现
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
    <div>
      <PageHeader
        title="部署控制台"
        subtitle="选择应用与镜像发起部署，全程跟踪发布状态"
      />
      <GlassCard title={<span><RocketOutlined /> 发起部署</span>}>
        <Row gutter={[16, 16]}>
          <Col xs={24} md={8}>
            <div style={formLabelStyle}>选择应用 <span style={requiredStyle}>*</span></div>
            <Select
              style={{ width: '100%' }}
              showSearch
              aria-label="选择应用"
              optionFilterProp="label"
              placeholder="搜索并选择应用"
              value={applicationId}
              onChange={selectApplication}
              options={appOptions}
            />
          </Col>
          <Col xs={24} md={8}>
            <div style={formLabelStyle}>目标环境 <span style={requiredStyle}>*</span></div>
            <Tooltip title={!selectedApp ? '请先选择应用' : undefined}>
              <Select
                style={{ width: '100%' }}
                placeholder={selectedApp ? '选择环境' : '请先选择应用'}
                value={targetEnvironmentId}
                disabled={!selectedApp}
                onChange={(id) => {
                  if (id === targetEnvironmentId) return
                  setEnvironmentId(id)
                  // 镜像列表按目标环境的仓库读取，旧 tag 可能在新环境不存在，切环境即清空重选
                  setImageTag(undefined)
                  setConfirmOpen(false)
                }}
                options={envOptions}
                notFoundContent="暂无活跃环境"
              />
            </Tooltip>
          </Col>
          <Col xs={24} md={8}>
            <div style={formLabelStyle}>
              镜像版本 <span style={requiredStyle}>*</span>
              <span style={{ fontSize: 11, fontWeight: 400, color: ui.textTertiary, marginLeft: 8 }}>
                来自目标环境镜像仓库，按推送时间倒序
              </span>
            </div>
            <Tooltip title={!targetEnvironmentId ? '请先选择目标环境，镜像版本依赖目标环境的仓库' : undefined}>
              <Select
                style={{ width: '100%' }}
                placeholder={
                  !selectedApp
                    ? '请先选择应用'
                    : !targetEnvironmentId
                      ? '请先选择目标环境'
                      : tagsLoading
                        ? '正在拉取镜像列表…'
                        : '选择镜像 Tag'
                }
                value={imageTag}
                disabled={!targetEnvironmentId}
                onChange={(v) => {
                  setImageTag(v)
                  consumePresetParams()
                }}
                options={imageTagOptions}
                loading={tagsLoading}
                notFoundContent={
                  tagsError
                    ? extractErrorMessage(tagsError)
                    : '该环境暂无镜像版本，请先完成一次构建推送'
                }
              />
            </Tooltip>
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
                onChange={(e) => setDescription(e.target.value)}
              />
              <Tooltip title={canDeploy ? undefined : missingSelectionText(!!selectedApp, !!targetEnvironmentId, !!imageTag)}>
                <span style={{ flexShrink: 0 }}>
                  <PrimaryButton
                    icon={<RocketOutlined />}
                    disabled={!canDeploy}
                    loading={deployMutation.isPending}
                    onClick={handleDeployClick}
                  >
                    发起部署
                  </PrimaryButton>
                </span>
              </Tooltip>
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
          id="deployment-details"
          role="region"
          aria-label="部署状态"
          tabIndex={-1}
          title="部署状态"
          style={{ marginTop: 16 }}
          extra={
            <Space wrap>
              {statusLoading && <Spin size="small" />}
              <Button size="small" onClick={() => setDeploymentId(null)}>
                收起详情
              </Button>
              {!unconfirmedWrite && (record?.status === 'pending_approval' || record?.status === 'approved') && (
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
          {unconfirmedWrite ? (
            <Alert
              type="warning"
              showIcon
              message={status?.error ?? '本次写入结果待确认'}
              description="核验只读取本次操作的回执，不重发请求；结果未确认前保留该应用在此环境的发布互斥。"
              action={canVerifyWrite && !statusError && (
                <Button size="small" disabled={statusLoading || confirmWriteMutation.isPending} onClick={() => setWriteEvidence({ id: deploymentId, reason: '' })}>
                  核验发布回执
                </Button>
              )}
              style={{ marginBottom: 16 }}
            />
          ) : status?.error && (
            <Alert type="warning" showIcon message={status.error} style={{ marginBottom: 16 }} />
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
              }建议立即查看下方资源诊断或 Pod 日志，必要时取消部署。`}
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
                // 失败下钻：Pod 状态 / Warning 事件 / 日志原位展示，免去跳转历史页
                <FailedDeploymentPanel deploymentId={record.id} />
              ) : !unconfirmedWrite && (
                <Table<ResourceNode>
                  rowKey={(n) => `${n.kind}/${n.namespace}/${n.name}`}
                  size="small"
                  scroll={{ x: 'max-content' }}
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
              )}
            </>
          )}
        </GlassCard>
      )}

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
        onCancel={() => { if (!confirmWriteMutation.isPending) setWriteEvidence(null) }}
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
          active={!!status?.record && deploymentActive(status.record.status)}
          pipelineRunId={status?.record?.pipeline_run_id}
          onClose={() => setDiagnosis(null)}
        />
      )}
    </div>
  )
}
