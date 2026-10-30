// UniDeploy 浅色设计体系：白底紫色导航、白色卡片与蓝色操作强调。
// 主题取色统一维护于此，并与 motion.css 的变量保持一致。

export const colors = {
  primary: '#2563EB',
  primarySecondary: '#1D4ED8',
  accent: '#1E40AF',
  textPrimary: '#182A24',
  textSecondary: '#617183',
  textTertiary: '#81918B',
  // 状态语义色（统一 600 档降饱和）
  success: '#16A34A',
  running: '#2563EB',
  warning: '#D97706',
  error: '#DC2626',
  neutral: '#71717A',
} as const

export const sidebar = {
  backgroundStart: '#FFFFFF',
  backgroundEnd: '#FFFFFF',
  selected: '#F3EFFF',
  hover: '#F5F5F5',
  text: '#18181B',
  brand: '#4F46E5',
  brandEnd: '#312E81',
} as const

export const gradients = {
  brand: `linear-gradient(135deg, ${colors.primary} 0%, ${colors.primarySecondary} 100%)`,
  brandWide: `linear-gradient(90deg, ${colors.primary} 0%, ${colors.accent} 100%)`,
  // 全站背景基底：纵向明度渐变，比白卡深一档以撑出卡片轮廓
  page: 'linear-gradient(180deg, #F4F7F5 0%, #EEF3F0 100%)',
} as const

// 主色的透明度变体（底色/表头等弱化场景）；容器档位为实色白
export const alpha = {
  primarySoftBg: 'rgba(37, 99, 235, 0.06)',
  container: '#FFFFFF',
  elevated: '#FFFFFF',
} as const

// 阴影中性化：极轻双层常态 + 悬浮单层加深，不染品牌色
export const shadows = {
  card: '0 3px 16px rgba(0, 0, 0, 0.025)',
  cardHover: '0 5px 18px rgba(0, 0, 0, 0.06)',
} as const

export const radius = {
  card: 16,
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

// 实色白卡：品牌淡绿细边代替玻璃模糊（与 motion.css --ud-glass-border 对齐）
export const glass = {
  background: '#FFFFFF',
  border: '1px solid #E7EEEA',
} as const

// 终端/日志深底档：Pod 终端、日志查看器、YAML 预览共用（GitHub 深色语义，非品牌色）
export const terminal = {
  background: '#0D1117',
  foreground: '#C9D1D9',
} as const

// ── 流水线模块 token（画布节点/运行视图/甘特时间线共用）──────────────

/** 流水线节点类型主题色（节点库/画布卡片边框与图标） */
export const pipelineNodeTypes = {
  shell: '#2563EB',
  gitClone: '#0891B2',
  buildkit: '#7C3AED',
  argocd: '#16A34A',
  ssh: '#0D9488',
  notify: '#D97706',
  approval: '#9333EA',
} as const

/** 节点运行状态视觉：主色 + 浅底色；色值由全局语义色派生，skipped 用浅一档灰与 pending 区分 */
export const pipelineStatus = {
  pending: { color: colors.neutral, softBg: hexToRgba(colors.neutral, 0.08) },
  running: { color: colors.running, softBg: hexToRgba(colors.running, 0.05) },
  success: { color: colors.success, softBg: hexToRgba(colors.success, 0.08) },
  failed: { color: colors.error, softBg: hexToRgba(colors.error, 0.08) },
  skipped: { color: '#94A3B8', softBg: hexToRgba('#94A3B8', 0.08) },
  aborted: { color: colors.warning, softBg: hexToRgba(colors.warning, 0.08) },
  /** 预留：审批挂起高亮（甘特时间线/状态条用，复用 approval 节点类型色） */
  approval: { color: pipelineNodeTypes.approval, softBg: hexToRgba(pipelineNodeTypes.approval, 0.08) },
} as const

export type PipelineStatusKey = keyof typeof pipelineStatus
