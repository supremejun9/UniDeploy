/** URL 分页参数安全解析：非正整数（NaN/0/负数/小数）回退默认值 */
export function pageParam(sp: URLSearchParams, key: string, fallback: number): number {
  const n = Number(sp.get(key) ?? fallback)
  return Number.isInteger(n) && n >= 1 ? n : fallback
}

export type RecordsTab = 'builds' | 'deploys'

const recordKeys = {
  builds: [
    'status',
    'application_id',
    'environment_id',
    'search',
    'created_after',
    'created_before',
    'page',
    'page_size',
  ],
  deploys: [
    'status',
    'application_id',
    'environment_id',
    'search',
    'start_time',
    'end_time',
    'page',
    'page_size',
  ],
} as const

export function readRecordFilters(params: URLSearchParams, tab: RecordsTab, embedded: boolean) {
  if (!embedded) return params
  const result = new URLSearchParams()
  const requestedTab = params.get('tab')
  const acceptsLegacy = requestedTab === null || requestedTab === tab
  for (const key of recordKeys[tab]) {
    const value = params.get(`${tab}_${key}`) ?? (acceptsLegacy ? params.get(key) : null)
    if (value !== null) result.set(key, value)
  }
  return result
}

export function updateRecordFilters(
  params: URLSearchParams,
  tab: RecordsTab,
  patch: Partial<Record<(typeof recordKeys)[RecordsTab][number], string | undefined>>,
  embedded: boolean,
) {
  const next = new URLSearchParams(params)
  const prefix = embedded ? `${tab}_` : ''
  if (embedded) {
    // 消费一次旧链接参数，避免切页签时被另一类记录读到。
    readRecordFilters(params, tab, true).forEach((value, key) => next.set(prefix + key, value))
    for (const keys of Object.values(recordKeys)) {
      for (const key of keys) next.delete(key)
    }
    next.set('tab', tab)
  }
  for (const key of recordKeys[tab]) {
    if (!(key in patch)) continue
    const value = patch[key]
    if (value) next.set(prefix + key, value)
    else next.delete(prefix + key)
  }
  return next
}
