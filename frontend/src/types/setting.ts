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

export interface JenkinsConfig {
  url: string
  username: string
  /** 查询响应中恒为空串（脱敏）；保存时留空表示沿用已保存值 */
  api_token: string
  token_set: boolean
}

export type CredentialType = 'harbor' | 'dockerhub' | 'huaweicloud_swr'

/** Native 构建凭证类型（build_credentials.type） */
export type BuildCredentialType = 'maven_settings' | 'npmrc' | 'git_token'

export interface BuildCredential {
  id: string
  name: string
  type: BuildCredentialType
  /** 内容加密存储，接口不回显 */
  host?: string
  remarks?: string
  created_by?: string
  created_at: string
  updated_at: string
}

/** 流水线配置凭证下拉的轻量选项（不含内容） */
export interface BuildCredentialOption {
  id: string
  name: string
  type: BuildCredentialType
  host?: string
  remarks?: string
}

/** Native 基础镜像库条目（系统设置集中维护，流水线下拉选择） */
export interface BaseImage {
  id: string
  name: string
  /** 镜像引用（registry/repo:tag），构建期作为 BUILD_BASE_IMAGE 传入 */
  image_ref: string
  remarks?: string
  created_by?: string
  created_at: string
  updated_at: string
}

/** 流水线配置基础镜像下拉的轻量选项 */
export interface BaseImageOption {
  id: string
  name: string
  image_ref: string
  remarks?: string
}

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

export type GitLabRepoPurpose = 'template' | 'clone'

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
