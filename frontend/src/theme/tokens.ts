// UniDeploy 浅色玻璃设计体系——唯一取色处。任何页面/组件不得硬编码主题色。

export const colors = {
  // 品牌主色：indigo → violet 渐变；accent 仅作渐变第二色与链接 hover
  primary: '#6366F1',
  primarySecondary: '#8B5CF6',
  accent: '#22D3EE',
  // 文字
  textPrimary: '#0F172A',
  textSecondary: '#475569',
  textTertiary: '#94A3B8',
  // 状态语义色
  success: '#10B981',
  running: '#6366F1',
  warning: '#F59E0B',
  error: '#EF4444',
  neutral: '#64748B',
} as const

export const gradients = {
  brand: `linear-gradient(135deg, ${colors.primary} 0%, ${colors.primarySecondary} 100%)`,
  brandWide: `linear-gradient(90deg, ${colors.primary} 0%, ${colors.accent} 100%)`,
  // 全站背景皮肤：三段对角渐变（光斑由 motion.css 的伪元素叠加）
  // 全站背景皮肤：三段对角渐变（中段取靛蓝系浅色，避免天蓝段与卡片反差过大）
  page: 'linear-gradient(135deg, #EEF2FF 0%, #E9EDFD 50%, #F5F3FF 100%)',
} as const

// 主色的透明度变体（底色/表头等弱化场景）；浅色玻璃半透白档位也集中在此
export const alpha = {
  primarySoftBg: 'rgba(99, 102, 241, 0.06)',
  container: 'rgba(255, 255, 255, 0.85)',
  elevated: 'rgba(255, 255, 255, 0.92)',
} as const

// 阴影取主色 indigo 的深变体（indigo-600 系），不随 colors.primary 联动
export const shadows = {
  card: '0 8px 32px rgba(79, 70, 229, 0.08)',
  cardHover: '0 12px 40px rgba(79, 70, 229, 0.14)',
} as const

export const radius = {
  card: 14,
  control: 10,
} as const

export const durations = { fast: 150, base: 250, slow: 400 } as const
export const easing = 'cubic-bezier(0.22, 1, 0.36, 1)'

export const fontSans = "-apple-system, 'PingFang SC', 'Inter', sans-serif"
export const fontMono = "'JetBrains Mono', 'SF Mono', Consolas, monospace"

/** #RRGGBB → rgba(r, g, b, alpha)，供图表渐变等非 CSS 场景派生透明色 */
export function hexToRgba(hex: string, alpha: number): string {
  const n = parseInt(hex.slice(1), 16)
  return `rgba(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255}, ${alpha})`
}

export const glass = {
  background: 'rgba(255, 255, 255, 0.65)',
  border: '1px solid rgba(255, 255, 255, 0.85)',
  blur: 12,
} as const
