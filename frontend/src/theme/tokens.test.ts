import { describe, expect, it } from 'vitest'
import { colors, durations, easing, fontMono, glass, gradients, radius, shadows } from './tokens'

const HEX = /^#[0-9A-Fa-f]{6}$/

describe('tokens', () => {
  it('色板全部为合法 6 位 hex', () => {
    for (const v of Object.values(colors)) {
      expect(v).toMatch(HEX)
    }
  })

  it('关键取值与 spec 一致', () => {
    expect(colors.primary).toBe('#6366F1')
    expect(colors.primarySecondary).toBe('#8B5CF6')
    expect(colors.accent).toBe('#22D3EE')
    expect(colors.success).toBe('#10B981')
    expect(colors.warning).toBe('#F59E0B')
    expect(colors.error).toBe('#EF4444')
    expect(colors.neutral).toBe('#64748B')
  })

  it('品牌渐变包含主色与辅色', () => {
    expect(gradients.brand).toContain(colors.primary)
    expect(gradients.brand).toContain(colors.primarySecondary)
  })

  it('动效时长与曲线', () => {
    expect(durations).toEqual({ fast: 150, base: 250, slow: 400 })
    expect(easing).toBe('cubic-bezier(0.22, 1, 0.36, 1)')
  })

  it('玻璃卡片规范', () => {
    expect(glass.background).toBe('rgba(255, 255, 255, 0.65)')
    expect(glass.blur).toBe(12)
    expect(radius.card).toBe(14)
  })

  it('卡片阴影取主色深变体', () => {
    expect(shadows.card).toContain('rgba(79, 70, 229')
    expect(shadows.cardHover).toContain('rgba(79, 70, 229')
  })

  it('等宽字体栈', () => {
    expect(fontMono).toContain('JetBrains Mono')
  })
})
