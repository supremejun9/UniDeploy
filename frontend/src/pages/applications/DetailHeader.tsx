import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  ArrowRightOutlined,
  BranchesOutlined,
  DisconnectOutlined,
  DownOutlined,
  EditOutlined,
  FileTextOutlined,
  GlobalOutlined,
  PauseCircleOutlined,
  PlayCircleOutlined,
  ReloadOutlined,
  RocketOutlined,
  SendOutlined,
  SettingOutlined,
  SyncOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'
import { Alert, Button, Checkbox, Dropdown, Form, Input, Modal, Select, Space, Tag, Tooltip, Typography, message } from 'antd'
import dayjs from 'dayjs'
import ApplicationEditor from './ApplicationEditor'
import DisabledWithReason from '../../components/DisabledWithReason'
import PromotePreviewPanel from '../../components/deployment/PromotePreviewPanel'
import RollbackPreviewPanel from '../../components/deployment/RollbackPreviewPanel'
import WorkloadChangeConfirmModal from '../../components/deployment/WorkloadChangeConfirmModal'
import { useAuthStore } from '../../stores/authStore'
import { hasPerm, isOpsOrAdminUser, PERM } from '../../auth/permissions'
import { restartApplication, scaleApplication, unbindApplicationEnvironment } from '../../api/applications'
import { triggerCronJob } from '../../api/secrets'
import { extractWorkloadChangeDetail, promoteDeployment, rollbackDeployment } from '../../api/deployments'
import { invalidateDeployments } from '../../api/queryKeys'
import { extractErrorMessage } from '../../api/client'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import RelativeTime from '../../components/ui/RelativeTime'
import StatusPill from '../../components/ui/StatusPill'
import { argoTone, environmentTone } from '../../components/ui/statusMeta'
import { useIsMobile } from '../../theme/hooks'
import { ui } from '../../theme/tokens'
import type {
  Application,
  ApplicationEnvPermissions,
  ApplicationRuntimeConfig,
  ManifestSummary,
} from '../../types/application'
import type {
  DeploymentRecord,
  PromoteDeploymentPayload,
  RollbackMode,
  WorkloadChangeDetail,
} from '../../types/deployment'
import type { Environment } from '../../types/environment'
import {
  resolveEnvironmentBinding,
  type ApplicationEnvironmentBinding,
} from '../../utils/applicationBinding'
import { resolveEnvActionPermission } from '../../utils/envPermissions'

interface DetailHeaderProps {
  app: Application
  /** 当前环境选项卡的环境 ID */
  environmentId?: string
  /** 当前环境名称 */
  environmentName?: string
  /** 跳转到「部署配置」Tab */
  onOpenDeploymentConfig?: () => void
  /** 打开当前环境「运行配置」抽屉 */
  onOpenRuntimeConfig?: () => void
  /** 跳转到「流水线」Tab（主机环境发起部署时直达） */
  onOpenPipeline?: () => void
  /** 点击主「发布」按钮时触发（统一弹窗：K8s/主机） */
  onOpenPublish?: () => void
  /** 当前是否为非 K8s 主机部署环境 */
  isHostEnv?: boolean
  /** krusty 渲染后的结构化运行态摘要（用于展示访问入口 services / ingresses） */
  manifestSummary?: ManifestSummary | null
  /** ArgoCD Live 状态（health/sync），来自最近一次部署记录的状态接口 */
  argocd?: { health: string; sync: string } | null
  /** 在 ArgoCD 控制台中打开该应用的完整 URL；环境无 ArgoCD 地址时为空 */
  argocdUrl?: string
  onSync: () => void
  syncing: boolean
  syncDisabled: boolean
  onOpenLogs: () => void
  latestDeployment?: DeploymentRecord | null
  /** 当前环境历史部署记录：用于回滚安全对比与定位上一稳定版本 */
  envDeployments?: DeploymentRecord[]
  /** 切换环境后的占位数据：仍展示上一环境记录，但标注陈旧并禁用回滚等操作 */
  dataStale?: boolean
  /** 环境字典：环境胶囊的生产标记以 is_production 为准，不再按名称猜 */
  environments?: Environment[]
  /** 当前环境的运行态行（用于判断休眠态 0/0 与当前副本数） */
  envRows?: ApplicationRuntimeConfig[]
  /** 当前环境 GitOps 绑定（含 last_nonzero_replicas / hpa_managed） */
  envBinding?: ApplicationEnvironmentBinding
  /** 当前应用×环境操作权限矩阵（用于 <DisabledWithReason> 精准解释拦截原因） */
  envPermissions?: ApplicationEnvPermissions
  /** 单环境解绑成功回调 */
  onEnvironmentUnbound?: (envId: string) => void
}

// 白色圆角卡片承载的页头：
// 第一行 应用名 + 环境/命名空间/分支胶囊 + 健康/同步状态徽标；
// 第二行 镜像 Tag · 最近发布 + 操作人 · Commit 短哈希；
// 右侧操作组：同步（主）、控制台日志、编辑、···（回滚 / 在 ArgoCD 中打开）。
// 所有胶囊统一走 StatusPill，语义 tone 由 statusMeta 提供。

const HEX_COMMIT_SHA_RE = /^[0-9a-f]{7,40}$/i

// Commit 短哈希跳转链接：按 GitLab 仓库规则拼 {repo}/-/commit/{sha}；仅对十六进制 SHA 生成跳转链接
function gitCommitUrl(gitRepo: string, sha: string): string | undefined {
  const trimmed = sha.trim()
  if (!gitRepo || !trimmed || !HEX_COMMIT_SHA_RE.test(trimmed)) return undefined
  const base = gitRepo.replace(/\.git$/, '').replace(/\/+$/, '')
  return `${base}/-/commit/${trimmed}`
}

export default function DetailHeader({
  app,
  environmentId,
  environmentName,
  onOpenDeploymentConfig,
  onOpenRuntimeConfig,
  onOpenPipeline,
  onOpenPublish,
  isHostEnv = false,
  manifestSummary,
  argocd,
  argocdUrl,
  onSync,
  syncing,
  syncDisabled,
  onOpenLogs,
  latestDeployment,
  envDeployments,
  dataStale,
  environments,
  envRows,
  envBinding,
  envPermissions,
  onEnvironmentUnbound,
}: DetailHeaderProps) {
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const isCompactActions = useIsMobile(1320)
  const [editAppOpen, setEditAppOpen] = useState(false)
  const canSyncBase = hasPerm(user, permissions, PERM.DeploymentsCreate)
  const canEditBase = hasPerm(user, permissions, PERM.ApplicationsEdit)
  // 回滚与同步是后端两个独立权限（deployments:rollback / deployments:create），
  // 自定义角色可能只有其一，前端按真实权限门控，避免「可见可点但 403」
  const canRollbackPermBase = hasPerm(user, permissions, PERM.DeploymentsRollback)

  const deployPerm = resolveEnvActionPermission(
    envPermissions,
    'deploy',
    canSyncBase,
    '当前账号无部署权限（deployments:create），请联系管理员',
  )
  const editConfigPerm = resolveEnvActionPermission(
    envPermissions,
    'edit_config',
    canEditBase,
    '当前账号无编辑运行配置权限（applications:edit），请联系管理员',
  )
  const restartPerm = resolveEnvActionPermission(
    envPermissions,
    'restart',
    canSyncBase,
    '当前账号无滚动重启权限（deployments:create），请联系管理员',
  )
  const scalePerm = resolveEnvActionPermission(
    envPermissions,
    'scale',
    canSyncBase,
    '当前账号无休眠/恢复运行权限，请联系管理员',
  )
  const unbindPerm = resolveEnvActionPermission(
    envPermissions,
    'unbind',
    canEditBase,
    '当前账号无解绑环境权限（applications:edit），请联系管理员',
  )
  const rollbackPerm = resolveEnvActionPermission(
    envPermissions,
    'rollback',
    canRollbackPermBase,
    '当前账号无回滚权限（deployments:rollback）',
  )
  const canSync = deployPerm.allowed
  const canRollbackPerm = rollbackPerm.allowed

  const locations = app.deployment_locations ?? []
  // 当前环境的绑定优先：跨环境场景下避免毕业环境展示接管环境的分支/命名空间
  const binding = envBinding ?? resolveEnvironmentBinding(app, environmentId)
  // 页头仅展示「当前上下文单一环境胶囊」（生产标记以 environments 字典为准，且绝不回退展示原始 UUID），
  // 多环境完整列表与健康圆点由下方紧邻的 EnvTabBar 承载，不再在头部重复平铺全部环境胶囊
  const envDict = useMemo(
    () => new Map((environments ?? []).map((e) => [e.id, e])),
    [environments],
  )
  const activeEnvId = environmentId ?? binding?.environment_id ?? locations[0]?.environment_id
  const activeEnvMeta = activeEnvId ? envDict.get(activeEnvId) : undefined
  const activeLocationName = activeEnvId
    ? locations.find((l) => l.environment_id === activeEnvId)?.environment_name
    : undefined
  const activeEnvLabel = environmentName || activeEnvMeta?.name || activeLocationName || undefined
  // 命名空间只展示当前环境，避免跨环境命名空间混排
  const scopedLocations = environmentId
    ? locations.filter((l) => l.environment_id === environmentId)
    : locations
  const namespaces = [
    ...new Set(
      (scopedLocations.length > 0
        ? scopedLocations.map((l) => l.namespace)
        : environmentId && binding?.environment_id === environmentId && binding.namespace
          ? [binding.namespace]
          : []
      ).filter(Boolean),
    ),
  ]
  const branch = binding?.revision

  const isHexCommitSha = (v?: string | null) => Boolean(v && /^[0-9a-f]{7,40}$/i.test(v.trim()))
  const commitSha = (
    (isHexCommitSha(latestDeployment?.git_commit_sha) ? latestDeployment?.git_commit_sha : undefined) ||
    (envDeployments ?? []).find((d) => isHexCommitSha(d.git_commit_sha))?.git_commit_sha ||
    latestDeployment?.git_commit_sha ||
    latestDeployment?.target_revision
  )?.trim()
  const commitUrl = commitSha ? gitCommitUrl(app.git_repo, commitSha) : undefined

  // 回滚目标候选项：优先取本环境「除当前最新记录外的历史成功版本」（即真正的上一稳定版），
  // 若仅有一条成功记录或未传 envDeployments 时回退到 latestDeployment，兼顾安全对比与兼容
  const rollbackCandidates = useMemo(() => {
    const successes = (envDeployments ?? []).filter((d) => d.status === 'success')
    const others = latestDeployment ? successes.filter((d) => d.id !== latestDeployment.id) : successes
    if (others.length > 0) return others
    if (successes.length > 0) return successes
    return latestDeployment ? [latestDeployment] : []
  }, [envDeployments, latestDeployment])

  const [rollbackOpen, setRollbackOpen] = useState(false)
  const [rollbackMode, setRollbackMode] = useState<RollbackMode>('image_only')
  const [rollbackTargetId, setRollbackTargetId] = useState<string>()
  const [rollbackForm] = Form.useForm<{ reason: string }>()
  const selectedRollbackTarget =
    rollbackCandidates.find((d) => d.id === rollbackTargetId) ?? rollbackCandidates[0] ?? latestDeployment ?? null

  useEffect(() => {
    if (rollbackOpen) {
      setRollbackMode('image_only')
      setRollbackTargetId(rollbackCandidates[0]?.id ?? latestDeployment?.id)
    }
  }, [rollbackOpen, rollbackCandidates, latestDeployment?.id])

  const canRollback = canRollbackPerm && !!selectedRollbackTarget && !dataStale
  const rollbackDisabledReason = !canRollbackPerm
    ? rollbackPerm.reason
    : dataStale
      ? '正在切换环境，稍后可回滚'
      : !selectedRollbackTarget
        ? '暂无可回滚的历史部署'
        : ''
  const rollbackMutation = useMutation({
    mutationFn: ({ targetId, reason, mode }: { targetId: string; reason: string; mode: RollbackMode }) =>
      rollbackDeployment(targetId, reason, { mode }),
    onSuccess: () => {
      message.success('已触发回滚，可在发布记录中查看进度')
      void Promise.all([
        invalidateDeployments(queryClient),
        queryClient.invalidateQueries({
          queryKey: ['application-detail-deployments', app.id, environmentId ?? 'all'],
        }),
        queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-values'] }),
      ])
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })

  // 一键环境晋升（Promote）：将当前环境已验证成功的镜像直接发往其他 GitOps 环境，跳过重新构建
  const promoteTargetEnvs = useMemo(
    () =>
      (environments ?? [])
        .filter((env) => env.is_active && (env.env_type ?? 'gitops') !== 'host' && env.id !== environmentId)
        .sort((a, b) => (a.sort_order ?? 0) - (b.sort_order ?? 0)),
    [environments, environmentId],
  )
  const defaultPromoteTargetId = useMemo(
    () => promoteTargetEnvs.find((env) => env.promote_from_env_id === environmentId)?.id,
    [promoteTargetEnvs, environmentId],
  )
  const canPromote =
    !isHostEnv &&
    canSync &&
    !!latestDeployment &&
    latestDeployment.status === 'success' &&
    !dataStale &&
    promoteTargetEnvs.length > 0
  const [promoteOpen, setPromoteOpen] = useState(false)
  const [promoteProdConfirmed, setPromoteProdConfirmed] = useState(false)
  const [promoteCrossRegistry, setPromoteCrossRegistry] = useState(false)
  const [promoteWorkloadDetail, setPromoteWorkloadDetail] = useState<WorkloadChangeDetail | null>(null)
  const [pendingPromoteBody, setPendingPromoteBody] = useState<PromoteDeploymentPayload | null>(null)
  const [promoteForm] = Form.useForm<{ target_environment_id: string; description?: string }>()
  const selectedPromoteEnvId = Form.useWatch('target_environment_id', promoteForm)
  const selectedPromoteEnv = promoteTargetEnvs.find((e) => e.id === selectedPromoteEnvId)

  useEffect(() => {
    setPromoteProdConfirmed(false)
    setPromoteCrossRegistry(false)
  }, [selectedPromoteEnvId, promoteOpen])

  const promoteMutation = useMutation({
    mutationFn: ({ body, force }: { body: PromoteDeploymentPayload; force?: boolean }) =>
      promoteDeployment(latestDeployment!.id, { ...body, ...(force ? { force: true } : {}) }),
    onSuccess: (rec) => {
      message.success(
        rec.status === 'pending_approval'
          ? '晋升申请已提交审批，批准后将自动发布到目标环境'
          : '环境晋升已发起，正在跳转查看目标环境部署进度',
      )
      setPromoteOpen(false)
      setPromoteWorkloadDetail(null)
      setPendingPromoteBody(null)
      void invalidateDeployments(queryClient)
      void queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', app.id] })
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] })
      navigate(`/deployments/${rec.id}`)
    },
    onError: (error, vars) => {
      const detail = extractWorkloadChangeDetail(error)
      if (detail) {
        setPendingPromoteBody(vars.body)
        setPromoteWorkloadDetail(detail)
        return
      }
      message.error(extractErrorMessage(error))
    },
  })

  // 一键滚动重启（更新 kubectl.kubernetes.io/restartedAt，生产/审批环境走审批单）
  const [restartOpen, setRestartOpen] = useState(false)
  const [restartReason, setRestartReason] = useState('')
  const requiresRestartApproval = Boolean(
    activeEnvMeta?.is_production || activeEnvMeta?.require_approval,
  )
  const restartMutation = useMutation({
    mutationFn: () =>
      restartApplication(app.id, {
        environment_id: activeEnvId,
        reason: restartReason.trim() || undefined,
      }),
    onSuccess: (res) => {
      setRestartOpen(false)
      setRestartReason('')
      void queryClient.invalidateQueries({
        queryKey: ['application-detail-deployments', app.id],
      })
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] })
      void queryClient.invalidateQueries({ queryKey: ['application-detail-pods', app.id] })
      void queryClient.invalidateQueries({ queryKey: ['approvals'] })
      if (res.pending_approval || res.record?.status === 'pending_approval') {
        message.success('已生成滚动重启审批单，批准后将触发安全滚动重建')
        navigate('/deployments/pending-approvals')
        return
      }
      message.success('已触发滚动重启，ArgoCD 正在分批更新 Pod')
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  // 非生产 K8s 环境：一键休眠停机（Scale to 0）与恢复运行（按 last_nonzero_replicas 恢复）
  const liveRows = (envRows ?? []).filter((r) => !r.not_found && !r.error)
  const desiredReplicas =
    liveRows.length > 0
      ? liveRows.reduce((sum, r) => sum + r.desired_replicas, 0)
      : manifestSummary?.replicas
  const bindingHpaManaged = Boolean(binding && 'hpa_managed' in binding && binding.hpa_managed)
  const bindingLastNonzero =
    binding && 'last_nonzero_replicas' in binding ? binding.last_nonzero_replicas : undefined
  const isHpaManaged = Boolean(manifestSummary?.hpa_managed || bindingHpaManaged)
  const lastNonzeroReplicas =
    bindingLastNonzero && bindingLastNonzero > 0
      ? bindingLastNonzero
      : 1
  const isNonProdK8s = Boolean(!isHostEnv && activeEnvId && !activeEnvMeta?.is_production)
  const isSleeping = Boolean(isNonProdK8s && desiredReplicas === 0)
  const canShowSleepBtn = Boolean(
    isNonProdK8s && typeof desiredReplicas === 'number' && desiredReplicas > 0,
  )
  const [scaleModalAction, setScaleModalAction] = useState<'sleep' | 'wake' | null>(null)
  const [scaleReason, setScaleReason] = useState('')
  const scaleMutation = useMutation({
    mutationFn: (action: 'sleep' | 'wake') =>
      scaleApplication(app.id, {
        environment_id: activeEnvId!,
        action,
        ...(action === 'wake' ? { replicas: lastNonzeroReplicas } : {}),
        reason: scaleReason.trim() || undefined,
      }),
    onSuccess: (res, action) => {
      setScaleModalAction(null)
      setScaleReason('')
      const isPendingApproval = Boolean(
        res?.pending_approval || res?.record?.status === 'pending_approval',
      )
      if (isPendingApproval) {
        message.success(
          action === 'sleep'
            ? '已提交休眠停机审批单，批准后将自动缩容至 0'
            : `已提交恢复运行审批单，批准后将恢复为 ${lastNonzeroReplicas} 副本`,
        )
      } else {
        message.success(
          action === 'sleep'
            ? '已触发休眠停机，目标副本将缩容至 0'
            : `已触发恢复运行，目标副本将恢复为 ${lastNonzeroReplicas}`,
        )
      }
      void Promise.all([
        queryClient.invalidateQueries({ queryKey: ['application', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-detail-pods', app.id] }),
        queryClient.invalidateQueries({ queryKey: ['application-values'] }),
        queryClient.invalidateQueries({ queryKey: ['approvals'] }),
        queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] }),
      ])
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  // 单环境解绑（默认仅解除平台纳管并清理该环境 envs/<env>/<app>/，100% 保留集群业务 Pod）
  const [unbindOpen, setUnbindOpen] = useState(false)
  const [unbindReason, setUnbindReason] = useState('')
  const unbindMutation = useMutation({
    mutationFn: () =>
      unbindApplicationEnvironment(app.id, activeEnvId!, {
        reason: unbindReason.trim() || undefined,
      }),
    onSuccess: () => {
      const unboundId = activeEnvId!
      setUnbindOpen(false)
      setUnbindReason('')
      message.success(`已解除环境「${activeEnvLabel ?? unboundId}」的平台纳管（集群业务 Pod 已保留）`)
      onEnvironmentUnbound?.(unboundId)
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const isTakeoverRegistered =
    app.takeover?.status === 'registered' &&
    (!environmentId || app.takeover.environment_id === environmentId)
  const isTakeoverRolledBack =
    app.takeover?.status === 'rolled_back' &&
    (!environmentId || app.takeover.environment_id === environmentId)
  const services = manifestSummary?.services ?? []
  const ingresses = manifestSummary?.ingresses ?? []
  const primaryNamespace = manifestSummary?.namespace || namespaces[0] || 'default'
  const bindingWorkloadKind =
    binding && 'workload_kind' in binding ? binding.workload_kind : undefined
  const workloadKind = manifestSummary?.workload_kind || bindingWorkloadKind || ''
  const isNonDeploymentWorkload = Boolean(!isHostEnv && workloadKind && workloadKind !== 'Deployment')
  const isCronJob = !isHostEnv && workloadKind === 'CronJob'

  const triggerCronJobMutation = useMutation({
    mutationFn: () => triggerCronJob(app.id, activeEnvId!),
    onSuccess: (res) => {
      message.success(`已触发一次性 Job：${res.job_name}（命名空间 ${res.namespace}）`)
      void queryClient.invalidateQueries({ queryKey: ['application-detail-pods', app.id] })
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', app.id] })
    },
    onError: (err) => message.error(extractErrorMessage(err)),
  })

  const sleepDisabledReason = isHpaManaged
    ? '已启用 HPA，不支持休眠停机'
    : !scalePerm.allowed
      ? scalePerm.reason
      : ''

  const moreItems = [
    ...(isCompactActions
      ? [
          {
            key: 'console-logs',
            label: isHostEnv ? 'Docker 日志' : '日志',
            icon: <FileTextOutlined aria-hidden="true" />,
            onClick: onOpenLogs,
          },
        ]
      : []),
    ...(!isSleeping && canShowSleepBtn
      ? [
          {
            key: 'sleep',
            icon: <PauseCircleOutlined aria-hidden="true" />,
            disabled: isHpaManaged || !scalePerm.allowed,
            label: (
              <span data-testid="header-sleep-btn">
                休眠停机
                {sleepDisabledReason ? (
                  <span style={{ color: ui.textTertiary, fontSize: 12 }}>（{sleepDisabledReason}）</span>
                ) : null}
              </span>
            ),
            onClick: () => {
              setScaleReason('')
              setScaleModalAction('sleep')
            },
          },
        ]
      : []),
    ...(!isHostEnv
      ? [
          {
            key: 'resync',
            label: (
              <span>
                重新同步到集群
                {syncDisabled ? (
                  <span style={{ color: ui.textTertiary, fontSize: 12 }}>（无在途发布）</span>
                ) : null}
              </span>
            ),
            icon: <ReloadOutlined spin={syncing} aria-hidden="true" />,
            disabled: syncDisabled || !canSync || syncing,
            onClick: onSync,
          },
        ]
      : []),
    {
      key: 'rollback',
      label: (
        <span>
          回滚最近部署
          {!canRollback && rollbackDisabledReason ? (
            <span style={{ color: ui.textTertiary, fontSize: 12 }}>（{rollbackDisabledReason}）</span>
          ) : null}
        </span>
      ),
      disabled: !canRollback,
      onClick: () => {
        rollbackForm.resetFields()
        setRollbackOpen(true)
      },
    },
    ...(isTakeoverRegistered &&
    syncDisabled &&
    (isOpsOrAdminUser(user) || hasPerm(user, permissions, PERM.EnvironmentsManage))
      ? [
          {
            key: 'takeover-sync',
            label: '前往存量导入台同步',
            icon: <SyncOutlined aria-hidden="true" />,
            onClick: () => navigate(`/takeover?q=${encodeURIComponent(app.name)}`),
          },
        ]
      : []),
    ...(canEditBase || argocdUrl
      ? [
          {
            type: 'divider' as const,
            key: 'meta-divider',
          },
          ...(canEditBase
            ? [
                {
                  key: 'edit-app',
                  label: '编辑应用',
                  icon: <EditOutlined aria-hidden="true" />,
                  onClick: () => setEditAppOpen(true),
                },
              ]
            : []),
          ...(argocdUrl
            ? [
                {
                  key: 'argocd',
                  label: '在 ArgoCD 中打开',
                  onClick: () => window.open(argocdUrl, '_blank', 'noopener'),
                },
              ]
            : []),
        ]
      : []),
    ...(!isHostEnv && activeEnvId
      ? [
          {
            type: 'divider' as const,
            key: 'unbind-divider',
          },
          {
            key: 'unbind',
            danger: true,
            icon: <DisconnectOutlined aria-hidden="true" />,
            disabled: !unbindPerm.allowed,
            label: (
              <span>
                解绑此环境
                {!unbindPerm.allowed ? (
                  <span style={{ color: ui.textTertiary, fontSize: 12 }}>（{unbindPerm.reason}）</span>
                ) : null}
              </span>
            ),
            onClick: () => {
              setUnbindReason('')
              setUnbindOpen(true)
            },
          },
        ]
      : []),
  ]

  return (
    <div
      className="ud-glass"
      style={{
        borderRadius: 16,
        padding: '20px 24px',
        display: 'flex',
        flexDirection: 'column',
        gap: 14,
        marginBottom: 16,
      }}
    >
      <div style={{ minWidth: 0 }}>
        <Space size={10} wrap align="center">
          <Typography.Title level={3} className="ud-page-title" style={{ margin: 0, fontWeight: 700, fontSize: 18, lineHeight: '26px' }}>
            {app.name}
          </Typography.Title>
          {activeEnvLabel ? (
            <StatusPill tone={environmentTone(activeEnvLabel, activeEnvMeta?.is_production)} dot={false}>
              {activeEnvLabel}
            </StatusPill>
          ) : null}
          {isNonDeploymentWorkload ? (
            <Tag
              color={workloadKind === 'CronJob' ? 'gold' : workloadKind === 'StatefulSet' ? 'geekblue' : 'purple'}
              style={{ marginInlineEnd: 0 }}
              data-testid="workload-kind-tag"
            >
              {workloadKind}
            </Tag>
          ) : null}
          {isHostEnv ? (
            <StatusPill tone="neutral" dot={false}>
              Docker 主机
            </StatusPill>
          ) : (
            namespaces.map((ns) => (
              <StatusPill key={ns} tone="neutral" dot={false}>
                ns: {ns}
              </StatusPill>
            ))
          )}
          {branch ? (
            <StatusPill tone="neutral" icon={<BranchesOutlined />}>
              {branch}
            </StatusPill>
          ) : null}
          {activeEnvMeta?.is_frozen ? (
            <Tooltip title={activeEnvMeta.freeze_reason || '当前环境处于变更封网期'}>
              <StatusPill tone="warning">已封网</StatusPill>
            </Tooltip>
          ) : null}
          {isTakeoverRegistered ? (
            <Tooltip title="该应用由存量导入登记，GitOps 资源由 ArgoCD 持续同步">
              <StatusPill tone="neutral">存量纳管</StatusPill>
            </Tooltip>
          ) : null}
          {isTakeoverRolledBack ? (
            <Tooltip title="接管已回滚（ArgoCD 与模板仓文件已清理），可正常编辑发布或删除释放应用名">
              <StatusPill tone="neutral">已回滚</StatusPill>
            </Tooltip>
          ) : null}
          {argocd?.health ? (
            <StatusPill tone={argoTone('health', argocd.health)}>{argocd.health}</StatusPill>
          ) : null}
          {argocd?.sync ? (
            <StatusPill tone={argoTone('sync', argocd.sync)}>{argocd.sync}</StatusPill>
          ) : null}
        </Space>
        {latestDeployment ? (
          <Space
            size={12}
            wrap
            split={<span style={{ color: 'var(--ud-border)', margin: '0 2px' }}>|</span>}
            style={{ marginTop: 12, display: 'flex', alignItems: 'center', lineHeight: '22px' }}
          >
            <Typography.Text type="secondary" style={{ fontSize: 13 }}>
              镜像{' '}
              <Typography.Text className="ud-mono" style={{ fontSize: 13, fontWeight: 500 }}>
                {latestDeployment.image_tag}
              </Typography.Text>
            </Typography.Text>
            {dataStale ? (
              <StatusPill tone="warning" title="正在切换环境，以下为上一环境的最近部署">
                更新中
              </StatusPill>
            ) : null}
            <Typography.Text type="secondary" style={{ fontSize: 13 }}>
              最近发布{' '}
              <RelativeTime
                value={latestDeployment.finished_at ?? latestDeployment.started_at ?? latestDeployment.created_at}
              />
              {' · '}
              {latestDeployment.operator}
            </Typography.Text>
            {commitSha ? (
              <Typography.Text type="secondary" style={{ fontSize: 13 }}>
                Commit{' '}
                {commitUrl ? (
                  <a href={commitUrl} target="_blank" rel="noreferrer">
                    <Typography.Text className="ud-mono" style={{ fontSize: 12.5 }} code>
                      {commitSha.slice(0, 7)}
                    </Typography.Text>
                  </a>
                ) : (
                  <Typography.Text className="ud-mono" style={{ fontSize: 12.5 }} code>
                    {commitSha.slice(0, 7)}
                  </Typography.Text>
                )}
              </Typography.Text>
            ) : null}
          </Space>
        ) : null}
        {!isHostEnv && (services.length > 0 || ingresses.length > 0) ? (
          <Space
            size={10}
            wrap
            data-testid="access-entrypoints"
            style={{ marginTop: 10, display: 'flex', alignItems: 'center' }}
          >
            <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
              <GlobalOutlined style={{ marginRight: 5 }} />
              访问入口：
            </Typography.Text>
            {services.map((svc) => {
              const internalEndpoint = `${svc.service_name}.${primaryNamespace}.svc:${svc.port}`
              return (
                <Tag
                  key={`${svc.service_name}-${svc.port}`}
                  style={{
                    marginInlineEnd: 0,
                    padding: '3px 10px',
                    borderRadius: 6,
                    display: 'inline-flex',
                    alignItems: 'center',
                    gap: 6,
                    lineHeight: '20px',
                  }}
                >
                  <span style={{ color: 'var(--ud-text-secondary)', fontSize: 12 }}>集群内</span>
                  <Typography.Text
                    className="ud-mono"
                    style={{ fontSize: 12.5 }}
                    copyable={{ text: internalEndpoint }}
                  >
                    {internalEndpoint}
                  </Typography.Text>
                </Tag>
              )
            })}
            {ingresses.map((ing) => {
              const scheme = ing.tls ? 'https' : 'http'
              const path = ing.path && ing.path !== '/' ? ing.path : ''
              const url = `${scheme}://${ing.host}${path}`
              return (
                <Tag
                  key={`${ing.ingress_name}-${ing.host}-${ing.path}`}
                  style={{
                    marginInlineEnd: 0,
                    padding: '3px 10px',
                    borderRadius: 6,
                    display: 'inline-flex',
                    alignItems: 'center',
                    gap: 6,
                    lineHeight: '20px',
                    background: 'color-mix(in srgb, var(--ud-primary) 8%, transparent)',
                    borderColor: 'color-mix(in srgb, var(--ud-primary) 26%, transparent)',
                  }}
                >
                  <span style={{ color: ui.textSecondary, fontSize: 12 }}>外部域名</span>
                  <a
                    href={url}
                    target="_blank"
                    rel="noreferrer"
                    className="ud-mono"
                    style={{ fontSize: 12.5, color: ui.primaryText, fontWeight: 500 }}
                  >
                    {url}
                  </a>
                </Tag>
              )
            })}
            {(services.some((s) => s.source === 'live_k8s') ||
              ingresses.some((i) => i.source === 'live_k8s')) && (
              <Tooltip title="该访问入口来自目标 K8s 集群实时只读发现，尚未写入 GitOps 清单目录（避免影响现网流量）。如需纳入平台 GitOps 统一管理，可前往「配置与密钥 → 部署清单 (YAML)」点击「从集群补录 Service/Ingress」。">
                <Tag
                  style={{
                    marginInlineEnd: 0,
                    fontSize: 11.5,
                    color: 'var(--ud-text-secondary)',
                    borderStyle: 'dashed',
                    background: 'transparent',
                    cursor: 'help',
                  }}
                >
                  集群只读发现（未入 GitOps）
                </Tag>
              </Tooltip>
            )}
          </Space>
        ) : null}
      </div>
      <div
        style={{
          paddingTop: 14,
          borderTop: '1px solid var(--ud-border-soft)',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: '8px 16px',
        }}
      >
        <Space size={8} wrap align="center">
          {!deployPerm.allowed ? (
            <DisabledWithReason reason={deployPerm.reason}>
              <Button
                type="primary"
                icon={
                  <span aria-hidden="true">
                    <RocketOutlined />
                  </span>
                }
                disabled
              >
                发布
              </Button>
            </DisabledWithReason>
          ) : (
            <Button
              type="primary"
              icon={
                <span aria-hidden="true">
                  <RocketOutlined />
                </span>
              }
              onClick={() => {
                if (onOpenPublish) {
                  onOpenPublish()
                  return
                }
                if (isHostEnv && onOpenPipeline) {
                  onOpenPipeline()
                  return
                }
                const sp = new URLSearchParams({ application: app.id })
                if (environmentId) sp.set('env', environmentId)
                navigate(`/deployments?${sp.toString()}`)
              }}
            >
              发布
            </Button>
          )}
          {canPromote && (
            <Tooltip title="将当前环境已验证的镜像直接发布到其他环境（如 dev → uat），跳过重新构建">
              <Button
                icon={<SendOutlined />}
                data-testid="header-promote-btn"
                onClick={() => {
                  promoteForm.resetFields()
                  if (defaultPromoteTargetId) {
                    promoteForm.setFieldValue('target_environment_id', defaultPromoteTargetId)
                  }
                  setPromoteProdConfirmed(false)
                  setPromoteCrossRegistry(false)
                  setPromoteOpen(true)
                }}
              >
                晋升
              </Button>
            </Tooltip>
          )}
          {isSleeping && (
            !scalePerm.allowed ? (
              <DisabledWithReason reason={scalePerm.reason}>
                <Button icon={<PlayCircleOutlined />} disabled>
                  恢复运行
                </Button>
              </DisabledWithReason>
            ) : (
              <Button
                icon={<PlayCircleOutlined />}
                data-testid="header-wake-btn"
                onClick={() => {
                  setScaleReason('')
                  setScaleModalAction('wake')
                }}
              >
                恢复运行
              </Button>
            )
          )}
          {!isHostEnv && (onOpenRuntimeConfig || activeEnvId) ? (
            <span
              aria-hidden="true"
              style={{
                display: 'inline-block',
                width: 1,
                height: 18,
                background: 'var(--ud-border)',
                marginInline: 2,
              }}
            />
          ) : null}
          {!isHostEnv && onOpenRuntimeConfig && (
            !editConfigPerm.allowed ? (
              <DisabledWithReason reason={editConfigPerm.reason}>
                <Button icon={<SettingOutlined />} disabled>
                  运行配置
                </Button>
              </DisabledWithReason>
            ) : (
              <Button icon={<SettingOutlined />} onClick={onOpenRuntimeConfig}>
                运行配置
              </Button>
            )
          )}
          {isCronJob && activeEnvId && (
            !deployPerm.allowed ? (
              <DisabledWithReason reason={deployPerm.reason}>
                <Button icon={<ThunderboltOutlined />} disabled data-testid="trigger-cronjob-btn">
                  立即触发一次 Job
                </Button>
              </DisabledWithReason>
            ) : (
              <Tooltip title="基于当前 CronJob 模板立即创建并运行一个一次性 Kubernetes Job">
                <Button
                  icon={<ThunderboltOutlined />}
                  data-testid="trigger-cronjob-btn"
                  loading={triggerCronJobMutation.isPending}
                  onClick={() => triggerCronJobMutation.mutate()}
                >
                  立即触发一次 Job
                </Button>
              </Tooltip>
            )
          )}
          {!isHostEnv && activeEnvId && (
            !restartPerm.allowed ? (
              <DisabledWithReason reason={restartPerm.reason}>
                <Button icon={<SyncOutlined />} disabled>
                  滚动重启
                </Button>
              </DisabledWithReason>
            ) : (
              <Tooltip
                title={
                  requiresRestartApproval
                    ? '生产/审批环境将生成滚动重启审批单'
                    : '更新 restartedAt 时间戳安全滚动重建当前环境 Pod'
                }
              >
                <Button
                  icon={<SyncOutlined />}
                  onClick={() => {
                    setRestartReason('')
                    setRestartOpen(true)
                  }}
                >
                  滚动重启
                </Button>
              </Tooltip>
            )
          )}
        </Space>

        <Space size={8} wrap align="center">
          {!isCompactActions && (
            <Button icon={<FileTextOutlined />} onClick={onOpenLogs}>
              {isHostEnv ? 'Docker 日志' : '日志'}
            </Button>
          )}
          <ApplicationEditor
            app={app}
            environmentId={environmentId}
            environmentName={environmentName}
            onOpenDeploymentConfig={onOpenDeploymentConfig}
            onOpenRuntimeConfig={onOpenRuntimeConfig}
            hideTrigger
            externalOpen={editAppOpen}
            onExternalOpenChange={setEditAppOpen}
          />
          <Dropdown menu={{ items: moreItems }} trigger={['click']} placement="bottomRight">
            <Button aria-label="更多操作">
              更多 <DownOutlined style={{ fontSize: 11, marginInlineStart: 2 }} />
            </Button>
          </Dropdown>
        </Space>
      </div>

      <Modal
        title={`一键滚动重启 · ${activeEnvLabel || app.name}`}
        open={restartOpen}
        width={520}
        confirmLoading={restartMutation.isPending}
        okText={requiresRestartApproval ? '提交滚动重启审批' : '确认滚动重启'}
        cancelText="取消"
        onCancel={() => {
          if (!restartMutation.isPending) setRestartOpen(false)
        }}
        onOk={() => restartMutation.mutate()}
        destroyOnHidden
      >
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          {requiresRestartApproval ? (
            <Alert
              type="warning"
              showIcon
              message={`目标环境「${activeEnvLabel ?? '生产环境'}」已启用变更审批门禁`}
              description="提交后将生成「滚动重启审批单（change_type = restart）」，审批通过后自动写入 kubectl.kubernetes.io/restartedAt 并由 ArgoCD 触发零停机分批滚动重启。"
            />
          ) : (
            <Alert
              type="info"
              showIcon
              message="安全分批滚动重建"
              description="将在 GitOps 配置仓更新 kubectl.kubernetes.io/restartedAt 时间戳并触发 ArgoCD 同步，按 Deployment 滚动升级策略逐批拉起新 Pod。"
            />
          )}
          <div>
            <Typography.Text style={{ fontSize: 12.5, display: 'block', marginBottom: 6 }}>
              重启原因说明（可选）
            </Typography.Text>
            <Input.TextArea
              aria-label="滚动重启原因"
              rows={2}
              maxLength={200}
              value={restartReason}
              onChange={(e) => setRestartReason(e.target.value)}
              placeholder="如：刷新外部配置缓存或清理连接池状态"
            />
          </div>
        </Space>
      </Modal>
      <Modal
        title={
          scaleModalAction === 'sleep'
            ? `休眠停机 · ${activeEnvLabel || app.name}`
            : `恢复运行 · ${activeEnvLabel || app.name}`
        }
        open={scaleModalAction !== null}
        width={520}
        confirmLoading={scaleMutation.isPending}
        okText={scaleModalAction === 'sleep' ? '确认休眠停机' : `确认恢复至 ${lastNonzeroReplicas} 副本`}
        okButtonProps={scaleModalAction === 'sleep' ? { danger: true } : undefined}
        cancelText="取消"
        onCancel={() => {
          if (!scaleMutation.isPending) setScaleModalAction(null)
        }}
        onOk={() => {
          if (scaleModalAction) scaleMutation.mutate(scaleModalAction)
        }}
        destroyOnHidden
      >
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          {scaleModalAction === 'sleep' ? (
            <Alert
              type="warning"
              showIcon
              message={`将把「${activeEnvLabel ?? ''}」环境副本数缩容至 0（当前副本：${desiredReplicas ?? 1}）`}
              description="系统会自动记住当前非零副本数，后续可随时点击「恢复运行」一键按原副本数拉起，节省非生产集群计算资源。"
            />
          ) : (
            <Alert
              type="info"
              showIcon
              message={`将把「${activeEnvLabel ?? ''}」环境从休眠态恢复为 ${lastNonzeroReplicas} 副本`}
              description="将恢复 GitOps 期望副本数并由 ArgoCD 自动拉起业务 Pod。"
            />
          )}
          <div>
            <Typography.Text style={{ fontSize: 12.5, display: 'block', marginBottom: 6 }}>
              操作原因（可选）
            </Typography.Text>
            <Input.TextArea
              rows={2}
              maxLength={200}
              value={scaleReason}
              onChange={(e) => setScaleReason(e.target.value)}
              placeholder={
                scaleModalAction === 'sleep'
                  ? '如：夜间/周末释放测试集群资源'
                  : '如：回归测试前恢复环境实例'
              }
            />
          </div>
        </Space>
      </Modal>

      <Modal
        title={`解绑此环境 · ${activeEnvLabel || app.name}`}
        open={unbindOpen}
        width={540}
        confirmLoading={unbindMutation.isPending}
        okText="确认解绑此环境"
        okButtonProps={{ danger: true }}
        cancelText="取消"
        onCancel={() => {
          if (!unbindMutation.isPending) setUnbindOpen(false)
        }}
        onOk={() => unbindMutation.mutate()}
        destroyOnHidden
      >
        <Space direction="vertical" size={12} style={{ width: '100%' }}>
          <Alert
            type="warning"
            showIcon
            message="安全非级联解绑策略（100% 保留集群业务 Pod）"
            description={`确认后将仅解除应用「${app.name}」在环境「${activeEnvLabel ?? ''}」的平台纳管（非级联摘除该环境 ArgoCD Application 并清理配置仓 envs/${activeEnvLabel || '<env>'}/${app.name}/），100% 保留集群中正在运行的业务 Pod，且绝不影响该应用在其他环境的绑定与配置。`}
          />
          <div>
            <Typography.Text style={{ fontSize: 12.5, display: 'block', marginBottom: 6 }}>
              解绑说明（可选）
            </Typography.Text>
            <Input.TextArea
              rows={2}
              maxLength={200}
              value={unbindReason}
              onChange={(e) => setUnbindReason(e.target.value)}
              placeholder="如：该废弃测试环境不再需要平台纳管"
            />
          </div>
        </Space>
      </Modal>

      <Modal
        title="安全回滚确认"
        open={rollbackOpen}
        width="min(680px, 94vw)"
        confirmLoading={rollbackMutation.isPending}
        onOk={() =>
          rollbackForm
            .validateFields()
            .then(({ reason }) =>
              rollbackMutation.mutateAsync({
                targetId: selectedRollbackTarget!.id,
                reason: reason || '-',
                mode: rollbackMode,
              }),
            )
            .then(() => setRollbackOpen(false))
            .catch(() => undefined)
        }
        onCancel={() => setRollbackOpen(false)}
        okText="确认回滚"
        okButtonProps={{ danger: true, disabled: !selectedRollbackTarget }}
        cancelText="取消"
        destroyOnHidden
      >
        {selectedRollbackTarget && (
          <Space direction="vertical" size={14} style={{ width: '100%' }}>
            <div
              data-testid="rollback-version-compare"
              style={{
                display: 'grid',
                gridTemplateColumns: 'minmax(0, 1fr) auto minmax(0, 1fr)',
                alignItems: 'center',
                gap: 10,
                padding: '12px 14px',
                borderRadius: 10,
                border: '1px solid var(--ud-border)',
                background: 'var(--ud-bg-faint)',
              }}
            >
              <div style={{ minWidth: 0 }}>
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block' }}>
                  当前线上版本
                </Typography.Text>
                <Typography.Text strong className="ud-mono" style={{ fontSize: 13 }} ellipsis>
                  {latestDeployment?.image_tag ?? '—'}
                </Typography.Text>
                {latestDeployment && (
                  <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 2 }}>
                    {latestDeployment.operator} · {dayjs(latestDeployment.created_at).format('MM-DD HH:mm')}
                  </Typography.Text>
                )}
              </div>
              <ArrowRightOutlined style={{ color: 'var(--ud-primary)', fontSize: 15 }} aria-hidden="true" />
              <div style={{ minWidth: 0 }}>
                <Typography.Text style={{ fontSize: 12, display: 'block', color: 'var(--ud-success)', fontWeight: 600 }}>
                  回滚目标版本
                </Typography.Text>
                <Typography.Text strong className="ud-mono" style={{ fontSize: 13 }} ellipsis>
                  {selectedRollbackTarget.image_tag}
                </Typography.Text>
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 2 }}>
                  {selectedRollbackTarget.operator} · {dayjs(selectedRollbackTarget.created_at).format('MM-DD HH:mm')}
                </Typography.Text>
              </div>
            </div>

            {rollbackCandidates.length > 1 && (
              <div>
                <Typography.Text style={{ fontSize: 12.5, display: 'block', marginBottom: 6 }}>
                  选择历史稳定版本
                </Typography.Text>
                <Select
                  style={{ width: '100%' }}
                  value={selectedRollbackTarget.id}
                  onChange={setRollbackTargetId}
                  options={rollbackCandidates.map((item, idx) => ({
                    value: item.id,
                    label: `${item.image_tag}${idx === 0 ? '（推荐 · 上一稳定版）' : ''} · ${item.operator} · ${dayjs(item.created_at).format('MM-DD HH:mm')}`,
                  }))}
                />
              </div>
            )}

            <RollbackPreviewPanel
              deploymentId={selectedRollbackTarget.id}
              mode={rollbackMode}
              onModeChange={setRollbackMode}
              gitCommitSha={selectedRollbackTarget.git_commit_sha}
            />

            <Form form={rollbackForm} layout="vertical">
              <Form.Item name="reason" label="回滚原因" rules={[{ required: true, message: '请填写回滚原因' }]}>
                <Input.TextArea rows={2} maxLength={200} placeholder="将记录到发布历史，例如：新版本接口报错，回退至上一稳定版" />
              </Form.Item>
            </Form>
          </Space>
        )}
      </Modal>

      <Modal
        title={
          <Space size={8}>
            <SendOutlined style={{ color: ui.primaryText }} />
            <span>环境晋升（{environmentName || '当前环境'} → 目标环境）</span>
          </Space>
        }
        open={promoteOpen}
        width="min(620px, 94vw)"
        confirmLoading={promoteMutation.isPending}
        okText="确认晋升"
        cancelText="取消"
        okButtonProps={{
          disabled: !selectedPromoteEnvId || (!!selectedPromoteEnv?.is_production && !promoteProdConfirmed),
        }}
        onCancel={() => {
          if (!promoteMutation.isPending) setPromoteOpen(false)
        }}
        onOk={() => {
          void promoteForm
            .validateFields()
            .then((vals) => {
              promoteMutation.mutate({
                body: {
                  target_environment_id: vals.target_environment_id,
                  description: vals.description?.trim() || undefined,
                  ...(promoteCrossRegistry ? { auto_sync_image: true } : {}),
                },
              })
            })
            .catch(() => undefined)
        }}
        destroyOnHidden
      >
        {latestDeployment && (
          <Space direction="vertical" size={14} style={{ width: '100%' }}>
            <div
              style={{
                padding: '10px 12px',
                borderRadius: 10,
                border: '1px solid var(--ud-border)',
                background: 'var(--ud-bg-faint)',
                display: 'flex',
                flexDirection: 'column',
                gap: 4,
              }}
            >
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                将直接复用当前环境已验证通过的镜像（无需重新构建）
              </Typography.Text>
              <Space wrap size={8}>
                <Tag color="blue" style={{ marginInlineEnd: 0 }}>
                  来源：{environmentName || latestDeployment.environment?.name || '当前环境'}
                </Tag>
                <Typography.Text strong className="ud-mono">
                  {latestDeployment.image_tag}
                </Typography.Text>
                {latestDeployment.image_digest && (
                  <Typography.Text type="secondary" code style={{ fontSize: 12 }}>
                    {latestDeployment.image_digest.slice(0, 19)}…
                  </Typography.Text>
                )}
              </Space>
            </div>

            <Form form={promoteForm} layout="vertical">
              <Form.Item
                name="target_environment_id"
                label="目标环境"
                rules={[{ required: true, message: '请选择要晋升到的目标环境' }]}
                extra="前端项目若在构建期写死了环境域名，请切到目标环境重新构建而非直接晋升。"
              >
                <Select
                  showSearch
                  optionFilterProp="label"
                  placeholder="选择目标环境（如 uat / prod）"
                  options={promoteTargetEnvs.map((env) => ({
                    value: env.id,
                    label: env.is_production ? `${env.name}（生产）` : env.name,
                  }))}
                />
              </Form.Item>
              <PromotePreviewPanel
                deploymentId={latestDeployment.id}
                targetEnvironmentId={selectedPromoteEnvId}
                onCrossRegistryDetected={setPromoteCrossRegistry}
              />
              <Form.Item name="description" label="发布说明（可选）" style={{ marginTop: 12, marginBottom: 0 }}>
                <Input.TextArea
                  rows={2}
                  maxLength={200}
                  placeholder={`留空自动记录：由 ${environmentName || '当前环境'} 晋升 ${latestDeployment.image_tag}`}
                />
              </Form.Item>
            </Form>

            {selectedPromoteEnv?.is_production && (
              <>
                <Alert
                  type="warning"
                  showIcon
                  message={`目标环境「${selectedPromoteEnv.name}」为生产环境`}
                  description="若已开启发布审批，提交后将进入审批流，审批通过后执行发布。"
                />
                <Checkbox
                  checked={promoteProdConfirmed}
                  onChange={(e) => setPromoteProdConfirmed(e.target.checked)}
                >
                  我已核对镜像版本无误，确认晋升到生产环境（{selectedPromoteEnv.name}）
                </Checkbox>
              </>
            )}
          </Space>
        )}
      </Modal>

      <WorkloadChangeConfirmModal
        open={promoteWorkloadDetail !== null}
        detail={promoteWorkloadDetail}
        loading={promoteMutation.isPending}
        onCancel={() => {
          setPromoteWorkloadDetail(null)
          setPendingPromoteBody(null)
        }}
        onConfirm={() => {
          if (!pendingPromoteBody) return
          const body = pendingPromoteBody
          setPromoteWorkloadDetail(null)
          setPendingPromoteBody(null)
          promoteMutation.mutate({ body, force: true })
        }}
      />
    </div>
  )
}
