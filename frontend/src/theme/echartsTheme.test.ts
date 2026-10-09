import { describe, expect, it } from 'vitest'
import { ensureUdChartTheme } from './echartsTheme'

describe('echartsTheme', () => {
  it('注册幂等，重复调用不抛错', () => {
    expect(() => {
      ensureUdChartTheme()
      ensureUdChartTheme()
    }).not.toThrow()
  })
})
