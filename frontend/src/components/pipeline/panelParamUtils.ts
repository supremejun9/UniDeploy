// 触发/配置表单的参数键值对：与后端 Record<string, string> 互转的纯函数集合
export interface ParamPair {
  key: string
  value: string
}

export function pairsToRecord(pairs: ParamPair[] | undefined): Record<string, string> {
  const out: Record<string, string> = {}
  for (const pair of pairs ?? []) {
    if (pair.key?.trim()) out[pair.key.trim()] = pair.value ?? ''
  }
  return out
}

export function recordToPairs(record: Record<string, string> | undefined): ParamPair[] {
  return Object.entries(record ?? {}).map(([key, value]) => ({ key, value }))
}
