export type UserRole = 'admin' | 'ops' | 'qa' | 'developer'

export interface User {
  id: string
  username: string
  email: string
  role: UserRole
  roles: string[]
  /** 认证来源：local / ldap / oauth（后端 model.User.auth_source） */
  auth_source: string
  created_at: string
  updated_at: string
}

export interface UserOption {
  id: string
  username: string
  email: string
}

export interface UserListParams {
  role?: string
}

export interface InviteUserPayload {
  username: string
  email?: string
  role: string
}

export interface InviteUserResult {
  user: User
  initial_password: string
}
