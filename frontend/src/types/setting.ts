export interface NotificationSettings {
  enabled: boolean
  dingtalk_webhook_url: string
  dingtalk_secret: string
  dingtalk_secret_set?: boolean
  feishu_webhook_url: string
  feishu_secret: string
  feishu_secret_set?: boolean
  wecom_webhook_url: string
  external_url?: string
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

/** 平台运行参数（发布并发上限/审批窗口/构建超时/在途清理阈值/健康分权重） */
export interface PlatformSettings {
  /** 发布并发上限：同时在执行的部署数，0=不限 */
  max_inflight: number
  /** 审批超时（小时） */
  approval_expire_hours: number
  /** 构建超时（分钟） */
  build_timeout_minutes: number
  /** 在途部署清理阈值（天），0=关闭 */
  stale_active_days: number
  /** 健康分权重（%）：构建稳定性 */
  health_weight_build: number
  /** 健康分权重（%）：部署成功率 */
  health_weight_deploy: number
  /** 健康分权重（%）：审批时效 */
  health_weight_approval: number
  /** 健康分权重（%）：GitOps 一致性 */
  health_weight_gitops: number
}

export interface PlatformSettingsView {
  effective: PlatformSettings
  /** 环境变量引导默认值（「恢复默认」回填用） */
  defaults: PlatformSettings
  /** 库中是否存在覆盖配置 */
  overridden: boolean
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
  expires_at?: string | null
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

/** 构建模板参数 schema 单项：构建时以 build-arg 注入（模板正文须声明 ARG） */
export interface BuildTemplateParam {
  name: string
  description?: string
  required?: boolean
  default?: string
}

/** 平台托管 Dockerfile 模板（系统设置集中维护，应用按模板+参数构建） */
export interface BuildTemplate {
  id: string
  name: string
  category: string
  version: number
  params_schema: BuildTemplateParam[] | null
  content: string
  is_builtin: boolean
  remarks?: string
  created_by?: string
  created_at: string
  updated_at: string
}

/** 模板版本快照选项：按钉住版本渲染参数 schema 用 */
export interface BuildTemplateVersionOption {
  version: number
  params_schema: BuildTemplateParam[] | null
  remarks?: string
  created_at?: string
}

/** 模板版本不可变快照（版本历史） */
export interface BuildTemplateVersion {
  id: string
  template_id: string
  version: number
  params_schema: BuildTemplateParam[] | null
  content: string
  remarks?: string
  created_by?: string
  created_at: string
}

/** 应用表单模板下拉选项：含参数 schema 供动态参数表单，不含正文 */
export interface BuildTemplateOption {
  id: string
  name: string
  category: string
  version: number
  is_builtin: boolean
  params_schema: BuildTemplateParam[] | null
  /** 各历史版本参数 schema（新版本在前），按钉住版本渲染参数表单 */
  versions?: BuildTemplateVersionOption[]
}

/** 模板试渲染预览：正文 + 将注入的 build-arg 键值 */
export interface BuildTemplatePreview {
  content: string
  build_args: Record<string, string>
}

export interface RegistryCredential {
  id: string
  name: string
  type: CredentialType
  username: string
  registry_url?: string
  insecure_skip_tls_verify?: boolean
  region?: string
  project_id?: string
  expires_at?: string | null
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
  expires_at?: string | null
  created_by?: string
  created_at: string
  updated_at: string
}

// ---- 基建治理：引用反查 / 到期预警 / PullSecret 重推 / 通知测试 ----

export interface ResourceReferenceItem {
  resource_type?: string
  resource_id?: string
  resource_name?: string
  application_id?: string
  application_name?: string
  kind?: string
  type?: string
  id?: string
  name?: string
  environment_id?: string
  environment_name?: string
  detail?: string
}

export interface ResourceReferencesResult {
  credential_id?: string
  total?: number
  applications?: ResourceReferenceItem[]
  environments?: ResourceReferenceItem[]
  pipelines?: ResourceReferenceItem[]
  items?: ResourceReferenceItem[]
}

export interface PullSecretRepushItem {
  environment_id?: string
  environment_name: string
  namespace: string
  secret_name?: string
  ok?: boolean
  success?: boolean
  status?: string
  message?: string
  error?: string
}

export interface PullSecretRepushResult {
  total?: number
  succeeded?: number
  failed?: number
  results?: PullSecretRepushItem[]
  items?: PullSecretRepushItem[]
}

export interface ExpiringCredentialItem {
  id: string
  name: string
  kind: 'registry_credential' | 'gitlab_repo' | 'build_credential' | 'environment_kubeconfig' | string
  type?: string
  expires_at: string
  days_left?: number
  expired?: boolean
}

export interface NotificationTestChannelResult {
  channel: string
  ok?: boolean
  success?: boolean
  message?: string
  error?: string
}

export interface NotificationTestResult {
  ok?: boolean
  message?: string
  results?: NotificationTestChannelResult[]
  channels?: NotificationTestChannelResult[]
}


// ---- 部署主机池（系统设置 → 部署资源 → 部署主机）----

export type SSHAuthType = 'password' | 'private_key'

export interface DeployHost {
  id: string
  name: string
  host: string
  port: number
  username: string
  auth_type: SSHAuthType
  known_hosts?: string
  tags: string[]
  remarks?: string
  last_connection_status: 'healthy' | 'unhealthy' | 'unknown'
  last_connection_at?: string | null
  has_password: boolean
  has_private_key: boolean
  created_by?: string
  created_at: string
  updated_at: string
}

export interface DeployHostOption {
  id: string
  name: string
  host: string
  port: number
  username: string
  tags: string[]
  remarks?: string
  last_connection_status: 'healthy' | 'unhealthy' | 'unknown'
  last_connection_at?: string | null
}

export interface DeployHostTestResult {
  ok: boolean
  message: string
  docker_version?: string
  host_key_line?: string
  host_key_fingerprint?: string
}

// ---- DAG 流水线模板（系统设置 → 部署资源 → 流水线模板）----

export type PipelineTemplateScene = 'simple_host' | 'standard_k8s' | 'prod_approval' | 'custom'
export type PipelineTemplateTargetEnvType = 'any' | 'host' | 'gitops'

export interface PipelineTemplateNode {
  node_name: string
  node_type:
    | 'shell'
    | 'git_clone'
    | 'java_compile'
    | 'buildkit'
    | 'murphysec_scan'
    | 'codeql_scan'
    | 'sonarqube_scan'
    | 'argocd_deploy'
    | 'ssh_deploy'
    | 'notify'
    | 'approval'
  config: Record<string, unknown>
  depends_on: string[]
  timeout_seconds?: number | null
  position_x?: number | null
  position_y?: number | null
}

export interface PipelineTemplate {
  id: string
  name: string
  scene: PipelineTemplateScene
  target_env_type: PipelineTemplateTargetEnvType
  description: string
  nodes: PipelineTemplateNode[]
  version: number
  is_builtin: boolean
  is_active: boolean
  created_by?: string
  created_at: string
  updated_at: string
}

// ---- DevSecOps 全局安全扫描集成配置（系统设置 → 认证与集成 → 安全扫描集成）----

export interface MurphySecScannerConfig {
  enabled: boolean
  server_url: string
  api_token: string
  token_set: boolean
  default_projects_name: string
  scanner_image: string
  timeout_minutes: number
  allow_insecure_tls: boolean
}

export interface SonarQubeScannerConfig {
  enabled: boolean
  server_url: string
  token: string
  token_set: boolean
  scanner_image: string
  allow_insecure_tls: boolean
}

export interface CodeQLScannerConfig {
  enabled: boolean
  bundle_image: string
  analyzer_image: string
  default_maven_image: string
  queries_path: string
  default_threads: number
  default_ram_mb: number
  max_concurrent_jobs: number
  maven_cache_host_path?: string
}

export interface MonkeyCodeScannerConfig {
  enabled: boolean
  base_url: string
  allow_insecure_tls: boolean
  api_token: string
  token_set: boolean
  email?: string
  password?: string
  password_set?: boolean
  git_identity_id: string
  host_id: string
  image_id: string
  model_id: string
  skill_ids: string[]
  obs_endpoint: string
  obs_bucket: string
  obs_expires_seconds: number
  obs_access_key: string
  obs_access_key_set?: boolean
  obs_secret_key: string
  obs_secret_key_set: boolean
}

export interface SecurityScannersSettings {
  murphysec: MurphySecScannerConfig
  sonarqube: SonarQubeScannerConfig
  codeql: CodeQLScannerConfig
  monkeycode: MonkeyCodeScannerConfig
}

export type SecurityScannerTestTarget = 'murphysec' | 'sonarqube' | 'monkeycode' | 'obs'

export interface SecurityScannerTestResult {
  target: SecurityScannerTestTarget
  ok: boolean
  status_code?: number
  message: string
}

export interface SecurityScannersSummary {
  murphysec_enabled: boolean
  murphysec_configured: boolean
  murphysec_url?: string
  sonarqube_enabled: boolean
  sonarqube_configured: boolean
  sonarqube_url?: string
  codeql_enabled: boolean
  default_maven_image: string
  max_concurrent_codeql: number
  monkeycode_enabled: boolean
  monkeycode_configured: boolean
  monkeycode_url?: string
}
