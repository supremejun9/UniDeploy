import type { Application, ApplicationRuntimeConfig } from '../../types/application'
import type { Environment } from '../../types/environment'

export interface EnvTabItem {
  id: string
  name: string
}

export interface EnvTabHealth {
  state: 'ok' | 'degraded' | 'error' | 'undeployed' | 'hibernated' | 'unknown'
  tip: string[]
  replicas?: string
}

export interface PodsBadge {
  text: string
  healthy: boolean
}

export function getValidDetailTabs(artifactsEnabled: boolean): string[] {
  return artifactsEnabled
    ? [
        'overview',
        'deployments',
        'pipeline',
        'configfiles',
        'secrets',
        'settings',
        'buildconf',
        'deployconf',
        'pods',
        'docker',
        'artifacts',
        'members',
      ]
    : [
        'overview',
        'deployments',
        'pipeline',
        'configfiles',
        'secrets',
        'settings',
        'buildconf',
        'deployconf',
        'pods',
        'docker',
        'members',
      ]
}

/**
 * 环境选项卡数据源：四路合并（部署位置 / 集群运行态 / GitOps与接管绑定 / 用户主动预接入环境），
 * 名称以 locations/runtime 行为准，缺名称时回退环境字典或环境 ID。
 */
export function buildEnvTabs(
  app: Application | undefined,
  runtimeRows: ApplicationRuntimeConfig[] | undefined,
  environments: Environment[] | undefined,
  extraEnvIds: string[],
  requestedEnv: string,
): EnvTabItem[] {
  const names = new Map<string, string>()
  const order: string[] = []
  const envNamesById = new Map((environments ?? []).map((e) => [e.id, e.name]))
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
  for (const r of runtimeRows ?? []) push(r.environment_id, r.environment_name)
  for (const b of app?.gitops_bindings ?? []) push(b.environment_id)
  push(app?.gitops?.environment_id)
  push(app?.takeover?.environment_id)
  for (const extraId of extraEnvIds) {
    if (envNamesById.has(extraId)) push(extraId, envNamesById.get(extraId))
  }
  if (requestedEnv && envNamesById.has(requestedEnv)) {
    push(requestedEnv, envNamesById.get(requestedEnv))
  }
  const envById = new Map((environments ?? []).map((e) => [e.id, e]))
  const items = order.map((envId, idx) => ({
    id: envId,
    name: names.get(envId) || envNamesById.get(envId) || envId,
    idx,
    meta: envById.get(envId),
  }))
  items.sort((a, b) => {
    const sa = a.meta?.sort_order ?? 0
    const sb = b.meta?.sort_order ?? 0
    if (sa !== sb) return sa - sb
    if (a.meta?.created_at && b.meta?.created_at && a.meta.created_at !== b.meta.created_at) {
      return a.meta.created_at.localeCompare(b.meta.created_at)
    }
    return a.idx - b.idx
  })
  return items.map(({ id, name }) => ({ id, name }))
}

/** 默认环境口径：若环境字典定义了 sort_order 则优先取排序首项，否则保持部署位置首项固定不漂移 */
export function resolveDefaultEnvId(
  app: Application | undefined,
  envTabs: EnvTabItem[],
  environments?: Environment[],
): string | undefined {
  const hasExplicitSort = (environments ?? []).some((e) => (e.sort_order ?? 0) !== 0)
  if (hasExplicitSort && envTabs.length > 0) {
    return envTabs[0]?.id
  }
  return (
    app?.deployment_locations?.[0]?.environment_id ||
    app?.takeover?.environment_id ||
    app?.gitops?.environment_id ||
    app?.gitops_bindings?.[0]?.environment_id ||
    envTabs[0]?.id
  )
}

/** 环境胶囊健康汇总：多条命名空间运行行取最差状态（error > degraded > undeployed > hibernated > ok） */
export function envTabHealth(rows: ApplicationRuntimeConfig[]): EnvTabHealth {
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
    if (r.desired_replicas === 0 && r.ready_replicas === 0) {
      tip.push(`${r.namespace}：已休眠 (0/0)`)
    } else {
      tip.push(`${r.namespace}：${r.ready_replicas}/${r.desired_replicas}`)
    }
  }
  if (hasDeployed && state === 'ok' && desired === 0 && ready === 0) {
    return { state: 'hibernated', tip, replicas: '已休眠 (0/0)' }
  }
  return { state, tip, replicas: hasDeployed ? `${ready}/${desired}` : undefined }
}

/** Pods Tab 实时徽标（当前环境）：无运行记录时不展示数字 */
export function computePodsBadge(envRows: ApplicationRuntimeConfig[]): PodsBadge | null {
  const live = envRows.filter((r) => !r.not_found && !r.error)
  if (live.length === 0) return null
  const ready = live.reduce((sum, r) => sum + r.ready_replicas, 0)
  const desired = live.reduce((sum, r) => sum + r.desired_replicas, 0)
  return { text: `${ready}/${desired}`, healthy: desired > 0 && ready >= desired }
}
