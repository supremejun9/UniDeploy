export type UserRole = 'admin' | 'ops' | 'developer'

export interface User {
  id: string
  username: string
  email: string
  role: UserRole
  roles: string[]
  created_at: string
  updated_at: string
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
