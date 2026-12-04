import type {
  Application,
  ApplicationGitOpsBinding,
  TakeoverBinding,
} from '../types/application'

/** 按环境解析后的绑定形态：接管绑定 / 主绑定 / 绑定表行 */
export type ApplicationEnvironmentBinding =
  | TakeoverBinding
  | NonNullable<Application['gitops']>
  | ApplicationGitOpsBinding

/**
 * 解析当前环境的 GitOps 绑定，优先级：
 * 1. 该环境接管进行中 → takeover；
 * 2. application_gitops_bindings 中该环境的行（多环境权威来源）；
 * 3. 兼容存量数据回退 applications.gitops 主绑定。
 * 无匹配返回 undefined（非绑定环境，走标准部署路径）。
 */
export function resolveEnvironmentBinding(
  app: Application | undefined,
  environmentId?: string,
): ApplicationEnvironmentBinding | undefined {
  if (!app) return undefined
  if (!environmentId) return app.takeover ?? app.gitops
  if (app.takeover?.environment_id === environmentId) return app.takeover
  const fromTable = app.gitops_bindings?.find((b) => b.environment_id === environmentId)
  if (fromTable) return fromTable
  if (app.gitops?.environment_id === environmentId) return app.gitops
  return undefined
}
