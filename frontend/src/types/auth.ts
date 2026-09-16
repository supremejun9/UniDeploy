export type UserRole = 'admin' | 'developer' | 'ops'

export interface AuthUser {
  id: string
  username: string
  email: string
  role: UserRole
}

export interface LoginResult {
  user: AuthUser
  /** 后端计算的有效权限列表；缺失时前端回退内置角色映射 */
  permissions?: string[] | null
}

export interface ProfileResult {
  user: AuthUser
  permissions?: string[] | null
}

export interface PublicConfig {
  oauth2_enabled: boolean
}
