import { useNavigate, useParams } from 'react-router-dom'
import { Alert, Button, Skeleton, Space, Typography } from 'antd'
import dayjs from 'dayjs'
import { extractExpectedImageTag } from '../../utils/applicationBinding'
import ApplicationDetailTabs from './ApplicationDetailTabs'
import DetailHeader from './DetailHeader'
import EnvTabBar from './EnvTabBar'
import GitOpsHealthBanner from './GitOpsHealthBanner'
import OnboardEnvironmentModal from './OnboardEnvironmentModal'
import TakeoverStatusBanner from './TakeoverStatusBanner'
import { useApplicationDetail } from './useApplicationDetail'

export default function ApplicationDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const detail = useApplicationDetail(id)
  const { app, appQuery, runtimeQuery, environmentsQuery, valuesQuery, deploymentsQuery, podsQuery, argocdStatusQuery } = detail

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
    return <Typography.Text type="danger">应用不存在或已删除</Typography.Text>
  }

  const graduationAttempt =
    app.takeover?.status === 'registered' && app.graduation_attempted_at
      ? dayjs(app.graduation_attempted_at)
      : null

  return (
    <div>
      <DetailHeader
        app={app}
        environmentId={detail.activeEnvId}
        environmentName={detail.activeEnvName}
        onOpenDeploymentConfig={detail.onOpenDeploymentConfig}
        environments={environmentsQuery.data}
        argocd={argocdStatusQuery.data?.argocd ?? null}
        argocdUrl={detail.envArgocdUrl}
        latestDeployment={detail.envLatestDeployment}
        dataStale={detail.deploymentsStale}
        onSync={detail.onSync}
        syncing={detail.syncMutation.isPending}
        syncDisabled={detail.syncDisabled}
        onOpenLogs={detail.onOpenLogs}
      />

      <TakeoverStatusBanner
        app={app}
        environmentId={detail.activeEnvId}
        environmentName={detail.activeEnvName}
      />

      {graduationAttempt && (
        <Alert
          type="warning"
          showIcon
          style={{ marginBottom: 12 }}
          message="自动毕业尚未完成"
          description={
            graduationAttempt.isValid()
              ? `最近尝试：${graduationAttempt.format('YYYY-MM-DD HH:mm:ss')}。应用仍由原接管任务管理。`
              : '应用仍由原接管任务管理。'
          }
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
        podsBadge={detail.podsBadge}
        pods={podsQuery.data}
        envArgocdUrl={detail.envArgocdUrl}
        expectedConfig={valuesQuery.data?.deployment_config ?? null}
        expectedImageTag={extractExpectedImageTag(valuesQuery.data?.content)}
        expectedValuesError={valuesQuery.isError}
        expectedValuesUnbound={detail.valuesUnbound}
        runtimeLoading={runtimeQuery.isLoading}
        runtimeUpdatedAt={runtimeQuery.dataUpdatedAt}
        deploymentsLoading={deploymentsQuery.isFetching && !deploymentsQuery.data}
        deploymentsTotal={deploymentsQuery.data?.total}
        deploymentsStale={detail.deploymentsStale}
        deploymentsError={deploymentsQuery.isError}
        onRetryDeployments={() => void deploymentsQuery.refetch()}
        onOpenDeployments={detail.onOpenDeployments}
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
        canBind={detail.canEdit}
        onClose={() => detail.setOnboardTargetEnv(null)}
        onBound={detail.onEnvironmentBound}
        onSwitchExistingEnv={detail.onSwitchExistingEnv}
      />
    </div>
  )
}
