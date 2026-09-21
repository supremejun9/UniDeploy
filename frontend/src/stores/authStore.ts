import { create } from 'zustand'
import { createJSONStorage, persist } from 'zustand/middleware'
import type { AuthUser } from '../types/auth'

interface AuthState {
  user: AuthUser | null
  /** 后端下发的有效权限列表（自定义角色可见性依据；空时回退内置角色映射） */
  permissions: string[] | null
  setAuth: (user: AuthUser, permissions?: string[] | null) => void
  setUser: (user: AuthUser) => void
  setPermissions: (permissions: string[] | null) => void
  logout: () => void
}

// 会话凭证（JWT）经 HttpOnly Cookie 下发，JS 不可读（防 XSS 窃取）；
// 本 store 只保存展示用用户信息与权限列表（sessionStorage，关页即清）。
// 登录态以 Cookie 实际有效性为准：过期后接口返回 401，由 client.ts 统一登出并跳转。
const sessionStorageStorage = createJSONStorage(() => sessionStorage)

export const useAuthStore = create<AuthState>()(
  persist(
    (set) => ({
      user: null,
      permissions: null,
      setAuth: (user, permissions) => set({ user, permissions: permissions ?? null }),
      setUser: (user) => set({ user }),
      setPermissions: (permissions) => set({ permissions }),
      logout: () => set({ user: null, permissions: null }),
    }),
    {
      name: 'unideploy-auth',
      storage: sessionStorageStorage,
      // 迁移：清除历史版本写入 localStorage 的会话（旧版曾存 token）
      onRehydrateStorage: () => (state) => {
        if (!state) {
          try {
            localStorage.removeItem('unideploy-auth')
          } catch {
            /* ignore */
          }
        }
      },
    },
  ),
)

// 模块加载即清理历史 localStorage 中的会话（一次性迁移）
try {
  localStorage.removeItem('unideploy-auth')
} catch {
  /* ignore */
}
