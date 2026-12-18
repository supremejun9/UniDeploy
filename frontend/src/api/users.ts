import { apiDelete, apiGet, apiPost, apiPut } from './client'

import type {
  User,
  UserOption,
  UserListParams,
  InviteUserPayload,
  InviteUserResult,
} from '../types/user'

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

export async function updateUserRole(id: string, role: string): Promise<User> {
  const res = await apiPut<User>(`/v1/users/${id}/role`, {
    role,
  })
  return res.data
}

export async function setUserRoles(id: string, roles: string[]): Promise<string[]> {
  const res = await apiPut<string[]>(
    `/v1/users/${id}/roles`,
    { roles },
  )
  return res.data
}

export async function deleteUser(id: string): Promise<void> {
  await apiDelete<void>(`/v1/users/${id}`)
}
