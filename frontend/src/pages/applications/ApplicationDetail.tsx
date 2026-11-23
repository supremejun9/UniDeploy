import { useMemo } from 'react'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import DeploymentReleaseList from './DeploymentReleaseList'
import DetailHeader from './DetailHeader'
import GitOpsHealthBanner from './GitOpsHealthBanner'
import GitOpsSourceCard from './GitOpsSourceCard'
import BuildConfigCard from './BuildConfigCard'
import ExpectedVsActualCard from './ExpectedVsActualCard'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Alert, Badge, Button, Skeleton, Space, Tabs, Typography, message } from 'antd'
import dayjs from 'dayjs'
import type { UseQueryResult } from '@tanstack/react-query'
import { getApplication, getApplicationRuntimeConfig } from '../../api/applications'
import { getDeploymentStatus, listDeployments, syncDeployment } from '../../api/deployments'
import { listApplicationPods } from '../../api/pods'
import { listEnvironments } from '../../api/environments'
import { extractErrorMessage } from '../../api/client'
import PipelinePanel from '../../components/pipeline/PipelinePanel'
import ApplicationArtifacts from '../../components/artifact/ApplicationArtifacts'
import PodsPanel from '../../components/pod/PodsPanel'
import MemberPanel from '../../components/applications/MemberPanel'
import GlassCard from '../../components/ui/GlassCard'
import { colors } from '../../theme/tokens'
import type { Paged } from '../../types/api'
import type { Application, ApplicationRuntimeConfig } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'
import type { PodSummary } from '../../types/pod'
import {
  ClockCircleOutlined,
  ClusterOutlined,
  CodeSandboxOutlined,
  FileTextOutlined,
  InfoCircleOutlined,
  PartitionOutlined,
  TeamOutlined,
} from '@ant-design/icons'

export default function ApplicationDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  // tab 进 URL（spec 4.4）：默认 tab 不占参数，URL 保持干净
  const [searchParams, setSearchParams] = useSearchParams()
  // 非法 ?tab= 值兜底回默认页，避免 Tabs 无选中项主区空白
  const VALID_TABS = ['info', 'template', 'deployments', 'pipeline', 'pods', 'artifacts', 'members']
  const rawTab = searchParams.get('tab') ?? 'info'
  const tab = VALID_TABS.includes(rawTab) ? rawTab : 'info'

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

  // 部署记录页面级一次拉取：页头「重新同步」与部署历史 Tab 共用；存在活跃记录时 3s 轮询
  const deploymentsQuery = useQuery({
    queryKey: ['application-detail-deployments', id],
    queryFn: () => listDeployments({ application_id: id, page: 1, page_size: 20 }),
    enabled: !!id,
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some((r) => r.status === 'pending' || r.status === 'running')
      return hasActive ? 3000 : false
    },
  })
  const latestDeployment = deploymentsQuery.data?.items?.[0] ?? null

  // 集群 Pod 列表：告警横幅点名异常 Pod（CrashLoopBackOff 等）与对比表实际镜像；60s 轮询对齐运行态刷新
  const podsQuery = useQuery({
    queryKey: ['application-detail-pods', id],
    queryFn: () => listApplicationPods(id!),
    enabled: !!id,
    refetchInterval: 60000,
  })

  // ArgoCD Live 状态（health/sync）：页头双徽标与告警横幅共用；跟随最近一次部署记录，30s 轮询
  const argocdStatusQuery = useQuery({
    queryKey: ['application-argocd-status', latestDeployment?.id],
    queryFn: () => getDeploymentStatus(latestDeployment!.id),
    enabled: !!latestDeployment?.id,
    refetchInterval: 30000,
  })

  // 环境列表：取 ArgoCD 控制台地址（在 ArgoCD 中打开 / ArgoCD 应用跳转）
  const environmentsQuery = useQuery({
    queryKey: ['environments-active'],
    queryFn: () => listEnvironments({ is_active: true }),
  })

  // 重新同步：对最近一次部署的 ArgoCD Application 触发 sync（终态记录由后端 409 拒绝并提示）
  const syncMutation = useMutation({
    mutationFn: () => syncDeployment(latestDeployment!.id),
    onSuccess: () => {
      message.success('已触发 ArgoCD 重新同步')
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', id] })
      void queryClient.invalidateQueries({ queryKey: ['application-detail-deployments', id] })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })
  const syncDisabled = !latestDeployment
  const onSync = () => {
    if (!latestDeployment) return
    syncMutation.mutate()
  }
  const onOpenLogs = () => setSearchParams({ tab: 'pods' })
  const onOpenArtifacts = () => setSearchParams({ tab: 'artifacts' })

  // ArgoCD 控制台地址：{环境 argocd_url}/applications/{argocd 应用名}（与后端部署命名规则一致）
  const argocdUrl = useMemo(() => {
    const envs = environmentsQuery.data ?? []
    const binding = app?.takeover ?? app?.gitops
    const envId = binding?.environment_id ?? runtimeQuery.data?.[0]?.environment_id
    const env = envs.find((e) => e.id === envId)
    if (!env?.argocd_url || !app) return undefined
    // 毕业迁移保留既有 ArgoCD 应用名；普通应用按 {app}-{环境名} 拼装
    const argoAppName = app.takeover?.argocd_application
      ?? app.gitops?.argocd_application
      ?? (runtimeQuery.data?.[0]?.environment_name ? `${app.name}-${runtimeQuery.data[0].environment_name}` : '')
    return argoAppName
      ? `${env.argocd_url.replace(/\/+$/, '')}/applications/${argoAppName}`
      : undefined
  }, [app, environmentsQuery.data, runtimeQuery.data])

  // Pods Tab 实时徽标：聚合各环境 ready/desired；无运行记录时不展示数字
  const podsBadge = useMemo(() => {
    const live = (runtimeQuery.data ?? []).filter((r) => !r.not_found && !r.error)
    if (live.length === 0) return null
    const ready = live.reduce((sum, r) => sum + r.ready_replicas, 0)
    const desired = live.reduce((sum, r) => sum + r.desired_replicas, 0)
    return { text: `${ready}/${desired}`, healthy: desired > 0 && ready >= desired }
  }, [runtimeQuery.data])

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

  const graduationAttempt = app.takeover?.status === 'registered' && app.graduation_attempted_at
    ? dayjs(app.graduation_attempted_at)
    : null

  return (
    <div>
      <DetailHeader
        app={app}
        argocd={argocdStatusQuery.data?.argocd ?? null}
        argocdUrl={argocdUrl}
        latestDeployment={latestDeployment}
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
      <GitOpsHealthBanner
        rows={runtimeQuery.data ?? []}
        loading={runtimeQuery.isLoading}
        pods={podsQuery.data}
        argocdHealth={argocdStatusQuery.data?.argocd?.health ?? null}
        deploymentId={latestDeployment?.id}
        onOpenPods={onOpenLogs}
        onOpenArtifacts={onOpenArtifacts}
        onSync={onSync}
        syncing={syncMutation.isPending}
        syncDisabled={syncDisabled}
      />
      {/* Tab 导航裸露（无卡片背景），内容区各 tab 独立白色圆角卡 */}
      <Tabs
        activeKey={tab}
        onChange={(k) => setSearchParams(k === 'info' ? {} : { tab: k })}
        items={tabItems({
          app,
          tab,
          deploymentsQuery,
          podsBadge,
          runtimeQuery,
          pods: podsQuery.data,
          latestDeployment,
          argocdUrl,
        })}
      />
    </div>
  )
}

interface TabItemsInput {
  app: Application
  tab: string
  deploymentsQuery: UseQueryResult<Paged<DeploymentRecord>>
  podsBadge: { text: string; healthy: boolean } | null
  runtimeQuery: UseQueryResult<ApplicationRuntimeConfig[]>
  pods?: PodSummary[]
  latestDeployment: DeploymentRecord | null
  argocdUrl?: string
}

function tabItems({
  app,
  tab,
  deploymentsQuery,
  podsBadge,
  runtimeQuery,
  pods,
  latestDeployment,
  argocdUrl,
}: TabItemsInput) {
  // Pods Tab 实时徽标：仅未全就绪时显示红色 0/1，全就绪不显示
  const podsLabel = (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
      <span aria-hidden="true"><ClusterOutlined /></span>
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
      key: 'info',
      label: (
        <span>
          <span aria-hidden="true"><InfoCircleOutlined /></span> 基本信息
        </span>
      ),
      children: (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
          {/* 通栏「期望 vs 实际」对比表，先回答应用现在好不好 */}
          <ExpectedVsActualCard
            app={app}
            rows={runtimeQuery.data ?? []}
            latestDeployment={latestDeployment}
            pods={pods}
            loading={runtimeQuery.isLoading}
            updatedAt={runtimeQuery.dataUpdatedAt}
          />
          {/* 下方两栏：构建配置 | GitOps 配置（窄屏自动叠为单列） */}
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(420px, 1fr))', gap: 16, alignItems: 'stretch' }}>
            <BuildConfigCard app={app} />
            <GitOpsSourceCard app={app} argocdUrl={argocdUrl} />
          </div>
        </div>
      ),
    },
    {
      key: 'template',
      label: (
        <span>
          <span aria-hidden="true"><FileTextOutlined /></span> 部署模板
        </span>
      ),
      children: (
        <GlassCard>
          <DeploymentTemplatePanel key={app.id} app={app} />
        </GlassCard>
      ),
    },
    {
      key: 'deployments',
      label: (
        <span>
          <span aria-hidden="true"><ClockCircleOutlined /></span> 部署历史
        </span>
      ),
      children: (
        <GlassCard title="部署历史">
          <DeploymentReleaseList
            records={deploymentsQuery.data?.items ?? []}
            loading={deploymentsQuery.isFetching && !deploymentsQuery.data}
          />
        </GlassCard>
      ),
    },
    {
      key: 'pipeline',
      label: (
        <span>
          <span aria-hidden="true"><PartitionOutlined /></span> 流水线
        </span>
      ),
      children:
        tab === 'pipeline' ? (
          <GlassCard>
            <PipelinePanel key={app.id} applicationId={app.id} applicationName={app.name} />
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
              key={app.id}
              applicationId={app.id}
              environmentId={app.takeover?.environment_id ?? app.gitops?.environment_id}
            />
          </GlassCard>
        ) : null,
    },
    {
      key: 'artifacts',
      label: (
        <span>
          <span aria-hidden="true"><CodeSandboxOutlined /></span> 制品
        </span>
      ),
      children: tab === 'artifacts' ? (
        <GlassCard>
          <ApplicationArtifacts applicationId={app.id} />
        </GlassCard>
      ) : null,
    },
    {
      key: 'members',
      label: (
        <span>
          <span aria-hidden="true"><TeamOutlined /></span> 成员管理
        </span>
      ),
      children: tab === 'members' ? (
        <GlassCard>
          <MemberPanel applicationId={app.id} />
        </GlassCard>
      ) : null,
    },
  ]
}
