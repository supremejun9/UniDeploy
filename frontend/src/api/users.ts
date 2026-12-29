import { apiDelete, apiGet, apiPost, apiPut } from './client'

import type {
  User,
  UserOption,
  UserListParams,
  InviteUserPayload,
  InviteUserResult,
} from '../types/user'
import type { Role } from '../types/role'

export async function listUserOptions(q?: string): Promise<UserOption[]> {
  const res = await apiGet<UserOption[]>('/v1/users/options', {
    params: q ? { q } : undefined,
  })
  return res.data
}

export async function listUsers(params: UserListParams = {}): Promise<User[]> {
  const res = await apiGet<User[]>('/v1/users', { params })
  return res.data
}

export async function inviteUser(payload: InviteUserPayload): Promise<InviteUserResult> {
  const res = await apiPost<InviteUserResult>(
    '/v1/users',
    payload,
  )
  return res.data
}

export async function setUserRoles(id: string, roles: string[]): Promise<Role[]> {
  const res = await apiPut<Role[]>(
    `/v1/users/${id}/roles`,
    { roles },
  )
  return res.data
}

export async function deleteUser(id: string): Promise<void> {
  await apiDelete<void>(`/v1/users/${id}`)
}
