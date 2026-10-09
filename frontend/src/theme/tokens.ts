// UniDeploy 克制中性浅色设计体系——唯一取色处。任何页面/组件不得硬编码主题色。
// 设计语言：Linear/Vercel 语系——indigo 单色族 + zinc 中性 + 降饱和状态色，实色卡片，无光斑无模糊。

export const colors = {
  // 品牌主色：indigo-600；渐变第二色为同族 indigo-700；accent 仅作深端（hover/流光尾）
  primary: '#4F46E5',
  primarySecondary: '#4338CA',
  accent: '#312E81',
  // 文字（zinc 系）
  textPrimary: '#18181B',
  textSecondary: '#52525B',
  textTertiary: '#A1A1AA',
  // 状态语义色（统一 600 档降饱和）
  success: '#16A34A',
  running: '#4F46E5',
  warning: '#D97706',
  error: '#DC2626',
  neutral: '#71717A',
} as const

export const gradients = {
  brand: `linear-gradient(135deg, ${colors.primary} 0%, ${colors.primarySecondary} 100%)`,
  brandWide: `linear-gradient(90deg, ${colors.primary} 0%, ${colors.accent} 100%)`,
  // 全站背景基底：纵向明度渐变，比白卡深一档以撑出卡片轮廓
  page: 'linear-gradient(180deg, #F4F4F5 0%, #EBEBEE 100%)',
} as const

// 主色的透明度变体（底色/表头等弱化场景）；容器档位为实色白
export const alpha = {
  primarySoftBg: 'rgba(79, 70, 229, 0.06)',
  container: '#FFFFFF',
  elevated: '#FFFFFF',
} as const

// 阴影中性化：极轻双层常态 + 悬浮单层加深，不染品牌色
export const shadows = {
  card: '0 1px 2px rgba(0, 0, 0, 0.04), 0 1px 3px rgba(0, 0, 0, 0.06)',
  cardHover: '0 4px 12px rgba(0, 0, 0, 0.08)',
} as const

export const radius = {
  card: 12,
  control: 8,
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

// 实色白卡：细灰边代替玻璃模糊
export const glass = {
  background: '#FFFFFF',
  border: '1px solid #E4E4E7',
} as const
