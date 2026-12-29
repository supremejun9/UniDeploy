// 漂移护栏：tokens.ts 与 motion.css 的 :root 变量是双份手维护，此测试锁定两者互现
import { describe, expect, it } from 'vitest'
// @ts-expect-error 项目未安装 @types/node，vitest 运行于 Node 故运行时可用
import { readFileSync } from 'node:fs'
// @ts-expect-error node 模块类型未安装，同上
import { resolve } from 'node:path'
import { colors, durations, easing, glass, gradients } from './tokens'

// 从项目根解析源文件；不可用 new URL(..., import.meta.url)——vite 会将其识别为静态资产引用而失效
// token/基底/通用工具类在 motion.css，仪表盘页面样式已拆到 dashboard.css，两者拼一起做漂移校验
// 变量本身由 tokens.generated.css 提供（由 gen:cssvars 生成），一并读入
// @ts-expect-error process 类型随 @types/node 缺失
const css = readFileSync(resolve(process.cwd(), 'src/theme/motion.css'), 'utf8') +
  // @ts-expect-error process 类型随 @types/node 缺失
  readFileSync(resolve(process.cwd(), 'src/theme/dashboard.css'), 'utf8') +
  // @ts-expect-error process 类型随 @types/node 缺失
  readFileSync(resolve(process.cwd(), 'src/theme/tokens.generated.css'), 'utf8')

function cssVar(name: string): string {
  const m = css.match(new RegExp(`--${name}:\\s*([^;]+);`))
  if (!m) throw new Error(`motion.css 缺少 --${name}`)
  return m[1].trim()
}

function cssVarIn(block: string, name: string): string {
  const m = block.match(new RegExp(`--${name}:\\s*([^;]+);`))
  if (!m) throw new Error(`motion.css 暗色块缺少 --${name}`)
  return m[1].trim()
}

/** WCAG 相对亮度与对比度：用于锁定语义文字在浅/暗底上的 AA 可读性 */
function hexLuminance(hex: string): number {
  const raw = hex.replace('#', '')
  const channels = [0, 2, 4].map((i) => parseInt(raw.slice(i, i + 2), 16) / 255)
  const linear = channels.map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4))
  return 0.2126 * linear[0] + 0.7152 * linear[1] + 0.0722 * linear[2]
}

function contrastRatio(foreground: string, background: string): number {
  const [light, dark] = [hexLuminance(foreground), hexLuminance(background)].sort((a, b) => b - a)
  return (light + 0.05) / (dark + 0.05)
}

describe('motion.css 与 tokens 漂移护栏', () => {
  it('色板变量与 tokens.colors 一致（大小写不敏感）', () => {
    expect(cssVar('ud-primary').toLowerCase()).toBe(colors.primary.toLowerCase())
    expect(cssVar('ud-primary-secondary').toLowerCase()).toBe(colors.primarySecondary.toLowerCase())
    expect(cssVar('ud-accent').toLowerCase()).toBe(colors.accent.toLowerCase())
    expect(cssVar('ud-text-primary').toLowerCase()).toBe(colors.textPrimary.toLowerCase())
    expect(cssVar('ud-text-secondary').toLowerCase()).toBe(colors.textSecondary.toLowerCase())
    expect(cssVar('ud-text-tertiary').toLowerCase()).toBe(colors.textTertiary.toLowerCase())
    expect(cssVar('ud-success').toLowerCase()).toBe(colors.success.toLowerCase())
    expect(cssVar('ud-warning').toLowerCase()).toBe(colors.warning.toLowerCase())
    expect(cssVar('ud-error').toLowerCase()).toBe(colors.error.toLowerCase())
    expect(cssVar('ud-neutral').toLowerCase()).toBe(colors.neutral.toLowerCase())
  })

  it('时长/缓动/玻璃档位与 tokens 一致', () => {
    expect(cssVar('ud-easing')).toBe(easing)
    expect(cssVar('ud-dur-fast')).toBe(`${durations.fast}ms`)
    expect(cssVar('ud-dur-base')).toBe(`${durations.base}ms`)
    expect(cssVar('ud-dur-slow')).toBe(`${durations.slow}ms`)
    expect(cssVar('ud-glass-bg').toLowerCase()).toBe(glass.background.toLowerCase())
    // CSS 变量只存颜色值，glass.border 是完整 border 简写，取其颜色部分比较
    expect(cssVar('ud-glass-border').toLowerCase()).toBe(
      glass.border.replace(/^1px solid\s*/i, '').toLowerCase(),
    )
  })

  it('收编工具类存在（部署历史行高亮 / 登录页 chips）与降级块', () => {
    expect(css).toContain('.deployment-row-highlight')
    expect(css).toContain('.ud-chip')
    expect(css).toContain('@media (prefers-reduced-motion: reduce)')
  })

  it('页面基底渐变与 tokens.gradients.page 一致（防两处手维护漂移）', () => {
    // .ud-page-bg 经 var(--ud-page-gradient) 引用，浅色值锁在 :root 与 tokens 同源
    expect(css).toMatch(/\.ud-page-bg \{[^}]*background:\s*var\(--ud-page-gradient\)/)
    expect(cssVar('ud-page-gradient').replace(/\s+/g, ' ').toLowerCase()).toBe(gradients.page.toLowerCase())
  })

  it('暗黑模式变量块存在且表面/文本档全量互换（P1-5）', () => {
    expect(css).toContain(":root[data-theme='dark']")
    const dark = css.slice(css.indexOf(":root[data-theme='dark']"))
    for (const name of [
      'ud-bg-page', 'ud-page-gradient', 'ud-bg-subtle', 'ud-bg-faint', 'ud-border',
      'ud-text-primary', 'ud-text-secondary', 'ud-text-tertiary',
      'ud-glass-bg', 'ud-surface-elevated', 'ud-glass-border', 'ud-sidebar-start', 'ud-sidebar-selected',
      'ud-warning-text', 'ud-accent-text',
    ]) {
      expect(dark).toContain(`--${name}:`)
    }
  })

  it('语义文字在浅色/暗色底上均满足 WCAG AA（4.5:1）', () => {
    const dark = css.slice(css.indexOf(":root[data-theme='dark']"))
    const lightBg = cssVar('ud-bg-page')
    const darkBg = cssVarIn(dark, 'ud-bg-page')
    for (const name of ['ud-danger-text', 'ud-warning-text', 'ud-accent-text', 'ud-info-text', 'ud-text-secondary']) {
      expect(contrastRatio(cssVar(name), lightBg)).toBeGreaterThanOrEqual(4.5)
      expect(contrastRatio(cssVarIn(dark, name), darkBg)).toBeGreaterThanOrEqual(4.5)
    }
  })
})
