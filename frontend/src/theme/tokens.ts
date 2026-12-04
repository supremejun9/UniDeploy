// UniDeploy 浅色设计体系：白底蓝色导航、白色卡片与蓝色操作强调。
// 主题取色统一维护于此，并与 motion.css 的变量保持一致。

// slate 灰阶（Tailwind 原值）：组件内不再散落硬编码灰系
export const slate = {
  50: '#F8FAFC',
  100: '#F1F5F9',
  200: '#E2E8F0',
  300: '#CBD5E1',
  400: '#94A3B8',
  500: '#64748B',
  600: '#475569',
  700: '#334155',
  900: '#0F172A',
} as const

// amber 档：审批/中止等警告语义的底色与加深文字
export const amber = { 100: '#FEF3C7', 600: '#D97706', 700: '#B45309', 800: '#92400E' } as const

// rose 档：失败语义的浅底与加深文字（600 档即 colors.error 之外的一档）
export const rose = { 50: '#FEF2F2', 700: '#BE123C' } as const

export const colors = {
  primary: '#2563EB',
  primarySecondary: '#1D4ED8',
  accent: '#1E40AF',
  // 文本三档对齐 slate：900/600/500（白底对比度均 ≥ 4.5:1，满足 WCAG AA 正文要求）
  textPrimary: slate[900],
  textSecondary: slate[600],
  textTertiary: slate[500],
  // 状态语义色对齐 Tailwind 系列：success=emerald-600 / warning=amber-600 / error=rose-600 /
  // running=blue-600 / neutral=slate-500，600 档降饱和
  success: '#059669',
  running: '#2563EB',
  warning: '#D97706',
  error: '#E11D48',
  neutral: slate[500],
} as const

// 暗色文本三档：与 motion.css :root[data-theme='dark'] 对齐，深底对比度均满足 AA
export const darkText = {
  primary: '#E2E8F0',
  secondary: '#94A3B8',
  tertiary: '#7D8CA3',
} as const

export const sidebar = {
  backgroundStart: '#FFFFFF',
  backgroundEnd: '#FFFFFF',
  // 菜单激活态：蓝底 blue-50 + 亮蓝 brand；未激活 slate-600，悬停 slate-100
  selected: '#EFF6FF',
  hover: '#F1F5F9',
  text: '#475569',
  brand: '#2563EB',
  brandEnd: '#1D4ED8',
} as const

export const gradients = {
  brand: `linear-gradient(135deg, ${colors.primary} 0%, ${colors.primarySecondary} 100%)`,
  brandWide: `linear-gradient(90deg, ${colors.primary} 0%, ${colors.accent} 100%)`,
  // 全站背景基底：纯白大背景，白卡靠细边框与双层阴影区分轮廓
  page: 'linear-gradient(180deg, #FFFFFF 0%, #FFFFFF 100%)',
} as const

// 主色的透明度变体（底色/表头等弱化场景）；容器档位为实色白
export const alpha = {
  primarySoftBg: 'rgba(37, 99, 235, 0.06)',
  container: '#FFFFFF',
  elevated: '#FFFFFF',
} as const

// 阴影：slate 细边框 + 双层（近距 shadow-sm 撑边界 + 远距软阴影撑体积），不染品牌色
export const shadows = {
  card: '0 1px 2px rgba(15, 23, 42, 0.05), 0 4px 16px rgba(15, 23, 42, 0.03)',
  cardHover: '0 2px 4px rgba(15, 23, 42, 0.06), 0 8px 24px rgba(15, 23, 42, 0.08)',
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

// 实色白卡：slate-200/80 细边在纯白底上撑出边界（与 motion.css --ud-glass-border 对齐）
export const glass = {
  background: '#FFFFFF',
  border: '1px solid rgba(226, 232, 240, 0.8)',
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
  skipped: { color: slate[400], softBg: hexToRgba(slate[400], 0.08) },
  aborted: { color: colors.warning, softBg: hexToRgba(colors.warning, 0.08) },
  /** 预留：审批挂起高亮（甘特时间线/状态条用，复用 approval 节点类型色） */
  approval: { color: pipelineNodeTypes.approval, softBg: hexToRgba(pipelineNodeTypes.approval, 0.08) },
} as const

export type PipelineStatusKey = keyof typeof pipelineStatus

// ── 内联样式专用（P1-5 暗黑模式）──────────────────────────────
// DOM 内联样式引用 CSS 变量，暗色经 motion.css :root[data-theme='dark'] 自动适配；
// antd ConfigProvider / echarts 等非 DOM 场景仍直接使用上方 hex（算法自行派生深色）。
export const ui = {
  textPrimary: 'var(--ud-text-primary)',
  textSecondary: 'var(--ud-text-secondary)',
  textTertiary: 'var(--ud-text-tertiary)',
  /** 危险/错误文字：浅色 rose-700、暗色 rose-400，深底可读；底色仍用 colors.error */
  dangerText: 'var(--ud-danger-text)',
  // 语义文字色：随主题切换（暗色换 400 档），用于状态数字/标签等小字
  successText: 'var(--ud-success)',
  runningText: 'var(--ud-running)',
  warningText: 'var(--ud-warning)',
  errorText: 'var(--ud-error)',
  neutral: 'var(--ud-neutral)',
  containerBg: 'var(--ud-glass-bg)',
  border: '1px solid var(--ud-glass-border)',
  subtleBg: 'var(--ud-bg-subtle)',
  faintBg: 'var(--ud-bg-faint)',
} as const
