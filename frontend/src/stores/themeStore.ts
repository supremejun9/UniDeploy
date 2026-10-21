import { create } from 'zustand'

export type ThemeMode = 'light' | 'dark'
const STORAGE_KEY = 'ud.theme-mode'

function initialMode(): ThemeMode {
  if (window.location.pathname === '/login') return 'light'
  try {
    const saved = localStorage.getItem(STORAGE_KEY)
    if (saved === 'dark' || saved === 'light') return saved
  } catch {
    /* 隐私模式下仍可切换，只是不保存偏好。 */
  }
  return 'light'
}

export const useThemeStore = create<{ mode: ThemeMode; resetLight: () => void; toggle: () => void }>((set) => ({
  mode: initialMode(),
  resetLight: () => {
    try { localStorage.setItem(STORAGE_KEY, 'light') } catch { /* 存储不可用时仍重置当前主题。 */ }
    set({ mode: 'light' })
  },
  toggle: () =>
    set((state) => {
      const mode = state.mode === 'light' ? 'dark' : 'light'
      try {
        localStorage.setItem(STORAGE_KEY, mode)
      } catch {
        /* 存储不可用时保留当前会话设置。 */
      }
      return { mode }
    }),
}))
