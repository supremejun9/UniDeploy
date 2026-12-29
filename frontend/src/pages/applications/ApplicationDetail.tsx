import { useEffect, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { Alert, Button, Skeleton, Space, message } from 'antd'
import GlassCard from '../../components/ui/GlassCard'
import QueryState from '../../components/ui/QueryState'
import { extractExpectedImageTag } from '../../utils/applicationBinding'
import ApplicationDetailTabs from './ApplicationDetailTabs'
import DetailHeader from './DetailHeader'
import EnvTabBar from './EnvTabBar'
import GitOpsHealthBanner from './GitOpsHealthBanner'
import HostDeployModal from './HostDeployModal'
import OnboardEnvironmentModal from './OnboardEnvironmentModal'
import RuntimeConfigDrawer from './RuntimeConfigDrawer'
import TakeoverStatusBanner from './TakeoverStatusBanner'
import UnifiedPublishModal from './UnifiedPublishModal'
import { useApplicationDetail } from './useApplicationDetail'

export default function ApplicationDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const detail = useApplicationDetail(id)
  const { app, appQuery, runtimeQuery, environmentsQuery, valuesQuery, deploymentsQuery, podsQuery, argocdStatusQuery } = detail
  const [hostDeployOpen, setHostDeployOpen] = useState(false)
  const [k8sPublishOpen, setK8sPublishOpen] = useState(false)
  const [runtimeConfigOpen, setRuntimeConfigOpen] = useState(false)

  const activeEnv = (environmentsQuery.data ?? []).find((e) => e.id === detail.activeEnvId)
  const isHostEnv = activeEnv?.env_type === 'host'

  // 支持从新建应用向导或工作台「去发布」（?deploy=1）直达统一发布弹窗
  useEffect(() => {
    if (searchParams.get('deploy') !== '1') return
    if (!environmentsQuery.isSuccess) return
    if (activeEnv) {
      if (isHostEnv) setHostDeployOpen(true)
      else setK8sPublishOpen(true)
    } else {
      message.info('当前应用尚未接入部署环境，请先接入环境后再发起发布')
    }
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        next.delete('deploy')
        return next
      },
      { replace: true },
    )
  }, [activeEnv, environmentsQuery.isSuccess, isHostEnv, searchParams, setSearchParams])

  if (appQuery.isLoading) {
    return <Skeleton active paragraph={{ rows: 8 }} title />
  }
  if (appQuery.isError && !app) {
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
    return (
      <GlassCard>
        <QueryState
          isEmpty
          emptyKind="detail"
          emptyDescription="应用不存在或已删除"
          emptyAction={{ label: '返回应用列表', onClick: () => navigate('/applications') }}
        />
      </GlassCard>
    )
  }

  return (
    <div>
      <DetailHeader
        app={app}
        environmentId={detail.activeEnvId}
        environmentName={detail.activeEnvName}
        onOpenDeploymentConfig={detail.onOpenDeploymentConfig}
        onOpenRuntimeConfig={!isHostEnv ? () => setRuntimeConfigOpen(true) : undefined}
        onOpenPipeline={() => setHostDeployOpen(true)}
        onOpenPublish={() => (isHostEnv ? setHostDeployOpen(true) : setK8sPublishOpen(true))}
        isHostEnv={isHostEnv}
        environments={environmentsQuery.data}
        envRows={detail.envRows}
        envBinding={detail.envBinding}
        envPermissions={detail.envPermissionsQuery.data}
        onEnvironmentUnbound={detail.onEnvironmentUnbound}
        manifestSummary={valuesQuery.data?.manifest_summary ?? null}
        argocd={argocdStatusQuery.data?.argocd ?? null}
        argocdUrl={detail.envArgocdUrl}
        latestDeployment={detail.envLatestDeployment}
        envDeployments={detail.envDeployments}
        dataStale={detail.deploymentsStale}
        onSync={detail.onSync}
        syncing={detail.syncMutation.isPending}
        syncDisabled={detail.syncDisabled}
        onOpenLogs={detail.onOpenLogs}
      />

      <EnvTabBar
        app={app}
        envTabs={detail.envTabs}
        activeEnvId={detail.activeEnvId}
        runtimeRows={runtimeQuery.data ?? []}
        environments={environmentsQuery.data ?? []}
        availableEnvsToAdd={detail.availableEnvsToAdd}
        canEdit={detail.canEdit}
        onSwitchEnv={detail.onSwitchEnv}
        onSelectOnboardEnv={(env) => detail.confirmDiscardDrafts(() => detail.setOnboardTargetEnv(env))}
      />

      <TakeoverStatusBanner
        app={app}
        environmentId={detail.activeEnvId}
        environmentName={detail.activeEnvName}
      />

      {!isHostEnv && runtimeQuery.isError && (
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

      {!isHostEnv && (
        <GitOpsHealthBanner
          rows={detail.envRows}
          loading={runtimeQuery.isLoading}
          pods={detail.envPods}
          argocdHealth={argocdStatusQuery.data?.argocd?.health ?? null}
          deploymentId={detail.deploymentsStale ? undefined : detail.envLatestDeployment?.id}
          artifactsEnabled={detail.features.artifacts_enabled}
          onOpenPods={detail.onOpenLogs}
          onOpenArtifacts={detail.onOpenArtifacts}
          onSync={detail.onSync}
          syncing={detail.syncMutation.isPending}
          syncDisabled={detail.syncDisabled}
        />
      )}

      <ApplicationDetailTabs
        app={app}
        tab={detail.tab}
        onSwitchTab={detail.onSwitchTab}
        envRows={detail.envRows}
        envDeployments={detail.envDeployments}
        envLatestDeployment={detail.envLatestDeployment}
        envBinding={detail.envBinding}
        activeEnvId={detail.activeEnvId}
        activeEnvName={detail.activeEnvName}
        activeEnv={activeEnv}
        environments={environmentsQuery.data}
        envPermissions={detail.envPermissionsQuery.data}
        podsBadge={detail.podsBadge}
        pods={podsQuery.data}
        envArgocdUrl={detail.envArgocdUrl}
        expectedConfig={valuesQuery.data?.deployment_config ?? null}
        manifestSummary={valuesQuery.data?.manifest_summary ?? null}
        expectedImageTag={extractExpectedImageTag(
          valuesQuery.data?.content,
          valuesQuery.data?.manifest_summary?.image,
        )}
        expectedValuesError={valuesQuery.isError}
        expectedValuesLoading={valuesQuery.isLoading || (valuesQuery.isFetching && !valuesQuery.data)}
        expectedValuesUnbound={detail.valuesUnbound}
        runtimeLoading={runtimeQuery.isLoading}
        runtimeUpdatedAt={runtimeQuery.dataUpdatedAt}
        deploymentsLoading={deploymentsQuery.isFetching && !deploymentsQuery.data}
        deploymentsTotal={deploymentsQuery.data?.total}
        deploymentsStale={detail.deploymentsStale}
        deploymentsError={deploymentsQuery.isError}
        onRetryDeployments={() => void deploymentsQuery.refetch()}
        onOpenDeployments={detail.onOpenDeployments}
        onOpenRuntimeConfig={!isHostEnv ? () => setRuntimeConfigOpen(true) : undefined}
        onDeployDraftDirtyChange={detail.setDeployDraftDirty}
        onBuildDraftDirtyChange={detail.setBuildDraftDirty}
        canManageIgnoreFields={detail.canEdit}
        onRefreshIgnoreFields={detail.onRefreshIgnoreFields}
        artifactsEnabled={detail.features.artifacts_enabled}
      />

      <OnboardEnvironmentModal
        open={!!detail.onboardTargetEnv}
        app={app}
        targetEnv={detail.onboardTargetEnv}
        boundEnvs={detail.envTabs}
        environments={environmentsQuery.data ?? []}
        canBind={detail.canEdit}
        onClose={() => detail.setOnboardTargetEnv(null)}
        onBound={detail.onEnvironmentBound}
        onSwitchExistingEnv={detail.onSwitchExistingEnv}
      />

      {!isHostEnv && (
        <RuntimeConfigDrawer
          open={runtimeConfigOpen}
          app={app}
          environmentId={detail.activeEnvId}
          environmentName={detail.activeEnvName}
          env={activeEnv}
          binding={detail.envBinding}
          envPermissions={detail.envPermissionsQuery.data}
          onClose={() => setRuntimeConfigOpen(false)}
          onOpenYamlTab={detail.onOpenDeploymentConfig}
        />
      )}

      {isHostEnv ? (
        <HostDeployModal
          open={hostDeployOpen}
          app={app}
          env={activeEnv}
          onClose={() => setHostDeployOpen(false)}
          onOpenDeployConfig={detail.onOpenDeploymentConfig}
          onOpenPipeline={detail.onOpenPipeline}
        />
      ) : (
        <UnifiedPublishModal
          open={k8sPublishOpen}
          app={app}
          env={activeEnv}
          workloadKind={
            valuesQuery.data?.manifest_summary?.workload_kind ||
            (detail.envBinding && 'workload_kind' in detail.envBinding
              ? detail.envBinding.workload_kind
              : undefined)
          }
          currentImageTag={detail.deploymentsStale ? undefined : detail.envLatestDeployment?.image_tag}
          onClose={() => setK8sPublishOpen(false)}
          onOpenPipeline={detail.onOpenPipeline}
        />
      )}
    </div>
  )
}
