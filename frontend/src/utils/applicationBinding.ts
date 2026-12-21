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

/**
 * S9：从本环境 GitOps values.yaml 解析顶层 image.tag（纯 GitOps 单一真相源），
 * 避免接管或发布后误取历史失败部署记录里的旧 Tag。
 */
export function extractExpectedImageTag(yamlContent?: string | null): string | undefined {
  if (!yamlContent) return undefined
  let inImageBlock = false
  let imageIndent = -1
  for (const rawLine of yamlContent.split(/\r?\n/)) {
    const trimmed = rawLine.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const indent = rawLine.length - rawLine.trimStart().length
    if (indent === 0) {
      inImageBlock = /^image\s*:/.test(trimmed)
      imageIndent = inImageBlock ? 0 : -1
      continue
    }
    if (inImageBlock && indent > imageIndent) {
      const m = /^tag\s*:\s*(.+)$/.exec(trimmed)
      if (m) {
        const cleaned = m[1].replace(/\s+#.*$/, '').trim().replace(/^['"]|['"]$/g, '').trim()
        return cleaned || undefined
      }
    }
  }
  return undefined
}
