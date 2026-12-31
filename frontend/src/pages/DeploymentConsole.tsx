import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { CSSProperties } from 'react'
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AuditOutlined, QuestionCircleOutlined, RocketOutlined } from '@ant-design/icons'
import {
  Alert,
  Button,
  Col,
  Input,
  Row,
  Select,
  Switch,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd'
import dayjs from 'dayjs'
import { listAllApplications } from '../api/applications'
import { listApplicationImages } from '../api/applications'
import { listEnvironments } from '../api/environments'
import { queryKeys } from '../api/queryKeys'
import { createDeployment, extractWorkloadChangeDetail, listDeployments } from '../api/deployments'
import { extractErrorMessage } from '../api/client'
import DeploymentDetailPanel from '../components/deployment/DeploymentDetailPanel'
import ProdDeployConfirmModal from '../components/deployment/ProdDeployConfirmModal'
import WorkloadChangeConfirmModal from '../components/deployment/WorkloadChangeConfirmModal'
import StatusTag from '../components/StatusTag'
import GlassCard from '../components/ui/GlassCard'
import PrimaryButton from '../components/ui/PrimaryButton'
import PageHeader from '../components/ui/PageHeader'
import StatusPill from '../components/ui/StatusPill'
import { ui } from '../theme/tokens'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm } from '../auth/permissions'
import type { CreateDeploymentPayload, WorkloadChangeDetail } from '../types/deployment'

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

export default function DeploymentConsolePage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const { hash } = useLocation()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const userId = useAuthStore((s) => s.user?.id)
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const canCreate = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const resumeKey = userId ? `unideploy-last-deployment:${userId}` : null
  const hasPreset =
    searchParams.has('application') || searchParams.has('env') || searchParams.has('image')
  const [resumedDeploymentId, setResumedDeploymentId] = useState<string | null>(() => {
    if (!resumeKey || hasPreset) return null
    try {
      return sessionStorage.getItem(resumeKey)
    } catch {
      return null
    }
  })
  // 支持从应用详情 / 构建记录页跳转预填：?application=<id>&env=<envId>&image=<tag>
  const presetApp = searchParams.get('application')
  const presetEnv = searchParams.get('env')
  const presetImage = searchParams.get('image')
  const [applicationId, setApplicationId] = useState<string | undefined>(
    presetApp ?? undefined,
  )
  const [environmentId, setEnvironmentId] = useState<string | undefined>(
    presetEnv ?? undefined,
  )
  const [imageTag, setImageTag] = useState<string | undefined>(
    presetImage ?? undefined,
  )
  useEffect(() => {
    if (!presetApp && !presetEnv && !presetImage) return
    if (presetApp) setApplicationId(presetApp)
    if (presetEnv) setEnvironmentId(presetEnv)
    if (presetImage) setImageTag(presetImage)
  }, [presetApp, presetEnv, presetImage])
  const [description, setDescription] = useState('')
  const [canaryEnabled, setCanaryEnabled] = useState(false)
  // prod 二次确认：选择生产环境时点击部署先弹确认 Modal，确认后才真正发起
  const [confirmOpen, setConfirmOpen] = useState(false)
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
    rememberDeployment(id)
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (id) {
          next.set('deployment', id)
          next.delete('application')
          next.delete('env')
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

  // 应用/环境/镜像仅在初始跳转时作为预填参数，选择变化后即从 URL 清除，避免残留回填
  const consumePresetParams = () => {
    if (searchParams.has('application') || searchParams.has('env') || searchParams.has('image')) {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          next.delete('application')
          next.delete('env')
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
  // 仅当接管处于活跃托管态（registered）时才按接管环境锁定；已毕业/已回滚应用走普通多环境发布
  const activeTakeover =
    selectedApp?.takeover?.status === 'registered' ? selectedApp.takeover : undefined
  const hasOtherBindings =
    !!selectedApp?.gitops || (selectedApp?.gitops_bindings?.length ?? 0) > 0
  const boundEnvironment =
    activeTakeover && !hasOtherBindings ? activeTakeover.environment_id : undefined

  const { data: environments } = useQuery({
    queryKey: queryKeys.environments.active,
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
      setCanaryEnabled(false)
      setDeploymentId(record.id)
      void queryClient.invalidateQueries({ queryKey: ['deployments'] })
      void queryClient.invalidateQueries({ queryKey: ['approvals'] })
      void queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] })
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
      ...(canUseCanary && canaryEnabled ? { canary: true } : {}),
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

  // 由 DeploymentDetailPanel 单一查询回调记住正在跟踪的部署 id，避免控制台重复发 60s 轮询请求；
  // 必须保持引用稳定（useCallback），避免控制台重渲染或「收起详情」过程中误重触发写入 sessionStorage 导致面板复活
  const handleRecordLoaded = useCallback(
    (loadedId: string) => {
      if (!deploymentId || loadedId !== deploymentId) return
      setResumedDeploymentId(loadedId)
      if (resumeKey) {
        try {
          sessionStorage.setItem(resumeKey, loadedId)
        } catch {
          /* optional resume */
        }
      }
    },
    [deploymentId, resumeKey],
  )

  const appOptions = (apps ?? []).map((a) => ({ label: a.name, value: a.id }))
  const targetEnvironmentId = boundEnvironment ?? environmentId
  const selectedEnv = useMemo(
    () => (environments ?? []).find((e) => e.id === targetEnvironmentId),
    [environments, targetEnvironmentId],
  )
  const selectedWorkloadKind = useMemo(() => {
    if (!selectedApp || !targetEnvironmentId) return undefined
    const binding = selectedApp.gitops_bindings?.find((b) => b.environment_id === targetEnvironmentId)
    if (binding?.workload_kind) return binding.workload_kind
    if (selectedApp.gitops?.environment_id === targetEnvironmentId && selectedApp.gitops.workload_kind) {
      return selectedApp.gitops.workload_kind
    }
    return undefined
  }, [selectedApp, targetEnvironmentId])
  const canUseCanary =
    !!selectedApp &&
    !!selectedEnv &&
    (selectedEnv.env_type ?? 'gitops') !== 'host' &&
    (!selectedWorkloadKind || selectedWorkloadKind === 'Deployment')
  useEffect(() => {
    if (!canUseCanary) setCanaryEnabled(false)
  }, [canUseCanary])
  const isTakeoverTargetLocked =
    !!activeTakeover && !!targetEnvironmentId && activeTakeover.environment_id === targetEnvironmentId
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
      const size = (t.size ?? 0) > 0 ? ` · ${((t.size ?? 0) / 1024 / 1024).toFixed(1)} MB` : ''
      return [
        {
          label: `${t.tag}（${dayjs(t.created_at).format('YYYY-MM-DD HH:mm')}${size}）`,
          value: t.tag,
        },
      ]
    })
  }, [remoteTags])

  const onboardedEnvIds = useMemo(() => {
    const ids = new Set<string>()
    for (const b of selectedApp?.gitops_bindings ?? []) {
      if (b.environment_id) ids.add(b.environment_id)
    }
    for (const loc of selectedApp?.deployment_locations ?? []) {
      if (loc.environment_id) ids.add(loc.environment_id)
    }
    if (activeTakeover?.environment_id) ids.add(activeTakeover.environment_id)
    return ids
  }, [selectedApp, activeTakeover])

  const envOptions = useMemo(() => {
    const list = (environments ?? []).filter(
      (e) => (e.env_type ?? 'gitops') !== 'host' && (!boundEnvironment || e.id === boundEnvironment),
    )
    if (onboardedEnvIds.size === 0) {
      return list.map((e) => ({ label: e.name, value: e.id }))
    }
    const sorted = [...list].sort((a, b) => {
      const aOn = onboardedEnvIds.has(a.id) ? 0 : 1
      const bOn = onboardedEnvIds.has(b.id) ? 0 : 1
      return aOn - bOn
    })
    return sorted.map((e) => {
      const onboarded = onboardedEnvIds.has(e.id) || e.id === targetEnvironmentId
      return {
        label: onboarded ? e.name : `${e.name}（未接入）`,
        value: e.id,
        disabled: !onboarded,
      }
    })
  }, [environments, boundEnvironment, onboardedEnvIds, targetEnvironmentId])
  const canDeploy = canCreate && !!selectedApp && !!selectedEnv && !!imageTag

  // 右侧上下文：该应用在此环境的最近部署，用于展示当前版本与再次发布
  const { data: recentDeployments } = useQuery({
    queryKey: [
      'deployments',
      { application_id: applicationId, environment_id: targetEnvironmentId, page: 1, page_size: 5 },
    ],
    queryFn: () =>
      listDeployments({
        application_id: applicationId!,
        environment_id: targetEnvironmentId!,
        page: 1,
        page_size: 5,
      }),
    enabled: !!applicationId && !!targetEnvironmentId,
  })
  const recent = recentDeployments?.items ?? []
  const envRuntimeTag = selectedApp?.env_versions?.find(
    (v) => v.environment_id === targetEnvironmentId && !!v.image_tag,
  )?.image_tag
  const currentVersion = recent.find((r) => r.status === 'success')?.image_tag || envRuntimeTag
  const tagsErrorMessage = useMemo(() => {
    if (!tagsError) return null
    const raw = extractErrorMessage(tagsError)
    if (raw.includes('registry_type')) {
      return '当前环境尚未配置镜像仓库类型，请先在应用详情「应用设置 → 构建配置」中完成镜像仓库配置'
    }
    return raw
  }, [tagsError])
  const envHealthy =
    selectedEnv?.last_connection_status === 'healthy'
      ? { tone: 'success' as const, text: '健康' }
      : selectedEnv?.last_connection_status === 'unhealthy'
        ? { tone: 'error' as const, text: '异常' }
        : { tone: 'neutral' as const, text: '未知' }

  const selectApplication = (id: string) => {
    if (id === applicationId) return
    setApplicationId(id)
    setImageTag(undefined)
    setEnvironmentId(undefined)
    setCanaryEnabled(false)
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

  return (
    <div>
      <PageHeader
        title="部署控制台"
        subtitle="选择应用与镜像发起部署，全程跟踪发布状态"
      />
      <div className="ud-deploy-steps">
        {[
          { label: '选择应用', value: appName || '待选择', done: !!selectedApp },
          {
            label: '目标环境',
            value: selectedEnv
              ? `${selectedEnv.name} · ${selectedEnv.require_approval ? '需审批' : '无需审批'}`
              : '待选择',
            done: !!selectedEnv,
          },
          { label: '镜像版本', value: imageTag || '待选择', done: !!imageTag },
        ].map((s, i) => (
          <div key={s.label} className={`ud-deploy-step${s.done ? ' is-done' : ''}`}>
            <span className="n">{s.done ? '✓' : i + 1}</span>
            <div>
              <div className="t">{s.label}</div>
              <div className="v">{s.value}</div>
            </div>
          </div>
        ))}
      </div>
      <div className="ud-deploy-workbench">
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
          <Col xs={24} md={6}>
            <div style={formLabelStyle}>目标环境 <span style={requiredStyle}>*</span></div>
            <Tooltip title={!selectedApp ? '请先选择应用' : undefined}>
              <Select
                style={{ width: '100%' }}
                placeholder={selectedApp ? '选择环境' : '请先选择应用'}
                value={targetEnvironmentId}
                disabled={!selectedApp}
                onChange={(id) => {
                  if (id === targetEnvironmentId) return
                  const hadEnv = !!targetEnvironmentId
                  setEnvironmentId(id)
                  // 镜像列表按目标环境的仓库读取：在已选环境间切换时清空旧 tag；
                  // 首次从构建记录带着 ?image= 预填过来选环境时，保留预填的镜像 Tag
                  if (hadEnv) setImageTag(undefined)
                  setCanaryEnabled(false)
                  setConfirmOpen(false)
                  consumePresetParams()
                }}
                options={envOptions}
                notFoundContent="暂无活跃环境"
              />
            </Tooltip>
          </Col>
          <Col xs={24} md={10}>
            <div style={formLabelStyle}>
              镜像版本 <span style={requiredStyle}>*</span>
              <Tooltip title="来自目标环境镜像仓库，按推送时间倒序">
                <QuestionCircleOutlined
                  style={{ marginLeft: 6, fontSize: 12, color: ui.textTertiary }}
                />
              </Tooltip>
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
                  tagsErrorMessage ?? '该环境暂无镜像版本，请先完成一次构建推送'
                }
              />
            </Tooltip>
          </Col>
          <Col xs={24}>
            {isTakeoverTargetLocked && selectedApp && (
              <Alert
                type="info"
                showIcon
                style={{ marginBottom: selectedEnv?.require_approval ? 12 : 0 }}
                message="当前环境处于接管托管状态"
                description={
                  boundEnvironment
                    ? '该应用当前仅在存量纳管环境中托管，目标环境已自动锁定。如需扩展到其他环境，请前往应用详情使用「+ 接入环境」。'
                    : '该应用在所选环境处于存量纳管托管中，发布将直接写入原生 envs/<env>/<app>/ 配置目录；您也可前往应用详情查看托管状态。'
                }
                action={
                  <Button
                    size="small"
                    onClick={() => navigate(`/applications/${selectedApp.id}?env=${targetEnvironmentId}`)}
                  >
                    查看应用详情
                  </Button>
                }
              />
            )}
            {selectedEnv?.is_frozen && (
              <Alert
                type="error"
                showIcon
                data-testid="env-frozen-alert"
                style={{ marginBottom: selectedEnv?.require_approval ? 12 : 0 }}
                message="该环境已冻结，当前禁止发布"
                description={
                  selectedEnv.freeze_reason
                    ? `冻结原因：${selectedEnv.freeze_reason}`
                    : '请联系管理员在环境管理中解除冻结后再发起部署。'
                }
              />
            )}
            {selectedEnv?.require_approval && (
              <Alert
                type="warning"
                showIcon
                icon={<AuditOutlined />}
                message="该环境需要审批"
                description={(() => {
                  const steps = selectedEnv.approval_steps_config ?? []
                  if (steps.length > 0) {
                    const summary = steps
                      .map((s, idx) => {
                        const members = [...(s.userIds ?? []), ...(s.roles ?? [])].join('、') || '未配置'
                        return `第${idx + 1}步：${members}（${s.mode === 'all' ? '全员' : '任一'}）`
                      })
                      .join(' → ')
                    return `提交后将按 ${steps.length} 级审批链依次审批（${summary}），全部通过后自动执行部署。`
                  }
                  return `提交后将通知审批人（${(selectedEnv.default_approvers ?? []).join('、') || '未配置'}）批准后自动执行部署。`
                })()}
              />
            )}
          </Col>
          <Col xs={24}>
            <div style={formLabelStyle}>部署描述（可选）</div>
            <Input
              style={{ width: '100%' }}
              placeholder="如：修复登录超时问题"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </Col>
          {canUseCanary && (
            <Col xs={24}>
              <div
                data-testid="console-canary-option"
                style={{
                  padding: '10px 14px',
                  borderRadius: 8,
                  border: '1px solid var(--ud-border-soft)',
                  background: 'var(--ud-bg-faint)',
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <Typography.Text strong style={{ fontSize: 13 }}>
                      先发 1 台金丝雀验证
                    </Typography.Text>
                    <Tag color="gold" style={{ margin: 0, fontSize: 11, lineHeight: '18px' }}>
                      1-Pod 金丝雀
                    </Tag>
                  </div>
                  <Switch
                    checked={canaryEnabled}
                    onChange={setCanaryEnabled}
                    aria-label="先发 1 台金丝雀验证"
                  />
                </div>
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 4 }}>
                  先在目标命名空间拉起 1 副本临时金丝雀实例验证新镜像，确认健康后再于下方详情面板一键「全量放行」或「中止回退」。
                </Typography.Text>
              </div>
            </Col>
          )}
          <Col xs={24} style={{ display: 'flex', justifyContent: 'flex-end' }}>
            <Tooltip
              title={
                canDeploy
                  ? undefined
                  : !canCreate
                    ? '当前账号无部署创建权限（deployments:create）'
                    : missingSelectionText(!!selectedApp, !!targetEnvironmentId, !!imageTag)
              }
            >
              <span>
                <PrimaryButton
                  icon={<RocketOutlined />}
                  disabled={!canDeploy}
                  loading={deployMutation.isPending}
                  onClick={handleDeployClick}
                >
                  {canUseCanary && canaryEnabled ? '发起金丝雀验证' : '发起部署'}
                </PrimaryButton>
              </span>
            </Tooltip>
          </Col>
        </Row>
        {canDeploy && (
          <div className="ud-deploy-diff-strip">
            <div>
              {canUseCanary && canaryEnabled && (
                <Tag color="gold" style={{ marginInlineEnd: 8 }}>
                  先发 1 台金丝雀验证
                </Tag>
              )}
              版本变更对照：将 <b>{appName}</b> 发布到 <b>{envName}</b> ·{' '}
              {currentVersion ? (
                <>
                  当前线上 <span className="mono">{currentVersion}</span> → 目标{' '}
                  <b className="mono">{imageTag}</b>
                </>
              ) : (
                <>
                  目标镜像 <b className="mono">{imageTag}</b>（首次发布）
                </>
              )}
            </div>
            <span>
              {selectedEnv?.require_approval ? '提交后需审批，通过后自动执行' : '无需审批，提交后立即执行'}
            </span>
          </div>
        )}
        {tagsError && (
          <Alert
            type="warning"
            showIcon
            style={{ marginTop: 16 }}
            message={`镜像版本加载失败：${tagsErrorMessage}`}
          />
        )}
      </GlassCard>

      <aside className="ud-deploy-rail">
        <GlassCard
          title={selectedEnv ? `目标环境 · ${selectedEnv.name}` : '目标环境'}
          extra={selectedEnv ? <StatusPill tone={envHealthy.tone}>{envHealthy.text}</StatusPill> : undefined}
        >
          {selectedEnv ? (
            <dl className="ud-deploy-context">
              <dt>当前版本</dt>
              <dd className="mono">{currentVersion ?? '—'}</dd>
              <dt>审批策略</dt>
              <dd>
                {selectedEnv.require_approval
                  ? (selectedEnv.approval_steps_config?.length ?? 0) > 0
                    ? `需 ${selectedEnv.approval_steps_config!.length} 级审批链`
                    : `需审批（${(selectedEnv.default_approvers ?? []).join('、') || '未配置审批人'}）`
                  : '无需审批'}
              </dd>
              <dt>最近检测</dt>
              <dd>{selectedEnv.last_connection_at ? dayjs(selectedEnv.last_connection_at).format('MM-DD HH:mm') : '—'}</dd>
              <dt>生产环境</dt>
              <dd>{selectedEnv.is_production ? '是（需二次确认）' : '否'}</dd>
            </dl>
          ) : (
            <div className="ud-deploy-empty">
              按顺序完成左侧三步：选择应用 → 选择环境 → 选择镜像版本，此处将展示环境上下文与审批策略
            </div>
          )}
        </GlassCard>
        <GlassCard title="该应用最近部署">
          {recent.length ? (
            recent.slice(0, 4).map((r) => (
              <div className="ud-deploy-recent" key={r.id}>
                <StatusTag status={r.status} />
                <div className="grow">
                  <Tooltip title={`${r.image_tag} → ${r.environment?.name ?? envName}`}>
                    <div className="nm mono" style={{ whiteSpace: 'normal', wordBreak: 'break-all' }}>
                      {r.image_tag}{' '}
                      <span style={{ color: ui.textTertiary, fontWeight: 400 }}>
                        → {r.environment?.name ?? envName}
                      </span>
                    </div>
                  </Tooltip>
                  <div className="meta">
                    {dayjs(r.created_at).format('MM-DD HH:mm')} · {r.operator || '—'}
                  </div>
                </div>
                {r.status === 'failed' ? (
                  <Button size="small" type="link" onClick={() => navigate(`/deployments/${r.id}`)}>
                    诊断
                  </Button>
                ) : (
                  <Button size="small" type="link" onClick={() => setImageTag(r.image_tag)}>
                    再次发布
                  </Button>
                )}
              </div>
            ))
          ) : (
            <div className="ud-deploy-empty">
              {applicationId && targetEnvironmentId ? '该环境暂无部署记录' : '选择应用与环境后展示最近部署'}
            </div>
          )}
        </GlassCard>
      </aside>
      </div>

      {deploymentId && (
        <DeploymentDetailPanel
          deploymentId={deploymentId}
          onClose={() => setDeploymentId(null)}
          onRecordLoaded={handleRecordLoaded}
        />
      )}

      <ProdDeployConfirmModal
        open={confirmOpen}
        applicationName={appName}
        environmentName={envName}
        imageTag={imageTag ?? ''}
        approvers={selectedEnv?.default_approvers ?? []}
        requiresApproval={!!selectedEnv?.require_approval}
        canary={canUseCanary && canaryEnabled}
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
    </div>
  )
}
