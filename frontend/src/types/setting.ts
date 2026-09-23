export interface NotificationSettings {
  enabled: boolean
  dingtalk_webhook_url: string
  dingtalk_secret: string
  feishu_webhook_url: string
  feishu_secret: string
  wecom_webhook_url: string
}

export interface LDAPConfig {
  enabled: boolean
  host: string
  port: number
  use_tls: boolean
  base_dn: string
  bind_dn: string
  bind_password: string
  user_filter: string
  sync_filter: string
  username_attr: string
  email_attr: string
  sync_interval_hours: number
}

export interface LDAPUser {
  username: string
  email: string
  dn: string
  provisioned: boolean
}

export interface LDAPSyncResult {
  created: number
  skipped: number
}

export interface SWRConfig {
  region: string
  access_key: string
  secret_key: string
  project_id: string
}

export interface JenkinsConfig {
  url: string
  username: string
  /** 查询响应中恒为空串（脱敏）；保存时留空表示沿用已保存值 */
  api_token: string
  token_set: boolean
}

export type CredentialType = 'harbor' | 'dockerhub' | 'huaweicloud_swr'

export interface RegistryCredential {
  id: string
  name: string
  type: CredentialType
  username: string
  registry_url?: string
  region?: string
  project_id?: string
  created_at: string
  updated_at: string
}

export type GitLabRepoPurpose = 'template'

export interface GitLabRepo {
  id: string
  name: string
  url: string
  /** 查询响应中恒不存在（脱敏）；保存时留空表示沿用已保存 Token */
  token?: string
  default_branch: string
  purpose: GitLabRepoPurpose
  created_by?: string
  created_at: string
  updated_at: string
}
