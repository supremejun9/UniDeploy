import { describe, expect, it } from 'vitest'
import dayjs from 'dayjs'
import { formatDuration, localizeLogTimestamp } from './format'

describe('formatDuration', () => {
  it('分钟级保持 m/s', () => {
    expect(formatDuration(45)).toBe('45s')
    expect(formatDuration(90)).toBe('1m 30s')
    expect(formatDuration(3476)).toBe('57m 56s')
  })

  it('超过 1 小时升为 h/m，避免大分钟数', () => {
    expect(formatDuration(3600)).toBe('1h')
    expect(formatDuration(7200)).toBe('2h')
    expect(formatDuration(7455)).toBe('2h 4m')
    // 审查中的 3476m41s / 1245m35s 应为 57h 56m / 20h 45m
    expect(formatDuration(3476 * 60 + 41)).toBe('57h 56m')
    expect(formatDuration(1245 * 60 + 35)).toBe('20h 45m')
  })
})

describe('localizeLogTimestamp', () => {
  it('带偏移的时间戳换算为浏览器本地时区', () => {
    const expected = dayjs('2026-12-07T10:11:46Z').format('YYYY-MM-DD HH:mm:ss')
    expect(localizeLogTimestamp('[2026-12-07 10:11:46Z] build ok')).toBe(`[${expected}] build ok`)
    expect(localizeLogTimestamp('[2026-12-07T18:11:46+08:00] step')).toBe(
      `[${dayjs('2026-12-07T18:11:46+08:00').format('YYYY-MM-DD HH:mm:ss')}] step`,
    )
  })

  it('无时区的旧日志按 UTC 换算（后端容器默认 UTC）', () => {
    const expected = dayjs('2026-12-07T10:11:46Z').format('YYYY-MM-DD HH:mm:ss')
    expect(localizeLogTimestamp('[2026-12-07 10:11:46] build ok')).toBe(`[${expected}] build ok`)
    expect(localizeLogTimestamp('plain line')).toBe('plain line')
  })
})
