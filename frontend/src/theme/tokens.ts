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
  // 全站背景基底：对齐仪表盘预览方案（蓝/绿双径向光晕 + 冷调纵向渐变）
  page: [
    'radial-gradient(1100px 430px at 72% -160px, rgba(37, 99, 235, 0.12), transparent 68%)',
    'radial-gradient(760px 360px at 4% 18%, rgba(16, 185, 129, 0.055), transparent 72%)',
    'linear-gradient(180deg, #FBFDFF 0%, #F3F7FD 50%, #EAF0F8 100%)',
  ].join(', '),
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

export const fontSans =
  "-apple-system, BlinkMacSystemFont, 'PingFang SC', 'Segoe UI', 'Microsoft YaHei', sans-serif"
export const fontMono = "ui-monospace, 'SF Mono', 'SFMono-Regular', Menlo, Consolas, monospace"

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
  javaCompile: '#EA580C',
  buildkit: '#7C3AED',
  murphysec: '#0284C7',
  codeql: '#4F46E5',
  sonarqube: '#0F766E',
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
  warning: { color: colors.warning, softBg: hexToRgba(colors.warning, 0.1) },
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
  /** 品牌色文字/图标：浅色 600 档、暗色 400 档，避免深底蓝字对比度不足 */
  primaryText: 'var(--ud-primary-text)',
  /** 危险/错误文字：浅色 rose-700、暗色 rose-400，深底可读；底色仍用 colors.error */
  dangerText: 'var(--ud-danger-text)',
  // 语义文字色：随主题切换（暗色换 400 档），用于状态数字/标签等小字
  successText: 'var(--ud-success)',
  runningText: 'var(--ud-running)',
  warningText: 'var(--ud-warning-text)',
  errorText: 'var(--ud-error)',
  neutral: 'var(--ud-neutral)',
  containerBg: 'var(--ud-glass-bg)',
  surface: 'var(--ud-surface)',
  surfaceElevated: 'var(--ud-surface-elevated)',
  surfaceSubtle: 'var(--ud-surface-subtle)',
  border: '1px solid var(--ud-glass-border)',
  subtleBg: 'var(--ud-bg-subtle)',
  faintBg: 'var(--ud-bg-faint)',
} as const

// ── 非 DOM 配色单一来源（canvas / 图表）──────────────────────────────
// echarts 等 canvas 场景不吃 CSS 变量，必须在 JS 里给具体 hex。
// 这里按 light/dark 各给一份，供 echartsTheme 与页面图表统一消费，
// 避免各处手写 '#60a5fa' '#262626' 之类的散落硬编码。
export type ColorMode = 'light' | 'dark'

/** 暗色语义色（400 档）：CSS 变量与图表共用，避免两处各写一份 hex */
export const darkSemantic = {
  success: '#34D399',
  running: '#60A5FA',
  primaryText: '#60A5FA',
  warning: '#FBBF24',
  error: '#FB7185',
  neutral: '#A3A3A3',
  dangerText: '#FB7185',
  warningText: '#FCD34D',
  accentText: '#C4B5FD',
  infoSoft: 'rgba(59, 130, 246, 0.12)',
  infoBorder: 'rgba(59, 130, 246, 0.3)',
  infoText: '#93C5FD',
} as const

export const chartTheme = {
  light: {
    series: [colors.primary, colors.success, colors.warning, colors.error, colors.neutral] as string[],
    axisLine: '#E4E4E7',
    splitLine: '#F4F4F5',
    axisLabel: colors.textTertiary,
    legendText: colors.textSecondary,
    tooltipBg: '#FFFFFF',
    tooltipBorder: '#E4E4E7',
    tooltipText: colors.textPrimary,
  },
  dark: {
    // 暗色系列提亮到 400 档，避免深底上 600 档发闷
    series: [
      darkSemantic.running,
      darkSemantic.success,
      darkSemantic.warning,
      darkSemantic.error,
      slate[400],
    ] as string[],
    axisLine: '#2a2a2a',
    splitLine: '#262626',
    axisLabel: '#8a8a8a',
    legendText: '#a3a3a3',
    tooltipBg: '#1f1f1f',
    tooltipBorder: '#333333',
    tooltipText: '#e5e5e5',
  },
} as const

// ── CSS 变量单一来源 ──────────────────────────────────────────────
// scripts/generate-css-vars.mjs 读取此对象生成 src/theme/tokens.generated.css。
// base = 浅色基础变量；dark = 暗色覆盖（仅列出需覆盖项，其余继承 :root）。
// 修改主题色只需改这里 + 运行 `npm run gen:cssvars`（dev/build 会自动执行）。
export const cssVars = {
  base: {
    'color-scheme': 'light',
    '--ud-font-sans': fontSans,
    '--ud-font-mono': fontMono,
    '--ud-primary': colors.primary,
    '--ud-primary-text': colors.primary,
    '--ud-primary-secondary': colors.primarySecondary,
    '--ud-accent': colors.accent,
    '--ud-text-primary': colors.textPrimary,
    '--ud-text-secondary': colors.textSecondary,
    '--ud-text-tertiary': colors.textTertiary,
    '--ud-success': colors.success,
    '--ud-running': colors.running,
    '--ud-warning': colors.warning,
    '--ud-error': colors.error,
    // 危险/错误文字：浅色 rose-700（白底 AA），暗色换 rose-400
    '--ud-danger-text': rose[700],
    // 语义文字色：浅色取深一档保证白底可读
    '--ud-warning-text': amber[700],
    '--ud-accent-text': pipelineNodeTypes.buildkit,
    // 品牌面板文字：登录页渐变底固定深色，两种主题都保持白色
    '--ud-on-brand': '#FFFFFF',
    '--ud-neutral': colors.neutral,
    '--ud-sidebar-start': sidebar.backgroundStart,
    '--ud-sidebar-end': sidebar.backgroundEnd,
    '--ud-sidebar-selected': sidebar.selected,
    '--ud-sidebar-hover': sidebar.hover,
    '--ud-sidebar-text': sidebar.text,
    '--ud-sidebar-brand': sidebar.brand,
    '--ud-sidebar-brand-end': sidebar.brandEnd,
    '--ud-panel-green': '#075C45',
    '--ud-panel-green-soft': '#99BDA5',
    '--ud-easing': easing,
    '--ud-dur-fast': `${durations.fast}ms`,
    '--ud-dur-base': `${durations.base}ms`,
    '--ud-dur-slow': `${durations.slow}ms`,
    '--ud-glass-bg': glass.background,
    '--ud-surface': glass.background,
    '--ud-surface-elevated': alpha.elevated,
    '--ud-surface-subtle': slate[100],
    '--ud-glass-border': hexToRgba(slate[200], 0.8),
    '--ud-shadow-card': shadows.card,
    '--ud-shadow-card-hover': shadows.cardHover,
    '--ud-bg-page': alpha.container,
    '--ud-page-gradient': gradients.page,
    '--ud-bg-subtle': slate[100],
    '--ud-bg-faint': slate[50],
    '--ud-bg-hover-strong': slate[200],
    '--ud-border': slate[200],
    '--ud-border-soft': '#EEF2F6',
    '--ud-border-strong': slate[300],
    '--ud-text-secondary-hover': slate[700],
    // 信息提示条：浅蓝底 + 深蓝字
    '--ud-info-soft': '#EFF6FF',
    '--ud-info-border': '#DBEAFE',
    '--ud-info-text': colors.accent,
    // color-mix 混合基底：浅色混白、暗色混深底
    '--ud-mix-base': '#FFFFFF',
    '--ud-scrollbar': '#D4D4D8',
    '--ud-scrollbar-hover': '#A1A1AA',
    // DAG 画布节点卡/胶囊
    '--ud-node-bg': 'rgba(255, 255, 255, 0.94)',
    '--ud-node-bg-soft': 'rgba(255, 255, 255, 0.8)',
    '--ud-chip-bg': hexToRgba(slate[100], 0.85),
    '--ud-chip-border': hexToRgba(slate[200], 0.9),
  },
  dark: {
    'color-scheme': 'dark',
    // 文本三档：neutral 灰，对比度满足 AA
    '--ud-text-primary': darkText.primary,
    '--ud-text-secondary': darkText.secondary,
    '--ud-text-tertiary': darkText.tertiary,
    '--ud-text-secondary-hover': '#D4D4D4',
    // 品牌色文字在深底提亮一档
    '--ud-primary-text': darkSemantic.primaryText,
    // 语义色在深底提亮一档（400 档）
    '--ud-success': darkSemantic.success,
    '--ud-running': darkSemantic.running,
    '--ud-warning': darkSemantic.warning,
    '--ud-error': darkSemantic.error,
    '--ud-info-soft': darkSemantic.infoSoft,
    '--ud-info-border': darkSemantic.infoBorder,
    '--ud-info-text': darkSemantic.infoText,
    '--ud-danger-text': darkSemantic.dangerText,
    '--ud-warning-text': darkSemantic.warningText,
    '--ud-accent-text': darkSemantic.accentText,
    '--ud-neutral': darkSemantic.neutral,
    // 侧边栏：中性灰，选中态蓝点缀
    '--ud-sidebar-start': '#121212',
    '--ud-sidebar-end': '#121212',
    '--ud-sidebar-selected': 'rgba(59, 130, 246, 0.18)',
    '--ud-sidebar-hover': '#1F1F1F',
    '--ud-sidebar-text': '#A3A3A3',
    // 卡片/容器
    '--ud-glass-bg': '#1A1A1A',
    '--ud-surface': '#1A1A1A',
    '--ud-surface-elevated': '#1F1F1F',
    '--ud-surface-subtle': '#1F1F1F',
    '--ud-glass-border': 'rgba(64, 64, 64, 0.7)',
    '--ud-shadow-card': '0 1px 2px rgba(0, 0, 0, 0.4), 0 4px 16px rgba(0, 0, 0, 0.3)',
    '--ud-shadow-card-hover': '0 2px 4px rgba(0, 0, 0, 0.45), 0 8px 24px rgba(0, 0, 0, 0.35)',
    // 页面主背景
    '--ud-bg-page': '#0A0A0A',
    '--ud-page-gradient': 'linear-gradient(180deg, #0A0A0A 0%, #0A0A0A 100%)',
    '--ud-bg-subtle': '#1F1F1F',
    '--ud-bg-faint': '#171717',
    '--ud-bg-hover-strong': '#2A2A2A',
    // 边框档位
    '--ud-border': '#262626',
    '--ud-border-soft': '#1F1F1F',
    '--ud-border-strong': '#3F3F3F',
    '--ud-mix-base': '#141414',
    '--ud-scrollbar': '#2E2E2E',
    '--ud-scrollbar-hover': '#444444',
    // DAG 画布/胶囊
    '--ud-node-bg': 'rgba(26, 26, 26, 0.94)',
    '--ud-node-bg-soft': 'rgba(26, 26, 26, 0.85)',
    '--ud-chip-bg': 'rgba(31, 31, 31, 0.85)',
    '--ud-chip-border': 'rgba(64, 64, 64, 0.9)',
  },
} as const
