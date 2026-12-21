import type { ScannedDeployment, TakeoverTaskItem } from '../../types/takeover'

export const syncStatusMeta = {
  pending: { color: 'warning', label: '已接管，未同步' },
  syncing: { color: 'processing', label: '已接管，同步中' },
  synced: { color: 'success', label: '已接管，已同步' },
  failed: { color: 'error', label: '已接管，同步失败' },
  unknown: { color: 'warning', label: '同步结果待确认' },
} satisfies Record<Exclude<TakeoverTaskItem['sync_status'], '' | undefined>, { color: string; label: string }>

export const resourceKey = (d: ScannedDeployment) => `${d.namespace}/${d.name}`
export const systemNamespace = (ns: string) =>
  /^(kube-|cattle-|fleet-|kubesphere-|argocd$|cert-manager$)/.test(ns)
export const resourceStatus = (d: ScannedDeployment) =>
  d.platform_managed
    ? 'platform'
    : d.already_managed
      ? 'managed'
      : d.owner_referenced
        ? 'owned'
        : !d.matched_template
          ? 'unmatched'
          : d.has_hpa || (d.plaintext_sensitive_env?.length ?? 0) > 0
            ? 'blocked'
            : 'ready'
export interface Preferences {
  env?: string
  q: string
  namespace: string
  status: string
  template: string
  hideSystem: boolean
  page: number
  pageSize: number
  tab: string
}
export const defaults: Preferences = {
  q: '',
  namespace: '',
  status: '',
  template: '',
  hideSystem: true,
  page: 1,
  pageSize: 20,
  tab: 'resources',
}
export function readPreferences(key: string): Preferences {
  try {
    const p = JSON.parse(localStorage.getItem(key) || '{}')
    if (!p || typeof p !== 'object') return { ...defaults }
    return {
      env: typeof p.env === 'string' ? p.env : undefined,
      q: typeof p.q === 'string' ? p.q : '',
      namespace: typeof p.namespace === 'string' ? p.namespace : '',
      status: ['', 'ready', 'blocked', 'managed', 'owned', 'unmatched', 'platform'].includes(p.status)
        ? p.status
        : '',
      template: typeof p.template === 'string' ? p.template : '',
      hideSystem: typeof p.hideSystem === 'boolean' ? p.hideSystem : true,
      page: Number.isInteger(p.page) && p.page > 0 ? p.page : 1,
      pageSize: [20, 50, 100].includes(p.pageSize) ? p.pageSize : 20,
      tab: p.tab === 'tasks' ? 'tasks' : 'resources',
    }
  } catch {
    return { ...defaults }
  }
}
export function filterResources(rows: ScannedDeployment[], p: Preferences) {
  const q = p.q.trim().toLowerCase()
  return rows.filter(
    (d) =>
      (!p.hideSystem || !systemNamespace(d.namespace)) &&
      (!p.namespace || d.namespace === p.namespace) &&
      (!p.status || resourceStatus(d) === p.status) &&
      (!p.template || d.matched_template === p.template) &&
      (!q || `${d.name} ${d.namespace} ${d.image}`.toLowerCase().includes(q)),
  )
}
