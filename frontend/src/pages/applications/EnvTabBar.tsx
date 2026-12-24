import { PlusOutlined } from '@ant-design/icons'
import { useQueryClient } from '@tanstack/react-query'
import { Button, Dropdown, Space, Tooltip } from 'antd'
import type { listHostDockerContainers } from '../../api/applications'
import type { Application, ApplicationRuntimeConfig } from '../../types/application'
import type { Environment } from '../../types/environment'
import { envTabHealth, type EnvTabHealth, type EnvTabItem } from './applicationDetailUtils'

type HostDockerCache = Awaited<ReturnType<typeof listHostDockerContainers>>

interface EnvTabBarProps {
  app: Application
  envTabs: EnvTabItem[]
  activeEnvId?: string
  runtimeRows: ApplicationRuntimeConfig[]
  environments: Environment[]
  availableEnvsToAdd: Environment[]
  canEdit: boolean
  onSwitchEnv: (envId: string) => void
  onSelectOnboardEnv: (env: Environment) => void
}

/**
 * 环境胶囊选项卡：胶囊分段 + 运行状态灯 + 按权限门控的「接入环境」入口。
 */
function resolveHostEnvHealth(cached?: HostDockerCache): EnvTabHealth {
  if (!cached) {
    return { state: 'unknown', tip: ['Docker 主机环境（进入后探测容器状态）'] }
  }
  const containers = cached.containers ?? []
  const hostErrors = cached.host_errors ?? []
  const running = containers.filter((c) => c.state === 'running').length
  if (hostErrors.length > 0) {
    return {
      state: 'error',
      tip: [`Docker 主机探测异常（${hostErrors.length} 台主机失败）`],
      replicas: containers.length > 0 ? `${running}/${containers.length}` : undefined,
    }
  }
  if (containers.length === 0) {
    return { state: 'undeployed', tip: ['Docker 主机环境：暂未检测到运行容器'] }
  }
  const unhealthy = containers.some((c) => c.state === 'exited' || c.state === 'dead')
  if (unhealthy || running < containers.length) {
    return {
      state: unhealthy ? 'error' : 'degraded',
      tip: [`Docker 主机容器：${running}/${containers.length} 运行中`],
      replicas: `${running}/${containers.length}`,
    }
  }
  return {
    state: 'ok',
    tip: [`Docker 主机运行正常（${running}/${containers.length} 容器）`],
    replicas: `${running}/${containers.length}`,
  }
}

export default function EnvTabBar({
  app,
  envTabs,
  activeEnvId,
  runtimeRows,
  environments,
  availableEnvsToAdd,
  canEdit,
  onSwitchEnv,
  onSelectOnboardEnv,
}: EnvTabBarProps) {
  const queryClient = useQueryClient()
  const activeEnvObj = environments.find((env) => env.id === activeEnvId)
  const isActiveHostEnv = activeEnvObj?.env_type === 'host'
  const showAddEnv = canEdit && (availableEnvsToAdd.length > 0 || isActiveHostEnv)
  if (envTabs.length === 0 && !showAddEnv) return null

  const takeoverActive = app.takeover?.status === 'registered'
  const envTagOf = (envId: string): string | null => {
    if (!takeoverActive) return null
    if (app.takeover?.environment_id === envId) return '已接管'
    if (
      app.gitops?.environment_id === envId ||
      app.gitops_bindings?.some((b) => b.environment_id === envId)
    )
      return '已毕业'
    return null
  }

  return (
    <div className="ud-env-tabbar">
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
        {envTabs.length > 0 && (
          <div role="tablist" aria-label="应用环境" className="ud-env-seg">
            {envTabs.map((e) => {
              const active = e.id === activeEnvId
              const tag = envTagOf(e.id)
              const envObj = environments.find((env) => env.id === e.id)
              const isHost = envObj?.env_type === 'host'
              const rows = runtimeRows.filter((r) => r.environment_id === e.id)
              const health = isHost
                ? resolveHostEnvHealth(
                    queryClient.getQueryData<HostDockerCache>([
                      'host-docker-containers',
                      app.id,
                      e.id,
                    ]),
                  )
                : envTabHealth(rows)
              const production =
                app.deployment_locations?.some((l) => l.environment_id === e.id && l.is_production) ||
                Boolean(envObj?.is_production)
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
        {showAddEnv &&
          (takeoverActive ? (
            <Tooltip title="当前环境正在接管托管中，请先完成毕业后再接入新环境">
              <Button size="small" type="dashed" icon={<PlusOutlined />} disabled data-testid="add-env-btn">
                接入环境
              </Button>
            </Tooltip>
          ) : availableEnvsToAdd.length === 0 ? (
            <Tooltip title="暂无其他可用的 Docker 主机环境，请先前往「环境管理」新建主机环境">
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
                      {env.env_type === 'host' && (
                        <span className="ud-env-seg-prod is-neutral" style={{ fontSize: 11 }}>
                          Docker 主机
                        </span>
                      )}
                      {env.is_production && (
                        <span className="ud-env-seg-prod" style={{ fontSize: 11 }}>
                          生产
                        </span>
                      )}
                    </Space>
                  ),
                  onClick: () => onSelectOnboardEnv(env),
                })),
              }}
            >
              <Button size="small" type="dashed" icon={<PlusOutlined />} data-testid="add-env-btn">
                接入环境
              </Button>
            </Dropdown>
          ))}
      </div>
      <Tooltip
        title={`环境概览、发布记录、构建配置、部署配置、${isActiveHostEnv ? 'Docker 容器' : 'Pods'} 与构建流程均按环境独立隔离；成员管理为应用级共享。`}
      >
        <span className="ud-env-tabbar-hint" style={{ cursor: 'help' }}>
          各环境配置独立
        </span>
      </Tooltip>
    </div>
  )
}
