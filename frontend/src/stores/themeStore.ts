import { create } from 'zustand'
import { createJSONStorage, persist } from 'zustand/middleware'

export type ThemeMode = 'light' | 'dark'

interface ThemeState {
  mode: ThemeMode
  toggle: () => void
}

/** mode → <html data-theme>：CSS 变量层（motion.css :root[data-theme='dark']）据此切换暗色 */
function applyTheme(mode: ThemeMode) {
  document.documentElement.setAttribute('data-theme', mode)
}

// 偏好持久化在 localStorage（跨会话保持，与 auth 的 sessionStorage 有意区分）
export const useThemeStore = create<ThemeState>()(
  persist(
    (set, get) => ({
      mode: 'light',
      toggle: () => {
        const mode: ThemeMode = get().mode === 'light' ? 'dark' : 'light'
        set({ mode })
        applyTheme(mode)
      },
    }),
    {
      name: 'unideploy-theme',
      storage: createJSONStorage(() => localStorage),
      onRehydrateStorage: () => (state) => {
        if (state) applyTheme(state.mode)
      },
    },
  ),
)
