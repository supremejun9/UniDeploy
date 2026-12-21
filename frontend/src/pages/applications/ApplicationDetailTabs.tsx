import type { ReactNode } from 'react'
import { Badge, Typography } from 'antd'
import PipelinePanel from '../../components/pipeline/PipelinePanel'
import ApplicationArtifacts from '../../components/artifact/ApplicationArtifacts'
import PodsPanel from '../../components/pod/PodsPanel'
import MemberPanel from '../../components/applications/MemberPanel'
import GlassCard from '../../components/ui/GlassCard'
import { colors } from '../../theme/tokens'
import type { Application, ApplicationRuntimeConfig, DeploymentConfig } from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'
import type { Environment } from '../../types/environment'
import type { PodSummary } from '../../types/pod'
import type { ApplicationEnvironmentBinding } from '../../utils/applicationBinding'
import BuildConfigPanel from './BuildConfigPanel'
import DeploymentReleaseList from './DeploymentReleaseList'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import ExpectedVsActualCard from './ExpectedVsActualCard'
import GitOpsSourceCard from './GitOpsSourceCard'
import HostDeployConfigPanel from './HostDeployConfigPanel'
import HostDeploymentsPanel from './HostDeploymentsPanel'
import HostDockerPanel from './HostDockerPanel'
import HostEnvOverviewCard from './HostEnvOverviewCard'
import RecentDeploymentsCard from './RecentDeploymentsCard'
import type { PodsBadge } from './applicationDetailUtils'

interface TabItem {
  key: string
  label: ReactNode
  shared?: boolean
  children: ReactNode
}

export interface ApplicationDetailTabsProps {
  app: Application
  tab: string
  onSwitchTab: (key: string) => void
  envRows: ApplicationRuntimeConfig[]
  envDeployments: DeploymentRecord[]
  envLatestDeployment: DeploymentRecord | null
  envBinding: ApplicationEnvironmentBinding | undefined
  activeEnvId?: string
  activeEnvName?: string
  activeEnv?: Environment
  podsBadge: PodsBadge | null
  pods?: PodSummary[]
  envArgocdUrl?: string
  expectedConfig?: DeploymentConfig | null
  expectedImageTag?: string
  expectedValuesError?: boolean
  expectedValuesUnbound?: boolean
  runtimeLoading: boolean
  runtimeUpdatedAt: number
  deploymentsLoading: boolean
  deploymentsTotal?: number
  deploymentsStale?: boolean
  deploymentsError?: boolean
  onRetryDeployments?: () => void
  onOpenDeployments: () => void
  onDeployDraftDirtyChange: (dirty: boolean) => void
  onBuildDraftDirtyChange: (dirty: boolean) => void
  canManageIgnoreFields?: boolean
  onRefreshIgnoreFields?: () => void
  artifactsEnabled?: boolean
}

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

function EnvBindingEmptyCard() {
  return (
    <GlassCard title="GitOps 配置">
      <Typography.Text type="secondary" style={{ fontSize: 13 }}>
        本环境暂无 GitOps 绑定：绑定按环境独立，接管登记或首次发布毕业后在此出现。
      </Typography.Text>
    </GlassCard>
  )
}

export default function ApplicationDetailTabs({
  app,
  tab,
  onSwitchTab,
  envRows,
  envDeployments,
  envLatestDeployment,
  envBinding,
  activeEnvId,
  activeEnvName,
  activeEnv,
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
}: ApplicationDetailTabsProps) {
  const podsLabel = (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
      Pods
      {podsBadge && !podsBadge.healthy ? (
        <Badge count={podsBadge.text} color={colors.error} style={{ boxShadow: 'none' }} />
      ) : null}
    </span>
  )

  const isHostEnv = activeEnv?.env_type === 'host'

  const items: TabItem[] = [
    {
      key: 'overview',
      label: <span>环境概览</span>,
      children:
        isHostEnv && activeEnv ? (
          <HostEnvOverviewCard
            app={app}
            env={activeEnv}
            onOpenPipeline={() => onSwitchTab('pipeline')}
            onOpenBuildConfig={() => onSwitchTab('buildconf')}
            onOpenDeployConfig={() => onSwitchTab('deployconf')}
            onOpenDeployments={() => onSwitchTab('deployments')}
            onOpenDocker={() => onSwitchTab('docker')}
          />
        ) : (
          <div className="ud-overview-grid">
            <div className="ud-overview-col">
              <ExpectedVsActualCard
                app={app}
                rows={envRows}
                latestDeployment={deploymentsStale ? null : envLatestDeployment}
                pods={pods}
                expectedConfig={expectedConfig}
                expectedImageTag={expectedImageTag}
                expectedValuesError={expectedValuesError}
                expectedValuesUnbound={expectedValuesUnbound}
                loading={runtimeLoading}
                updatedAt={runtimeUpdatedAt}
              />
              <RecentDeploymentsCard
                records={envDeployments}
                stale={deploymentsStale}
                onOpenAll={onOpenDeployments}
              />
            </div>
            <div className="ud-overview-col">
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
      children:
        isHostEnv ? (
          tab === 'deployments' ? (
            <GlassCard title="部署历史" className="ud-deploy-history-card">
              <HostDeploymentsPanel
                key={`${app.id}-${activeEnvId ?? 'all'}`}
                applicationId={app.id}
                environmentId={activeEnvId}
                onOpenPipeline={() => onSwitchTab('pipeline')}
              />
            </GlassCard>
          ) : null
        ) : (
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
      children:
        tab === 'buildconf' ? (
          <GlassCard>
            <BuildConfigPanel
              key={`${app.id}-${activeEnvId}`}
              app={app}
              environmentId={activeEnvId}
              environmentName={activeEnvName}
              isHostEnv={isHostEnv}
              onDirtyChange={onBuildDraftDirtyChange}
            />
          </GlassCard>
        ) : null,
    },
    {
      key: 'deployconf',
      label: <span>部署配置</span>,
      children:
        tab === 'deployconf' ? (
          <GlassCard>
            {isHostEnv ? (
              <HostDeployConfigPanel
                key={`${app.id}-${activeEnvId}`}
                app={app}
                environmentId={activeEnvId}
                environmentName={activeEnvName}
                onDirtyChange={onDeployDraftDirtyChange}
                onOpenPipeline={() => onSwitchTab('pipeline')}
              />
            ) : (
              <DeploymentTemplatePanel
                key={`${app.id}-${activeEnvId}`}
                app={app}
                environmentId={activeEnvId}
                environmentName={activeEnvName}
                onDirtyChange={onDeployDraftDirtyChange}
              />
            )}
          </GlassCard>
        ) : null,
    },
    isHostEnv
      ? {
          key: 'docker',
          label: <span>Docker 容器</span>,
          children:
            tab === 'docker' ? (
              <GlassCard>
                <HostDockerPanel
                  key={`${app.id}-${activeEnvId ?? 'all'}`}
                  applicationId={app.id}
                  environmentId={activeEnvId}
                  environmentName={activeEnvName}
                />
              </GlassCard>
            ) : null,
        }
      : {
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
      children:
        tab === 'members' ? (
          <GlassCard>
            <MemberPanel applicationId={app.id} />
          </GlassCard>
        ) : null,
    },
  ]

  const firstShared = items.findIndex((t) => t.shared)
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
}
