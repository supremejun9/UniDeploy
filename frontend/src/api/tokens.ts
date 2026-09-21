import { client } from './client'
import type { ApiEnvelope } from '../types/api'

/** 个人 API Token scope：read=全部 GET；deploy=部署提交/回滚/审批 */
export type TokenScope = 'read' | 'deploy'

/** 个人 API Token（列表项不含明文与哈希） */
export interface ApiToken {
  id: string
  name: string
  /** 明文前缀（unid_+8 字符），用于列表识别 */
  prefix: string
  scopes: TokenScope[]
  last_used_at?: string | null
  /** 过期时间（可空=永不过期） */
  expires_at?: string | null
  created_at: string
  updated_at: string
}

export interface CreateTokenPayload {
  name: string
  scopes: TokenScope[]
  /** RFC3339，可空=永不过期 */
  expires_at?: string | null
}

export interface TokenCreated {
  token: ApiToken
  /** 明文 token（unid_+64 hex），仅本次响应返回一次 */
  secret: string
}

export async function listTokens(): Promise<ApiToken[]> {
  const res = await client.get<ApiEnvelope<ApiToken[]>, ApiEnvelope<ApiToken[]>>('/v1/tokens')
  return res.data
}

export async function createToken(payload: CreateTokenPayload): Promise<TokenCreated> {
  const res = await client.post<ApiEnvelope<TokenCreated>, ApiEnvelope<TokenCreated>>(
    '/v1/tokens',
    payload,
  )
  return res.data
}

/** 删除即吊销：已删除 token 调用 API 返回 401 */
export async function deleteToken(id: string): Promise<void> {
  await client.delete(`/v1/tokens/${id}`)
}
