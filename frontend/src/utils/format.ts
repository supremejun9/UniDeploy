import dayjs from 'dayjs'

export function formatDuration(seconds: number | null | undefined): string {
  if (seconds === null || seconds === undefined || !Number.isFinite(seconds)) return '-'
  const total = Math.max(0, Math.round(seconds))
  if (total < 60) return `${total}s`
  if (total < 3600) {
    const m = Math.floor(total / 60)
    const s = total % 60
    return s > 0 ? `${m}m ${s}s` : `${m}m`
  }
  // 超过 1 小时升为 h/m，避免 MTTR 3476m 这类不可读的大分钟数（审查设计项 9）
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  return m > 0 ? `${h}h ${m}m` : `${h}h`
}

export function formatSize(bytes: number | null | undefined): string {
  if (bytes === null || bytes === undefined || !Number.isFinite(bytes) || bytes <= 0) return '-'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let value = bytes
  let i = 0
  while (value >= 1024 && i < units.length - 1) {
    value /= 1024
    i++
  }
  return `${value.toFixed(value >= 100 || i === 0 ? 0 : 1)} ${units[i]}`
}

/** 行首日志时间戳：[2026-12-07 10:11:46Z] / [2026-12-07 18:11:46+08:00] / 旧日志 [2026-12-07 03:34:05] */
const LOG_TS_RE = /^\[(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2}(?:\.\d+)?)(Z|[+-]\d{2}:\d{2})?\]/

/**
 * 把后端日志行首的时间戳换算为浏览器本地时区（B3）。
 * 无偏移的旧日志由后端在 UTC 容器内生成，按 UTC 解析；显式偏移以偏移为准。
 */
export function localizeLogTimestamp(line: string): string {
  const m = LOG_TS_RE.exec(line)
  if (!m) return line
  const zone = m[3] ?? 'Z'
  const parsed = dayjs(`${m[1]}T${m[2]}${zone}`)
  if (!parsed.isValid()) return line
  return `[${parsed.format('YYYY-MM-DD HH:mm:ss')}]${line.slice(m[0].length)}`
}

/** 记录按天分组标签（今天 / 昨天 / 具体日期），供发布历史与构建历史复用 */
export function dayLabel(value: string): string {
  if (!value) return '-'
  const d = dayjs(value)
  if (!d.isValid()) return '-'
  if (d.isSame(dayjs(), 'day')) return `今天 · ${d.format('M 月 D 日')}`
  if (d.isSame(dayjs().subtract(1, 'day'), 'day')) return `昨天 · ${d.format('M 月 D 日')}`
  return d.format('YYYY 年 M 月 D 日')
}

export function groupByDay<T>(items: T[], getDate: (item: T) => string): { label: string; rows: T[] }[] {
  const groups: { label: string; rows: T[] }[] = []
  for (const item of items) {
    const label = dayLabel(getDate(item))
    const last = groups[groups.length - 1]
    if (last?.label === label) last.rows.push(item)
    else groups.push({ label, rows: [item] })
  }
  return groups
}
