import { apiBaseUrl, client } from './client'
import type { ApiEnvelope } from '../types/api'
import type { LoginResult, ProfileResult, PublicConfig } from '../types/auth'

export async function login(username: string, password: string): Promise<LoginResult> {
  const res = await client.post<ApiEnvelope<LoginResult>, ApiEnvelope<LoginResult>>('/v1/login', {
    username,
    password,
  })
  return res.data
}

export async function fetchProfile(): Promise<ProfileResult> {
  const res = await client.get<ApiEnvelope<ProfileResult>, ApiEnvelope<ProfileResult>>('/v1/profile')
  return res.data
}

export interface ChangePasswordPayload {
  old_password: string
  new_password: string
}

/** 修改密码：成功后旧会话全部吊销，新凭证经 HttpOnly Cookie 下发 */
export async function changePassword(payload: ChangePasswordPayload): Promise<{ ok: boolean }> {
  const res = await client.put<ApiEnvelope<{ ok: boolean }>, ApiEnvelope<{ ok: boolean }>>(
    '/v1/profile/password',
    payload,
  )
  return res.data
}

/** 退出登录：清除会话 Cookie */
export async function logout(): Promise<void> {
  await client.post('/v1/logout')
}

export async function fetchPublicConfig(): Promise<PublicConfig> {
  const res = await client.get<ApiEnvelope<PublicConfig>, ApiEnvelope<PublicConfig>>('/v1/config')
  return res.data
}

export const oauth2LoginURL = `${apiBaseUrl}/v1/auth/oauth2/login`
