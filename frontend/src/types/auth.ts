export type UserRole = 'admin' | 'developer' | 'ops' | 'qa'

export interface AuthUser {
  id: string
  username: string
  email: string
  role: UserRole
  /** 用户有效多角色列表（兼容自定义角色） */
  roles?: string[]
  /** 后端按有效角色（含多角色/自定义角色）计算的管理员标记；旧会话缺失时回退 role === 'admin' */
  is_admin?: boolean
}

export interface LoginResult {
  user: AuthUser
  /** 后端计算的有效权限列表；缺失时前端回退内置角色映射 */
  permissions?: string[] | null
  /** 有效角色是否含 admin（自定义管理员角色为 true） */
  is_admin?: boolean
  /** 用户全部有效角色列表（兼容多角色场景） */
  roles?: string[]
}

export interface ProfileResult {
  user: AuthUser
  permissions?: string[] | null
  is_admin?: boolean
  roles?: string[]
}

export interface PublicConfig {
  oauth2_enabled: boolean
}
