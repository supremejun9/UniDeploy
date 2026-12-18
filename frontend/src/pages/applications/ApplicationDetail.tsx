import { useEffect, useMemo, useState, type ReactNode } from 'react'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import DeploymentReleaseList from './DeploymentReleaseList'
import DetailHeader from './DetailHeader'
import GitOpsHealthBanner from './GitOpsHealthBanner'
import GitOpsSourceCard from './GitOpsSourceCard'
import BuildConfigPanel from './BuildConfigPanel'
import ExpectedVsActualCard from './ExpectedVsActualCard'
import OnboardEnvironmentModal from './OnboardEnvironmentModal'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import axios from 'axios'
import { Alert, Badge, Button, Dropdown, Modal, Skeleton, Space, Typography, message } from 'antd'
import { PlusOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import { getApplication, getApplicationRuntimeConfig, getApplicationValues } from '../../api/applications'
import { getDeploymentStatus, listDeployments, syncDeployment } from '../../api/deployments'
import { listApplicationPods } from '../../api/pods'
import { listEnvironments } from '../../api/environments'
import { usePlatformFeatures } from '../../api/features'
import { extractErrorMessage } from '../../api/client'
import PipelinePanel from '../../components/pipeline/PipelinePanel'
import ApplicationArtifacts from '../../components/artifact/ApplicationArtifacts'
import PodsPanel from '../../components/pod/PodsPanel'
import MemberPanel from '../../components/applications/MemberPanel'
import RecentDeploymentsCard from './RecentDeploymentsCard'
import GlassCard from '../../components/ui/GlassCard'
import { colors } from '../../theme/tokens'
import type { Application } from '../../types/application'
import type { ApplicationRuntimeConfig, DeploymentConfig } from '../../types/application'
import type { Environment } from '../../types/environment'
import {
  extractExpectedImageTag,
  resolveEnvironmentBinding,
  type ApplicationEnvironmentBinding,
} from '../../utils/applicationBinding'
import type { DeploymentRecord } from '../../types/deployment'
import type { PodSummary } from '../../types/pod'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import { Tooltip } from 'antd'

export default function ApplicationDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const storedPermissions = useAuthStore((s) => s.permissions)
  const features = usePlatformFeatures()
  // 部署配置面板的未保存草稿标记：切环境/切 tab 会卸载面板，先确认避免静默丢失
  const [deployDraftDirty, setDeployDraftDirty] = useState(false)
  const [buildDraftDirty, setBuildDraftDirty] = useState(false)
  // 已接入环境本地兜底（显式接入成功后在 appQuery 回刷完成前立即稳定展示新 tab）
  const [extraEnvIds, setExtraEnvIds] = useState<string[]>([])
  // 环境接入弹窗目标环境：先做集群同名存量负载探测，再决定初始化接入或引导走接管工作台
  const [onboardTargetEnv, setOnboardTargetEnv] = useState<Environment | null>(null)
  // 跨应用跳转（/applications/:id1 → :id2）时重置应用局部状态，避免上一个应用的草稿标记或预接入环境串味
  useEffect(() => {
    setExtraEnvIds([])
    setDeployDraftDirty(false)
    setBuildDraftDirty(false)
    setOnboardTargetEnv(null)
  }, [id])
  // tab 进 URL（spec 4.4）：默认 tab 不占参数，URL 保持干净；环境进 ?env=（仅非默认环境时写入）
  const [searchParams, setSearchParams] = useSearchParams()
  // 非法 ?tab= 值兜底回默认页，避免 Tabs 无选中项主区空白
  const validTabs = features.artifacts_enabled
    ? ['overview', 'deployments', 'pipeline', 'buildconf', 'deployconf', 'pods', 'artifacts', 'members']
    : ['overview', 'deployments', 'pipeline', 'buildconf', 'deployconf', 'pods', 'members']
  const rawTab = searchParams.get('tab') ?? 'overview'
  const tab = validTabs.includes(rawTab) ? rawTab : 'overview'

  const appQuery = useQuery({
    queryKey: ['application', id],
    queryFn: () => getApplication(id!),
    enabled: !!id,
    refetchInterval: (query) => query.state.data?.takeover?.status === 'registered' ? 30000 : false,
  })
  const app = appQuery.data

  // 集群实际运行态：页头横幅、Pods Tab 徽标、基本信息 RuntimeConfigCard 三处共用（react-query 同 key 去重）；
  // 运行态无 SSE 主题，60s 轮询即主刷新路径
  const runtimeQuery = useQuery({
    queryKey: ['application-runtime-config', id],
    queryFn: () => getApplicationRuntimeConfig(id!),
    enabled: !!id,
    refetchInterval: 60000,
  })

  // 环境列表：取 ArgoCD 控制台地址（在 ArgoCD 中打开 / ArgoCD 应用跳转）
  const environmentsQuery = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
  })

  const requestedEnv = searchParams.get('env') ?? ''

  // 环境选项卡数据源：四路合并（部署位置 / 集群运行态 / GitOps与接管绑定 / 用户主动预接入环境），
  // 不再依赖部署记录列表（deploymentsQuery 后续按 activeEnvId 服务端过滤）；
  // 名称以 locations/runtime 行为准，缺名称时回退环境字典或环境 ID
  const envTabs = useMemo(() => {
    const names = new Map<string, string>()
    const order: string[] = []
    // 环境字典兜底名称：仅存在于 GitOps/接管绑定、缺少 locations/runtime 行时避免显示原始 env ID
    const envNamesById = new Map((environmentsQuery.data ?? []).map((e) => [e.id, e.name]))
    const push = (envId?: string | null, name?: string | null) => {
      if (!envId) return
      if (!names.has(envId)) {
        order.push(envId)
        names.set(envId, name || '')
      } else if (name && !names.get(envId)) {
        names.set(envId, name)
      }
    }
    for (const l of app?.deployment_locations ?? []) push(l.environment_id, l.environment_name)
    for (const r of runtimeQuery.data ?? []) push(r.environment_id, r.environment_name)
    for (const b of app?.gitops_bindings ?? []) push(b.environment_id)
    push(app?.gitops?.environment_id)
    push(app?.takeover?.environment_id)
    for (const extraId of extraEnvIds) {
      if (envNamesById.has(extraId)) push(extraId, envNamesById.get(extraId))
    }
    if (requestedEnv && envNamesById.has(requestedEnv)) {
      push(requestedEnv, envNamesById.get(requestedEnv))
    }
    return order.map((envId) => ({
      id: envId,
      name: names.get(envId) || envNamesById.get(envId) || envId,
    }))
  }, [app, runtimeQuery.data, environmentsQuery.data, extraEnvIds, requestedEnv])

  const availableEnvsToAdd = useMemo(
    () => (environmentsQuery.data ?? []).filter((e) => !envTabs.some((t) => t.id === e.id)),
    [environmentsQuery.data, envTabs],
  )

  // 默认环境口径固定为部署位置首项（其次接管/毕业绑定），不随 runtime 先到后到的合并顺序漂移
  const defaultEnvId = useMemo(
    () =>
      app?.deployment_locations?.[0]?.environment_id ||
      app?.takeover?.environment_id ||
      app?.gitops?.environment_id ||
      app?.gitops_bindings?.[0]?.environment_id ||
      envTabs[0]?.id,
    [app, envTabs],
  )

  const activeEnvId = envTabs.some((e) => e.id === requestedEnv) ? requestedEnv : defaultEnvId

  // 当前环境的运行态：跨环境接管时接管与毕业绑定分属两环境
  const envRows = useMemo(
    () => (runtimeQuery.data ?? []).filter((r) => r.environment_id === activeEnvId),
    [runtimeQuery.data, activeEnvId],
  )
  const envBinding = resolveEnvironmentBinding(app, activeEnvId)

  // 本环境 GitOps 期望配置：对比表「期望」列的数据源，与集群实读分开。
  // 读取失败（如该环境尚未生成 values）时静默回退应用级快照，不阻断运行态展示
  const valuesQuery = useQuery({
    queryKey: ['application-values', user?.id, id, activeEnvId ?? ''],
    queryFn: () => getApplicationValues(id!, activeEnvId!),
    enabled: !!id && !!activeEnvId,
    refetchOnWindowFocus: false,
    retry: false,
  })
  // 404/409 = 该环境未绑定模板或 values 未生成（业务性缺失），与网络/服务端故障区分开
  const valuesUnbound =
    valuesQuery.isError &&
    axios.isAxiosError(valuesQuery.error) &&
    [404, 409].includes(valuesQuery.error.response?.status ?? 0)

  // 部署记录按当前环境服务端分页拉取：避免前端 page_size 截断导致环境旧记录挤出；
  // queryKey 加 activeEnvId 保证跨环境切换时缓存隔离；存在活跃记录时 3s 轮询
  const deploymentsQuery = useQuery({
    queryKey: ['application-detail-deployments', id, activeEnvId ?? 'all'],
    queryFn: () =>
      listDeployments({
        application_id: id,
        ...(activeEnvId ? { environment_id: activeEnvId } : {}),
        page: 1,
        page_size: 10,
      }),
    // 等应用数据就绪再发起：多环境应用避免先拉全量；无任何环境的边缘应用仍可加载全部记录
    enabled: !!id && !!app,
    // 切环境换 queryKey 时保留上一环境数据，避免页头镜像/健康徽标、最近部署
    // 与部署历史在请求返回前闪空；操作类（同步）在占位期禁用，防止误操作旧环境
    placeholderData: keepPreviousData,
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some((r) => r.status === 'pending' || r.status === 'running')
      return hasActive ? 3000 : false
    },
  })

  // 集群 Pod 列表：告警横幅点名异常 Pod（CrashLoopBackOff 等）与对比表实际镜像；60s 轮询对齐运行态刷新
  const podsQuery = useQuery({
    queryKey: ['application-detail-pods', id],
    queryFn: () => listApplicationPods(id!),
    enabled: !!id,
    refetchInterval: 60000,
  })

  const envDeployments = deploymentsQuery.data?.items ?? []
  const envLatestDeployment = envDeployments[0] ?? null
  // R5 占位窗口：切环境换 key 时这里仍是上一环境数据，展示需标注陈旧，操作需禁用
  const deploymentsStale = deploymentsQuery.isPlaceholderData

  // 告警横幅只点名当前环境的异常 Pod，无本环境运行态时不传 pods 避免跨环境误报
  const envPods = useMemo(() => {
    if (envRows.length === 0) return undefined
    const envName = envRows[0]?.environment_name
    const all = podsQuery.data ?? []
    return envName ? all.filter((p) => p.environment === envName) : all
  }, [envRows, podsQuery.data])

  // ArgoCD Live 状态（health/sync）：按本环境最近部署记录查询；queryKey 加 activeEnvId 缓存隔离
  const argocdStatusQuery = useQuery({
    queryKey: ['application-argocd-status', activeEnvId ?? 'all', envLatestDeployment?.id],
    queryFn: () => getDeploymentStatus(envLatestDeployment!.id),
    // 占位期 dep id 属于上一环境，不能按它拉 ArgoCD 状态（否则徽标误标新环境）
    enabled: !!envLatestDeployment?.id && !deploymentsStale,
    refetchInterval: 30000,
  })

  // 切 tab/环境时保留对方参数，不整表覆盖 URL；环境切换用 replace，
  // 避免返回键在环境之间逐级后退
  const updateParams = (mutate: (p: URLSearchParams) => void, opts?: { replace?: boolean }) =>
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      mutate(next)
      return next
    }, opts)
  // 离开部署/构建配置（切环境/切 tab/快捷跳转）前确认：面板随 key 卸载，未保存内容会直接丢失
  const confirmDiscardDrafts = (action: () => void) => {
    if (!deployDraftDirty && !buildDraftDirty) {
      action()
      return
    }
    const kinds = [deployDraftDirty ? '部署配置' : '', buildDraftDirty ? '构建配置' : '']
      .filter(Boolean)
      .join('与')
    Modal.confirm({
      title: `有未保存的${kinds}修改`,
      content: '离开当前环境将丢弃未保存的修改，确定继续吗？',
      okText: '放弃并离开',
      cancelText: '继续编辑',
      onOk: () => {
        setDeployDraftDirty(false)
        setBuildDraftDirty(false)
        action()
      },
    })
  }
  // 快捷跳转同样走草稿确认，避免页头「控制台日志」/横幅按钮旁路 dirty guard
  const onOpenLogs = () => confirmDiscardDrafts(() => updateParams((p) => p.set('tab', 'pods')))
  const onOpenArtifacts = () =>
    confirmDiscardDrafts(() => updateParams((p) => p.set('tab', 'artifacts')))
  const onOpenDeployments = () =>
    confirmDiscardDrafts(() => updateParams((p) => p.set('tab', 'deployments')))
  const onSwitchEnv = (envId: string) => {
    if (envId === activeEnvId) return
    confirmDiscardDrafts(() =>
      updateParams((p) => {
        if (envId === defaultEnvId) p.delete('env')
        else p.set('env', envId)
      }, { replace: true }),
    )
  }
  const onSwitchTab = (key: string) => {
    if (key === tab) return
    const apply = () =>
      updateParams((p) => {
        if (key === 'overview') p.delete('tab')
        else p.set('tab', key)
      })
    if (deployDraftDirty || buildDraftDirty) confirmDiscardDrafts(apply)
    else apply()
  }

  // 非法/冗余 ?env= 归一化：默认环境删除参数、非法值替换为默认环境，
  // 避免地址栏与页面状态长期不一致（刷新/分享继续携带脏参数）
  useEffect(() => {
    if (!activeEnvId) return
    const expected = activeEnvId === defaultEnvId ? null : activeEnvId
    const current = searchParams.get('env')
    if (expected === null ? current === null : current === expected) return
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      if (expected === null) next.delete('env')
      else next.set('env', expected)
      return next
    }, { replace: true })
  }, [activeEnvId, defaultEnvId, searchParams, setSearchParams])

  // 重新同步：对本环境最近部署的 ArgoCD Application 触发 sync（仅限在途记录，
  // 终态记录后端 409 拒绝；终态时按钮禁用并提示由 ArgoCD 自动收敛）
  const syncMutation = useMutation({
    mutationFn: () => syncDeployment(envLatestDeployment!.id),
    onSuccess: () => {
      message.success('已触发 ArgoCD 重新同步')
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', id] })
      void queryClient.invalidateQueries({
        queryKey: ['application-detail-deployments', id, activeEnvId ?? 'all'],
      })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })
  const syncDisabled =
    deploymentsQuery.isPlaceholderData ||
    !envLatestDeployment ||
    !['pending', 'running', 'approved'].includes(envLatestDeployment.status)
  const onSync = () => {
    if (!envLatestDeployment) return
    syncMutation.mutate()
  }

  // 本环境绑定的 ArgoCD 控制台 URL：仅当绑定属于当前选中环境时计算（供环境概览 GitOps 卡跳转）
  const envArgocdUrl = useMemo(() => {
    if (!app || !envBinding || envBinding.environment_id !== activeEnvId) return undefined
    const env = (environmentsQuery.data ?? []).find((e) => e.id === activeEnvId)
    if (!env?.argocd_url) return undefined
    const isTakeover = app.takeover?.environment_id === activeEnvId
    const envName = envTabs.find((e) => e.id === activeEnvId)?.name ?? activeEnvId
    const argoAppName = isTakeover
      ? app.takeover!.argocd_application
      : (envBinding.argocd_application ?? `${app.name}-${envName}`)
    return argoAppName
      ? `${env.argocd_url.replace(/\/+$/, '')}/applications/${argoAppName}`
      : undefined
  }, [app, envBinding, activeEnvId, environmentsQuery.data, envTabs])

  // Pods Tab 实时徽标（当前环境）：无运行记录时不展示数字
  const podsBadge = useMemo(() => {
    const live = envRows.filter((r) => !r.not_found && !r.error)
    if (live.length === 0) return null
    const ready = live.reduce((sum, r) => sum + r.ready_replicas, 0)
    const desired = live.reduce((sum, r) => sum + r.desired_replicas, 0)
    return { text: `${ready}/${desired}`, healthy: desired > 0 && ready >= desired }
  }, [envRows])

  if (appQuery.isLoading) {
    return <Skeleton active paragraph={{ rows: 8 }} title />
  }
  if (appQuery.isError && !app) {
    // 错误态（spec 4.4）：可重试可返回，替代裸文案
    return (
      <Alert
        type="error"
        showIcon
        message="应用详情加载失败"
        description="网络异常或服务暂不可用，请稍后重试。"
        action={
          <Space>
            <Button size="small" danger onClick={() => void appQuery.refetch()}>
              重试
            </Button>
            <Button size="small" onClick={() => navigate(-1)}>
              返回
            </Button>
          </Space>
        }
      />
    )
  }
  if (!app) {
    return <Typography.Text type="danger">应用不存在或已删除</Typography.Text>
  }

  // 环境选项卡状态小标签：当前接管环境标「已接管」、其余已绑定环境标「已毕业」（毕业绑定保留在 gitops），普通应用不标
  const takeoverActive = app?.takeover?.status === 'registered'
  const envTagOf = (envId: string): string | null => {
    if (!takeoverActive) return null
    if (app?.takeover?.environment_id === envId) return '已接管'
    if (
      app?.gitops?.environment_id === envId ||
      app?.gitops_bindings?.some((b) => b.environment_id === envId)
    )
      return '已毕业'
    return null
  }

  const graduationAttempt = app.takeover?.status === 'registered' && app.graduation_attempted_at
    ? dayjs(app.graduation_attempted_at)
    : null

  return (
    <div>
      <DetailHeader
        app={app}
        environmentId={activeEnvId}
        environments={environmentsQuery.data}
        argocd={argocdStatusQuery.data?.argocd ?? null}
        argocdUrl={envArgocdUrl}
        latestDeployment={envLatestDeployment}
        dataStale={deploymentsStale}
        onSync={onSync}
        syncing={syncMutation.isPending}
        syncDisabled={syncDisabled}
        onOpenLogs={onOpenLogs}
      />
      {graduationAttempt && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message="自动毕业尚未完成"
          description={graduationAttempt.isValid()
            ? `最近尝试：${graduationAttempt.format('YYYY-MM-DD HH:mm:ss')}。应用仍由原接管任务管理。`
            : '应用仍由原接管任务管理。'}
        />
      )}
      {runtimeQuery.isError && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message="本环境运行态读取失败"
          description="无法获取当前环境的集群运行态，告警横幅与期望/实际对比可能不完整。"
          action={
            <Button size="small" onClick={() => void runtimeQuery.refetch()}>
              重试
            </Button>
          }
        />
      )}
      <GitOpsHealthBanner
        rows={envRows}
        loading={runtimeQuery.isLoading}
        pods={envPods}
        argocdHealth={argocdStatusQuery.data?.argocd?.health ?? null}
        deploymentId={deploymentsStale ? undefined : envLatestDeployment?.id}
        onOpenPods={onOpenLogs}
        onOpenArtifacts={onOpenArtifacts}
        onSync={onSync}
        syncing={syncMutation.isPending}
        syncDisabled={syncDisabled}
      />
      {/* 环境胶囊选项卡（方案2）：胶囊分段 + 运行状态灯 + 接入新环境入口，右侧提示共享范围 */}
      {(envTabs.length > 0 || availableEnvsToAdd.length > 0) && (
        <div className="ud-env-tabbar">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
            {envTabs.length > 0 && (
              <div role="tablist" aria-label="应用环境" className="ud-env-seg">
                {envTabs.map((e) => {
                  const active = e.id === activeEnvId
                  const tag = envTagOf(e.id)
                  const rows = (runtimeQuery.data ?? []).filter((r) => r.environment_id === e.id)
                  const health = envTabHealth(rows)
                  // 生产环境显式标记：优先查部署位置，新预接入环境回退环境字典 is_production
                  const production =
                    app?.deployment_locations?.some((l) => l.environment_id === e.id && l.is_production) ||
                    environmentsQuery.data?.some((env) => env.id === e.id && env.is_production)
                  return (
                    <Tooltip key={e.id} title={health.tip.map((t) => <div key={t}>{t}</div>)} placement="topLeft">
                      <button
                        role="tab"
                        aria-selected={active}
                        aria-label={`${e.name}${production ? '（生产）' : ''}：${health.tip.join('；')}`}
                        onClick={() => onSwitchEnv(e.id)}
                        className={active ? 'ud-env-seg-item is-active' : 'ud-env-seg-item'}
                      >
                        <span className={`ud-env-seg-dot is-${health.state}`} aria-hidden="true" />
                        {production && <span className="ud-env-seg-prod" aria-hidden="true">生产</span>}
                        {e.name}
                        {health.replicas && <span className="ud-env-seg-replicas">{health.replicas}</span>}
                        {tag && (
                          <span aria-hidden="true" className="ud-env-seg-prod is-neutral">
                            {tag}
                          </span>
                        )}
                      </button>
                    </Tooltip>
                  )
                })}
              </div>
            )}
            {availableEnvsToAdd.length > 0 &&
              (takeoverActive ? (
                <Tooltip title="当前环境正在接管中，请先完成毕业或回滚后再接入新环境">
                  <Button size="small" type="dashed" icon={<PlusOutlined />} disabled data-testid="add-env-btn">
                    接入环境
                  </Button>
                </Tooltip>
              ) : (
                <Dropdown
                  trigger={['click']}
                  menu={{
                    items: availableEnvsToAdd.map((env) => ({
                      key: env.id,
                      label: (
                        <Space size={6}>
                          <span>{env.name}</span>
                          {env.is_production && (
                            <span className="ud-env-seg-prod" style={{ fontSize: 11 }}>
                              生产
                            </span>
                          )}
                        </Space>
                      ),
                      onClick: () => {
                        confirmDiscardDrafts(() => {
                          setOnboardTargetEnv(env)
                        })
                      },
                    })),
                  }}
                >
                  <Button size="small" type="dashed" icon={<PlusOutlined />} data-testid="add-env-btn">
                    接入环境
                  </Button>
                </Dropdown>
              ))}
          </div>
          <span className="ud-env-tabbar-hint">
            环境独立：环境概览 / 部署历史 / 构建配置 / 部署配置 / Pods / 流水线按环境隔离；成员管理为应用级共享
          </span>
        </div>
      )}
      {/* 区块选项卡（原型对齐）：环境域 | 分隔线 + 应用级共享分组 */}
      {(() => {
        const items = tabItems({
          app,
          tab,
          envRows,
          envDeployments,
          envLatestDeployment,
          envBinding,
          activeEnvId,
          activeEnvName: envTabs.find((e) => e.id === activeEnvId)?.name,
          podsBadge,
          pods: podsQuery.data,
          envArgocdUrl,
          expectedConfig: valuesQuery.data?.deployment_config ?? null,
          expectedImageTag: extractExpectedImageTag(valuesQuery.data?.content),
          expectedValuesError: valuesQuery.isError,
          expectedValuesUnbound: valuesUnbound,
          runtimeLoading: runtimeQuery.isLoading,
          runtimeUpdatedAt: runtimeQuery.dataUpdatedAt,
          deploymentsLoading: deploymentsQuery.isFetching && !deploymentsQuery.data,
          deploymentsTotal: deploymentsQuery.data?.total,
          deploymentsStale,
          deploymentsError: deploymentsQuery.isError,
          onRetryDeployments: () => void deploymentsQuery.refetch(),
          onOpenDeployments,
          onDeployDraftDirtyChange: setDeployDraftDirty,
          onBuildDraftDirtyChange: setBuildDraftDirty,
          canManageIgnoreFields: hasPerm(user, storedPermissions, PERM.ApplicationsEdit),
          onRefreshIgnoreFields: () => queryClient.invalidateQueries({ queryKey: ['application', id] }),
          artifactsEnabled: features.artifacts_enabled,
        })
        const firstShared = items.findIndex((t) => t.shared)
        // B7 信息架构：环境级 Tab 居左为一级；应用级共享 Tab 收成右侧次要组，
        // 去掉内联「应用级 · 各环境共享」分隔标签（窄屏挤压导致两行标题）
        const envItems = firstShared >= 0 ? items.slice(0, firstShared) : items
        const sharedItems = firstShared >= 0 ? items.slice(firstShared) : []
        return (
          <>
            <div role="tablist" aria-label="详情区块" className="ud-detail-tabbar">
              <div role="presentation" className="ud-detail-tabgroup">
                {envItems.map((t) => {
                  const active = tab === t.key
                  return (
                    <button
                      key={t.key}
                      role="tab"
                      aria-selected={active}
                      onClick={() => onSwitchTab(t.key)}
                      className={active ? 'ud-detail-tab is-active' : 'ud-detail-tab'}
                    >
                      {t.label}
                    </button>
                  )
                })}
              </div>
              {sharedItems.length > 0 && (
                <div
                  role="presentation"
                  aria-label="应用级 · 各环境共享"
                  className="ud-detail-tabgroup is-shared"
                >
                  {sharedItems.map((t) => {
                    const active = tab === t.key
                    return (
                      <button
                        key={t.key}
                        role="tab"
                        aria-selected={active}
                        title="应用级 · 各环境共享"
                        onClick={() => onSwitchTab(t.key)}
                        className={active ? 'ud-detail-tab is-shared is-active' : 'ud-detail-tab is-shared'}
                      >
                        {t.label}
                      </button>
                    )
                  })}
                </div>
              )}
            </div>
            {items.find((t) => t.key === tab)?.children}
          </>
        )
      })()}
      <OnboardEnvironmentModal
        open={!!onboardTargetEnv}
        app={app}
        targetEnv={onboardTargetEnv}
        canBind={hasPerm(user, storedPermissions, PERM.ApplicationsEdit)}
        onClose={() => setOnboardTargetEnv(null)}
        onBound={(envId) => {
          setOnboardTargetEnv(null)
          setExtraEnvIds((prev) => (prev.includes(envId) ? prev : [...prev, envId]))
          updateParams(
            (p) => {
              p.set('env', envId)
            },
            { replace: true },
          )
        }}
        onSwitchExistingEnv={(envId) => {
          setExtraEnvIds((prev) => (prev.includes(envId) ? prev : [...prev, envId]))
          updateParams(
            (p) => {
              p.set('env', envId)
            },
            { replace: true },
          )
        }}
      />
    </div>
  )
}

interface TabItem {
  key: string
  label: ReactNode
  /** 应用级共享：渲染在「应用级 · 各环境共享」分组内 */
  shared?: boolean
  children: ReactNode
}

interface TabItemsInput {
  app: Application
  tab: string
  envRows: ApplicationRuntimeConfig[]
  envDeployments: DeploymentRecord[]
  envLatestDeployment: DeploymentRecord | null
  envBinding: ApplicationEnvironmentBinding | undefined
  activeEnvId?: string
  activeEnvName?: string
  podsBadge: { text: string; healthy: boolean } | null
  pods?: PodSummary[]
  envArgocdUrl?: string
  /** 本环境 GitOps 期望配置（对比表「期望」列） */
  expectedConfig?: DeploymentConfig | null
  /** S9：本环境 Git values.yaml 中的 image.tag */
  expectedImageTag?: string
  /** 本环境 values 读取失败：对比表期望列标「读取失败」，不回退应用级快照比对 */
  expectedValuesError?: boolean
  /** 缺失属业务性（未绑定模板/values 未生成）：顶部提示用中性文案 */
  expectedValuesUnbound?: boolean
  runtimeLoading: boolean
  runtimeUpdatedAt: number
  deploymentsLoading: boolean
  /** 当前环境部署记录总数（用于「展示最近 N 条 / 共 M 条」） */
  deploymentsTotal?: number
  /** 环境切换占位期：记录仍属上一环境，需标注并禁用相关操作 */
  deploymentsStale?: boolean
  /** 部署记录加载失败：展示错误态而非空态 */
  deploymentsError?: boolean
  onRetryDeployments?: () => void
  /** 概览「最近部署」跳转部署历史 tab */
  onOpenDeployments: () => void
  /** 部署配置面板脏状态上抛：离开前确认未保存草稿 */
  onDeployDraftDirtyChange: (dirty: boolean) => void
  /** 构建配置面板脏状态上抛：切换环境/tab 前确认 */
  onBuildDraftDirtyChange: (dirty: boolean) => void
  /** 接管免管字段设置入口（applications:edit） */
  canManageIgnoreFields?: boolean
  /** 免管字段保存后刷新应用详情 */
  onRefreshIgnoreFields?: () => void
  /** S8：平台特性开关（默认关闭隐藏「制品」Tab） */
  artifactsEnabled?: boolean
}

// 环境胶囊健康汇总：该环境多条命名空间运行行取最差状态
// （error > degraded > undeployed > ok，无运行行 unknown）；tip 逐命名空间展开副本明细
type EnvTabHealth = {
  state: 'ok' | 'degraded' | 'error' | 'undeployed' | 'unknown'
  tip: string[]
  replicas?: string
}

function envTabHealth(rows: ApplicationRuntimeConfig[]): EnvTabHealth {
  if (rows.length === 0) return { state: 'unknown', tip: ['暂无运行数据'] }
  let state: EnvTabHealth['state'] = 'ok'
  let ready = 0
  let desired = 0
  let hasDeployed = false
  const tip: string[] = []
  for (const r of rows) {
    if (r.error) {
      state = 'error'
      tip.push(`${r.namespace}：读取失败：${r.error}`)
      continue
    }
    if (r.not_found) {
      if (state === 'ok') state = 'undeployed'
      tip.push(`${r.namespace}：未部署`)
      continue
    }
    hasDeployed = true
    if (r.ready_replicas < r.desired_replicas && state !== 'error') state = 'degraded'
    ready += r.ready_replicas
    desired += r.desired_replicas
    tip.push(`${r.namespace}：${r.ready_replicas}/${r.desired_replicas}`)
  }
  return { state, tip, replicas: hasDeployed ? `${ready}/${desired}` : undefined }
}

// 应用级共享小徽标：标注该 tab 不随环境选项卡切换
function AppScopeBadge() {
  return (
    <span
      aria-hidden="true"
      style={{
        fontSize: 11,
        lineHeight: '16px',
        padding: '0 5px',
        borderRadius: 4,
        border: '1px solid var(--ud-border)',
        color: 'var(--ud-text-secondary)',
        fontWeight: 400,
      }}
    >
      应用
    </span>
  )
}

// 本环境无 GitOps 绑定时的占位卡：绑定按环境独立，接管/毕业/首发布后出现
function EnvBindingEmptyCard() {
  return (
    <GlassCard title="GitOps 配置">
      <Typography.Text type="secondary" style={{ fontSize: 13 }}>
        本环境暂无 GitOps 绑定：绑定按环境独立，接管登记或首次发布毕业后在此出现。
      </Typography.Text>
    </GlassCard>
  )
}

function tabItems({
  app,
  tab,
  envRows,
  envDeployments,
  envLatestDeployment,
  envBinding,
  activeEnvId,
  activeEnvName,
  podsBadge,
  pods,
  envArgocdUrl,
  expectedConfig,
  expectedImageTag,
  expectedValuesError,
  expectedValuesUnbound,
  runtimeLoading,
  runtimeUpdatedAt,
  deploymentsLoading,
  deploymentsTotal,
  deploymentsStale,
  deploymentsError,
  onRetryDeployments,
  onOpenDeployments,
  onDeployDraftDirtyChange,
  onBuildDraftDirtyChange,
  canManageIgnoreFields,
  onRefreshIgnoreFields,
  artifactsEnabled = false,
}: TabItemsInput): TabItem[] {
  // Pods Tab 实时徽标：仅未全就绪时显示红色 0/1，全就绪不显示
  const podsLabel = (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
      Pods
      {podsBadge && !podsBadge.healthy ? (
        <Badge
          count={podsBadge.text}
          color={colors.error}
          style={{ boxShadow: 'none' }}
        />
      ) : null}
    </span>
  )
  return [
    {
      key: 'overview',
      label: <span>环境概览</span>,
      children: (
        <div className="ud-overview-grid">
          <div className="ud-overview-col">
            {/* 主卡：期望 vs 实际对比表（当前环境），先回答应用现在好不好 */}
            <ExpectedVsActualCard
              app={app}
              rows={envRows}
              // 占位期最近部署属于上一环境，期望镜像不能取它，否则对比表误标
              latestDeployment={deploymentsStale ? null : envLatestDeployment}
              pods={pods}
              expectedConfig={expectedConfig}
              expectedImageTag={expectedImageTag}
              expectedValuesError={expectedValuesError}
              expectedValuesUnbound={expectedValuesUnbound}
              loading={runtimeLoading}
              updatedAt={runtimeUpdatedAt}
            />
            {/* 补充卡：最近部署摘要，与右列高度均衡 */}
            <RecentDeploymentsCard
              records={envDeployments}
              stale={deploymentsStale}
              onOpenAll={onOpenDeployments}
            />
          </div>
          <div className="ud-overview-col">
            {/* 辅卡：本环境 GitOps 绑定；values 编辑在环境区「部署配置」tab */}
            {envBinding ? (
              <GitOpsSourceCard
                app={app}
                argocdUrl={envArgocdUrl}
                environmentId={envBinding.environment_id}
                canManage={canManageIgnoreFields}
                onRefresh={onRefreshIgnoreFields}
              />
            ) : (
              <EnvBindingEmptyCard />
            )}
          </div>
        </div>
      ),
    },
    {
      key: 'deployments',
      label: <span>部署历史</span>,
      children: (
        <GlassCard title="部署历史" className="ud-deploy-history-card">
          <DeploymentReleaseList
            records={envDeployments}
            total={deploymentsTotal}
            loading={deploymentsLoading}
            environmentId={activeEnvId}
            error={deploymentsError}
            onRetry={onRetryDeployments}
            stale={deploymentsStale}
          />
        </GlassCard>
      ),
    },
    {
      key: 'buildconf',
      label: <span>构建配置</span>,
      // 镜像仓库/Dockerfile 按环境隔离（回退应用级初始值）：各环境可推送不同仓库、
      // 使用不同 Dockerfile；Git 仓库应用级共享
      children:
        tab === 'buildconf' ? (
          <GlassCard>
            <BuildConfigPanel
              key={`${app.id}-${activeEnvId}`}
              app={app}
              environmentId={activeEnvId}
              environmentName={activeEnvName}
              onDirtyChange={onBuildDraftDirtyChange}
            />
          </GlassCard>
        ) : null,
    },
    {
      key: 'deployconf',
      label: <span>部署配置</span>,
      // 环境上下文传 environmentId（读写该环境 values 文件）；无环境上下文回退应用级绑定文件
      children:
        tab === 'deployconf' ? (
          <GlassCard>
            <DeploymentTemplatePanel
              key={`${app.id}-${activeEnvId}`}
              app={app}
              environmentId={activeEnvId}
              environmentName={activeEnvName}
              onDirtyChange={onDeployDraftDirtyChange}
            />
          </GlassCard>
        ) : null,
    },
    {
      key: 'pods',
      label: podsLabel,
      children:
        tab === 'pods' ? (
          <GlassCard>
            <PodsPanel
              key={`${app.id}-${activeEnvId ?? 'all'}`}
              applicationId={app.id}
              environmentId={activeEnvId}
            />
          </GlassCard>
        ) : null,
    },
    {
      key: 'pipeline',
      label: <span>流水线</span>,
      // 按「应用 × 环境」独立配置：每个环境拥有各自流水线与构建历史，互不覆盖
      children:
        tab === 'pipeline' ? (
          <GlassCard>
            <PipelinePanel
              key={`${app.id}-${activeEnvId ?? 'default'}`}
              applicationId={app.id}
              applicationName={app.name}
              environmentId={activeEnvId}
              environmentName={activeEnvName}
            />
          </GlassCard>
        ) : null,
    },
    ...(artifactsEnabled
      ? [
          {
            key: 'artifacts',
            label: (
              <span>
                制品 <AppScopeBadge />
              </span>
            ),
            shared: true,
            children:
              tab === 'artifacts' ? (
                <GlassCard>
                  <ApplicationArtifacts applicationId={app.id} />
                </GlassCard>
              ) : null,
          },
        ]
      : []),
    {
      key: 'members',
      label: (
        <span>
          成员管理 <AppScopeBadge />
        </span>
      ),
      shared: true,
      children: tab === 'members' ? (
        <GlassCard>
          <MemberPanel applicationId={app.id} />
        </GlassCard>
      ) : null,
    },
  ]
}
