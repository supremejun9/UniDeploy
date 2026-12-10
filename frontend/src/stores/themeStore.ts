import { create } from 'zustand'
import { createJSONStorage, persist } from 'zustand/middleware'

/** 主题偏好：light/dark 为手动指定，system 跟随操作系统配色 */
export type ThemeMode = 'light' | 'dark' | 'system'
/** 实际生效的配色（system 已解析为具体值） */
export type ResolvedTheme = 'light' | 'dark'
/** 密度档位：comfortable=14px 正文/32px 控件、compact=13px/28px（默认，沿用既有观感） */
export type Density = 'comfortable' | 'compact'

interface ThemeState {
  mode: ThemeMode
  resolvedMode: ResolvedTheme
  density: Density
  setMode: (mode: ThemeMode) => void
  /** 兼容旧调用：在浅/暗之间快速切换（system 以当前解析值取反） */
  toggle: () => void
  toggleDensity: () => void
}

const DARK_QUERY = '(prefers-color-scheme: dark)'

function systemPrefersDark(): boolean {
  try {
    return typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia(DARK_QUERY).matches
      : false
  } catch {
    return false
  }
}

/** 偏好 → 实际配色：system 时读取系统深色偏好 */
export function resolveTheme(mode: ThemeMode): ResolvedTheme {
  if (mode === 'system') return systemPrefersDark() ? 'dark' : 'light'
  return mode
}

/** 解析结果 → <html data-theme>：CSS 变量层（motion.css :root[data-theme='dark']）据此切换暗色 */
function applyResolvedTheme(resolved: ResolvedTheme) {
  document.documentElement.setAttribute('data-theme', resolved)
  // 同步浏览器 UI（移动端地址栏/状态栏）与原生控件配色
  document.documentElement.style.colorScheme = resolved
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', resolved === 'dark' ? '#0A0A0A' : '#FFFFFF')
}

function applyTheme(mode: ThemeMode): ResolvedTheme {
  const resolved = resolveTheme(mode)
  applyResolvedTheme(resolved)
  return resolved
}

/** density → <html data-density>：index.css 依此调整 body 基准字号 */
function applyDensity(density: Density) {
  document.documentElement.setAttribute('data-density', density)
}

function readPersisted(): Record<string, unknown> {
  try {
    const raw = localStorage.getItem('unideploy-theme')
    return raw ? (JSON.parse(raw)?.state ?? {}) : {}
  } catch {
    return {}
  }
}

// 首屏即从 localStorage 同步读取：persist 的 rehydrate 在首帧之后，若初始值恒为
// light 会让 React 首次渲染用错主题（与 index.html 内联脚本配合，彻底消除闪烁）。
function readInitialMode(): ThemeMode {
  const mode = readPersisted().mode
  // 新用户默认跟随系统；已有用户仍以自己保存的偏好为准
  return mode === 'light' || mode === 'dark' || mode === 'system' ? mode : 'system'
}

function readInitialDensity(): Density {
  return readPersisted().density === 'comfortable' ? 'comfortable' : 'compact'
}

const initialMode = readInitialMode()

// 偏好持久化在 localStorage（跨会话保持，与 auth 的 sessionStorage 有意区分）
export const useThemeStore = create<ThemeState>()(
  persist(
    (set, get) => ({
      mode: initialMode,
      resolvedMode: resolveTheme(initialMode),
      density: readInitialDensity(),
      setMode: (mode) => {
        const resolvedMode = applyTheme(mode)
        set({ mode, resolvedMode })
      },
      toggle: () => {
        const current = get().mode === 'system' ? get().resolvedMode : get().mode
        get().setMode(current === 'light' ? 'dark' : 'light')
      },
      toggleDensity: () => {
        const density: Density = get().density === 'compact' ? 'comfortable' : 'compact'
        set({ density })
        applyDensity(density)
      },
    }),
    {
      name: 'unideploy-theme',
      storage: createJSONStorage(() => localStorage),
      onRehydrateStorage: () => (state) => {
        if (state) {
          applyTheme(state.mode)
          applyDensity(state.density)
        }
      },
    },
  ),
)

// 跟随系统：仅在 mode=system 时响应系统配色变化，手动选择的浅/暗不受影响
if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
  const media = window.matchMedia(DARK_QUERY)
  const onSystemThemeChange = () => {
    if (useThemeStore.getState().mode !== 'system') return
    const resolvedMode = applyTheme('system')
    useThemeStore.setState({ resolvedMode })
  }
  if (media.addEventListener) media.addEventListener('change', onSystemThemeChange)
  else media.addListener?.(onSystemThemeChange)
}
