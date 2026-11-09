import { describe, expect, it } from 'vitest'
import {
  alpha,
  colors,
  durations,
  easing,
  fontMono,
  glass,
  gradients,
  hexToRgba,
  pipelineNodeTypes,
  pipelineStatus,
  radius,
  shadows,
} from './tokens'

const HEX = /^#[0-9A-Fa-f]{6}$/

describe('tokens', () => {
  it('色板全部为合法 6 位 hex', () => {
    for (const v of Object.values(colors)) {
      expect(v).toMatch(HEX)
    }
  })

  it('关键取值与 spec 一致', () => {
    expect(colors.primary).toBe('#2563EB')
    expect(colors.primarySecondary).toBe('#1D4ED8')
    expect(colors.accent).toBe('#1E40AF')
    expect(colors.success).toBe('#16A34A')
    expect(colors.warning).toBe('#D97706')
    expect(colors.error).toBe('#DC2626')
    expect(colors.neutral).toBe('#71717A')
  })

  it('品牌渐变包含主色与辅色', () => {
    expect(gradients.brand).toContain(colors.primary)
    expect(gradients.brand).toContain(colors.primarySecondary)
  })

  it('动效时长与曲线', () => {
    expect(durations).toEqual({ fast: 150, base: 250, slow: 400 })
    expect(easing).toBe('cubic-bezier(0.22, 1, 0.36, 1)')
  })

  it('实色卡片规范', () => {
    expect(glass.background).toBe('#FFFFFF')
    expect(glass.border).toBe('1px solid rgba(226, 232, 240, 0.8)')
    expect(radius.card).toBe(16)
  })

  it('卡片阴影：slate 中性双层', () => {
    expect(shadows.card).toContain('rgba(15, 23, 42')
    expect(shadows.cardHover).toContain('rgba(15, 23, 42')
  })

  it('半透明体系档位', () => {
    expect(alpha.primarySoftBg).toBe('rgba(37, 99, 235, 0.06)')
    expect(alpha.container).toBe('#FFFFFF')
    expect(alpha.elevated).toBe('#FFFFFF')
  })

  it('等宽字体栈', () => {
    expect(fontMono).toContain('JetBrains Mono')
  })

  it('hexToRgba 派生透明色', () => {
    expect(hexToRgba('#4F46E5', 0.18)).toBe('rgba(79, 70, 229, 0.18)')
    expect(hexToRgba('#16A34A', 0)).toBe('rgba(22, 163, 74, 0)')
  })

  it('流水线状态色：合法 hex + softBg 合法 rgba', () => {
    const KEYS = ['pending', 'running', 'success', 'failed', 'skipped', 'aborted', 'approval'] as const
    for (const k of KEYS) {
      expect(pipelineStatus[k].color).toMatch(HEX)
      expect(pipelineStatus[k].softBg).toMatch(/^rgba\(/)
    }
  })

  it('流水线状态色：skipped 与 pending 视觉可区分', () => {
    expect(pipelineStatus.skipped.color).not.toBe(pipelineStatus.pending.color)
    expect(pipelineStatus.skipped.color).toBe('#94A3B8')
  })

  it('流水线状态色：关键取值锚定（与全局语义色同源）', () => {
    expect(pipelineStatus.running.color).toBe(colors.running)
    expect(pipelineStatus.success.color).toBe(colors.success)
    expect(pipelineStatus.failed.color).toBe(colors.error)
    expect(pipelineStatus.aborted.color).toBe(colors.warning)
    expect(pipelineStatus.pending.color).toBe(colors.neutral)
    expect(pipelineStatus.approval.color).toBe('#9333EA')
  })

  it('流水线节点类型色：合法 hex 且七种类型齐备', () => {
    const KEYS = ['shell', 'gitClone', 'buildkit', 'argocd', 'ssh', 'notify', 'approval'] as const
    for (const k of KEYS) {
      expect(pipelineNodeTypes[k]).toMatch(HEX)
    }
  })
})
