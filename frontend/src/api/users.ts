import { client } from './client'
import type { ApiEnvelope } from '../types/api'
import type { User, UserListParams, InviteUserPayload, InviteUserResult } from '../types/user'

export async function listUsers(params: UserListParams = {}): Promise<User[]> {
  const res = await client.get<ApiEnvelope<User[]>, ApiEnvelope<User[]>>('/v1/users', { params })
  return res.data
}

export async function inviteUser(payload: InviteUserPayload): Promise<InviteUserResult> {
  const res = await client.post<ApiEnvelope<InviteUserResult>, ApiEnvelope<InviteUserResult>>(
    '/v1/users',
    payload,
  )
  return res.data
}

export async function updateUserRole(id: string, role: string): Promise<User> {
  const res = await client.put<ApiEnvelope<User>, ApiEnvelope<User>>(`/v1/users/${id}/role`, {
    role,
  })
  return res.data
}

export async function setUserRoles(id: string, roles: string[]): Promise<string[]> {
  const res = await client.put<ApiEnvelope<string[]>, ApiEnvelope<string[]>>(
    `/v1/users/${id}/roles`,
    { roles },
  )
  return res.data
}

export async function deleteUser(id: string): Promise<void> {
  await client.delete(`/v1/users/${id}`)
}
