import { useEffect, useRef } from 'react'
import type { ReactNode } from 'react'
import { Badge, Typography } from 'antd'
import PipelinePanel from '../../components/pipeline/PipelinePanel'
import ApplicationArtifacts from '../../components/artifact/ApplicationArtifacts'
import PodsPanel from '../../components/pod/PodsPanel'
import MemberPanel from '../../components/applications/MemberPanel'
import GlassCard from '../../components/ui/GlassCard'
import { colors } from '../../theme/tokens'
import type {
  Application,
  ApplicationEnvPermissions,
  ApplicationRuntimeConfig,
  DeploymentConfig,
  ManifestSummary,
} from '../../types/application'
import type { DeploymentRecord } from '../../types/deployment'
import type { Environment } from '../../types/environment'
import type { PodSummary } from '../../types/pod'
import type { ApplicationEnvironmentBinding } from '../../utils/applicationBinding'
import BuildConfigPanel from './BuildConfigPanel'
import BusinessSecretsPanel from './BusinessSecretsPanel'
import ConfigFilesPanel from './ConfigFilesPanel'
import DeploymentReleaseList from './DeploymentReleaseList'
import DeploymentTemplatePanel from './DeploymentTemplatePanel'
import ExpectedVsActualCard from './ExpectedVsActualCard'
import GitOpsSourceCard from './GitOpsSourceCard'
import HostDeployConfigPanel from './HostDeployConfigPanel'
import HostDeploymentsPanel from './HostDeploymentsPanel'
import HostDockerPanel from './HostDockerPanel'
import HostEnvOverviewCard from './HostEnvOverviewCard'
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
  environments?: Environment[]
  envPermissions?: ApplicationEnvPermissions
  podsBadge: PodsBadge | null
  pods?: PodSummary[]
  envArgocdUrl?: string
  expectedConfig?: DeploymentConfig | null
  manifestSummary?: ManifestSummary | null
  expectedImageTag?: string
  expectedValuesError?: boolean
  expectedValuesLoading?: boolean
  expectedValuesUnbound?: boolean
  runtimeLoading: boolean
  runtimeUpdatedAt: number
  deploymentsLoading: boolean
  deploymentsTotal?: number
  deploymentsStale?: boolean
  deploymentsError?: boolean
  onRetryDeployments?: () => void
  onOpenDeployments: () => void
  onOpenRuntimeConfig?: () => void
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
        fontSize: 12,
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
    <GlassCard title="部署配置">
      <Typography.Text type="secondary" style={{ fontSize: 13 }}>
        本环境尚未初始化部署配置：接入环境或完成首次发布后将自动关联配置仓库。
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
  environments,
  envPermissions,
  podsBadge,
  pods,
  envArgocdUrl,
  expectedConfig,
  manifestSummary,
  expectedImageTag,
  expectedValuesError,
  expectedValuesLoading,
  expectedValuesUnbound,
  runtimeLoading,
  runtimeUpdatedAt,
  deploymentsLoading,
  deploymentsTotal,
  deploymentsStale,
  deploymentsError,
  onRetryDeployments,
  onOpenDeployments,
  onOpenRuntimeConfig,
  onDeployDraftDirtyChange,
  onBuildDraftDirtyChange,
  canManageIgnoreFields,
  onRefreshIgnoreFields,
  artifactsEnabled = false,
}: ApplicationDetailTabsProps) {
  const isHostEnv = activeEnv?.env_type === 'host'
  const instancesRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    if (tab === 'pods' || tab === 'docker') {
      instancesRef.current?.scrollIntoView?.({ behavior: 'smooth', block: 'start' })
    }
  }, [tab])

  const topActiveKey =
    tab === 'overview' || tab === 'pods' || tab === 'docker'
      ? 'overview'
      : tab === 'pipeline'
        ? 'pipeline'
        : tab === 'deployments'
          ? 'deployments'
          : !isHostEnv && (tab === 'configfiles' || tab === 'secrets' || tab === 'deployconf')
            ? 'config'
            : 'settings'

  const configSubKey =
    tab === 'secrets' || tab === 'deployconf' ? tab : 'configfiles'

  const settingsSubKey =
    (isHostEnv && tab === 'deployconf') || tab === 'members' || (artifactsEnabled && tab === 'artifacts')
      ? tab
      : 'buildconf'

  const overviewLabel = (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
      概览与实例
      {!isHostEnv && podsBadge && !podsBadge.healthy ? (
        <Badge count={podsBadge.text} color={colors.error} style={{ boxShadow: 'none' }} />
      ) : null}
    </span>
  )

  const configSubItems: TabItem[] = !isHostEnv
    ? [
        {
          key: 'configfiles',
          label: <span>配置文件 (ConfigMap)</span>,
          children: (
            <GlassCard>
              <ConfigFilesPanel
                key={`${app.id}-${activeEnvId ?? 'none'}`}
                app={app}
                environmentId={activeEnvId}
                environmentName={activeEnvName}
                envPermissions={envPermissions}
              />
            </GlassCard>
          ),
        },
        {
          key: 'secrets',
          label: <span>加密密钥 (Secret)</span>,
          children: (
            <GlassCard>
              <BusinessSecretsPanel
                key={`${app.id}-${activeEnvId ?? 'none'}`}
                app={app}
                environmentId={activeEnvId}
                environmentName={activeEnvName}
                envPermissions={envPermissions}
              />
            </GlassCard>
          ),
        },
        {
          key: 'deployconf',
          label: <span>部署清单 (YAML)</span>,
          children: (
            <GlassCard>
              <DeploymentTemplatePanel
                key={`${app.id}-${activeEnvId}`}
                app={app}
                environmentId={activeEnvId}
                environmentName={activeEnvName}
                env={activeEnv}
                envPermissions={envPermissions}
                onDirtyChange={onDeployDraftDirtyChange}
                onOpenRuntimeConfig={onOpenRuntimeConfig}
              />
            </GlassCard>
          ),
        },
      ]
    : []

  const settingsSubItems: TabItem[] = [
    {
      key: 'buildconf',
      label: <span>构建配置</span>,
      children: (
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
      ),
    },
    ...(isHostEnv
      ? [
          {
            key: 'deployconf',
            label: <span>部署配置</span>,
            children: (
              <GlassCard>
                <HostDeployConfigPanel
                  key={`${app.id}-${activeEnvId}`}
                  app={app}
                  environmentId={activeEnvId}
                  environmentName={activeEnvName}
                  onDirtyChange={onDeployDraftDirtyChange}
                  onOpenPipeline={() => onSwitchTab('pipeline')}
                />
              </GlassCard>
            ),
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
      children: (
        <GlassCard>
          <MemberPanel applicationId={app.id} />
        </GlassCard>
      ),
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
            children: (
              <GlassCard>
                <ApplicationArtifacts applicationId={app.id} />
              </GlassCard>
            ),
          },
        ]
      : []),
  ]

  const topItems: TabItem[] = [
    {
      key: 'overview',
      label: overviewLabel,
      children: (
        <div>
          <div ref={instancesRef} id="app-instances-section" style={{ marginBottom: 16 }}>
            {isHostEnv ? (
              <GlassCard title="运行实例（Docker 容器）">
                <HostDockerPanel
                  key={`${app.id}-${activeEnvId ?? 'all'}`}
                  applicationId={app.id}
                  environmentId={activeEnvId}
                  environmentName={activeEnvName}
                />
              </GlassCard>
            ) : (
              <GlassCard>
                <PodsPanel
                  key={`${app.id}-${activeEnvId ?? 'all'}`}
                  applicationId={app.id}
                  environmentId={activeEnvId}
                  namespace={manifestSummary?.namespace || envBinding?.namespace}
                  environments={environments}
                  envPermissions={envPermissions}
                  headerTitle="运行实例（Pods）"
                />
              </GlassCard>
            )}
          </div>
          {isHostEnv && activeEnv ? (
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
                  manifestSummary={manifestSummary}
                  expectedImageTag={expectedImageTag}
                  expectedValuesError={expectedValuesError}
                  expectedValuesLoading={expectedValuesLoading}
                  expectedValuesUnbound={expectedValuesUnbound}
                  loading={runtimeLoading}
                  updatedAt={runtimeUpdatedAt}
                  onOpenRuntimeConfig={onOpenRuntimeConfig}
                  onOpenDeployments={onOpenDeployments}
                />
              </div>
              <div className="ud-overview-col">
                {envBinding ? (
                  <GitOpsSourceCard
                    app={app}
                    argocdUrl={envArgocdUrl}
                    environmentId={envBinding.environment_id}
                    manifestSummary={manifestSummary}
                    valuesLoading={expectedValuesLoading}
                    canManage={canManageIgnoreFields}
                    onRefresh={onRefreshIgnoreFields}
                  />
                ) : (
                  <EnvBindingEmptyCard />
                )}
              </div>
            </div>
          )}
        </div>
      ),
    },
    {
      key: 'pipeline',
      label: <span>流水线</span>,
      children:
        topActiveKey === 'pipeline' ? (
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
    {
      key: 'deployments',
      label: <span>发布记录</span>,
      children:
        isHostEnv ? (
          topActiveKey === 'deployments' ? (
            <GlassCard title="发布记录" className="ud-deploy-history-card">
              <HostDeploymentsPanel
                key={`${app.id}-${activeEnvId ?? 'all'}`}
                applicationId={app.id}
                environmentId={activeEnvId}
                onOpenPipeline={() => onSwitchTab('pipeline')}
              />
            </GlassCard>
          ) : null
        ) : (
          <GlassCard title="发布记录" className="ud-deploy-history-card">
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
    ...(!isHostEnv
      ? [
          {
            key: 'config',
            label: <span>配置与密钥</span>,
            children:
              topActiveKey === 'config' ? (
                <div>
                  <div
                    role="tablist"
                    aria-label="配置与密钥子项"
                    className="ud-detail-tabbar"
                    style={{ marginBottom: 12 }}
                  >
                    <div role="presentation" className="ud-detail-tabgroup">
                      {configSubItems.map((sub) => {
                        const active = configSubKey === sub.key
                        return (
                          <button
                            key={sub.key}
                            role="tab"
                            aria-selected={active}
                            onClick={() => onSwitchTab(sub.key)}
                            className={active ? 'ud-detail-tab is-active' : 'ud-detail-tab'}
                          >
                            {sub.label}
                          </button>
                        )
                      })}
                    </div>
                  </div>
                  {configSubItems.find((s) => s.key === configSubKey)?.children}
                </div>
              ) : null,
          },
        ]
      : []),
    {
      key: 'settings',
      label: <span>应用设置</span>,
      children:
        topActiveKey === 'settings' ? (
          <div>
            <div
              role="tablist"
              aria-label="应用设置子项"
              className="ud-detail-tabbar"
              style={{ marginBottom: 12 }}
            >
              <div role="presentation" className="ud-detail-tabgroup">
                {settingsSubItems.map((sub) => {
                  const active = settingsSubKey === sub.key
                  return (
                    <button
                      key={sub.key}
                      role="tab"
                      aria-selected={active}
                      onClick={() => onSwitchTab(sub.key)}
                      className={
                        sub.shared
                          ? active
                            ? 'ud-detail-tab is-shared is-active'
                            : 'ud-detail-tab is-shared'
                          : active
                            ? 'ud-detail-tab is-active'
                            : 'ud-detail-tab'
                      }
                    >
                      {sub.label}
                    </button>
                  )
                })}
              </div>
            </div>
            {settingsSubItems.find((s) => s.key === settingsSubKey)?.children}
          </div>
        ) : null,
    },
  ]

  return (
    <>
      <div role="tablist" aria-label="详情区块" className="ud-detail-primary-tabs">
        {topItems.map((t) => {
          const active = topActiveKey === t.key
          return (
            <button
              key={t.key}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() =>
                onSwitchTab(
                  t.key === 'settings' ? 'buildconf' : t.key === 'config' ? 'configfiles' : t.key,
                )
              }
              className={active ? 'ud-detail-primary-tab is-active' : 'ud-detail-primary-tab'}
            >
              {t.label}
            </button>
          )
        })}
      </div>
      {topItems.find((t) => t.key === topActiveKey)?.children}
    </>
  )
}
