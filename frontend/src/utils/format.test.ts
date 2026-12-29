import { describe, expect, it } from 'vitest'
import dayjs from 'dayjs'
import { dayLabel, formatDuration, formatSize, localizeLogTimestamp } from './format'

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

  it('浮点秒数先四舍五入取整，避免出现长小数撑破卡片', () => {
    expect(formatDuration(766.74204499999996)).toBe('12m 47s')
    expect(formatDuration(27.4)).toBe('27s')
    expect(formatDuration(59.8)).toBe('1m')
    expect(formatDuration(-5)).toBe('0s')
    expect(formatDuration(Number.NaN)).toBe('-')
    expect(formatDuration(Number.POSITIVE_INFINITY)).toBe('-')
  })
})

describe('formatSize', () => {
  it('字节单位自动进位且零/负/非法值返回 -', () => {
    expect(formatSize(0)).toBe('-')
    expect(formatSize(-10)).toBe('-')
    expect(formatSize(null)).toBe('-')
    expect(formatSize(512)).toBe('512 B')
    expect(formatSize(2048)).toBe('2.0 KB')
    expect(formatSize(150 * 1024 * 1024)).toBe('150 MB')
  })
})

describe('dayLabel', () => {
  it('非法或空日期字符串安全降级为 -，不渲染 Invalid Date', () => {
    expect(dayLabel('')).toBe('-')
    expect(dayLabel('not-a-date')).toBe('-')
    expect(dayLabel(dayjs().toISOString())).toMatch(/^今天 · /)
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
