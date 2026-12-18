import { PlusOutlined } from '@ant-design/icons'
import { Button, Dropdown, Space, Tooltip } from 'antd'
import type { Application, ApplicationRuntimeConfig } from '../../types/application'
import type { Environment } from '../../types/environment'
import { envTabHealth, type EnvTabItem } from './applicationDetailUtils'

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
  const showAddEnv = canEdit && availableEnvsToAdd.length > 0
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
              const rows = runtimeRows.filter((r) => r.environment_id === e.id)
              const health = envTabHealth(rows)
              const production =
                app.deployment_locations?.some((l) => l.environment_id === e.id && l.is_production) ||
                environments.some((env) => env.id === e.id && env.is_production)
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
      <span className="ud-env-tabbar-hint">
        环境独立：环境概览 / 部署历史 / 构建配置 / 部署配置 / Pods / 流水线按环境隔离；成员管理为应用级共享
      </span>
    </div>
  )
}
