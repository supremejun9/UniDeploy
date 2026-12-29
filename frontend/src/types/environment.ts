/** 多级审批链配置项（R22）：非空时覆盖单级 default_approvers */
export interface ApprovalStepConfig {
  order: number
  roles?: string[]
  userIds?: string[]
  mode: 'any' | 'all'
}

export type EnvironmentType = 'gitops' | 'host'

export interface Environment {
  id: string
  name: string
  env_type?: EnvironmentType
  host_tags?: string[]
  build_env_id?: string | null
  k8s_cluster_url: string
  argocd_url: string
  argocd_destination_server?: string
  argocd_project?: string
  gitops_repo_id?: string
  gitops_branch?: string
  registry_url: string
  is_active: boolean
  require_approval: boolean
  default_approvers: string[]
  approval_steps_config?: ApprovalStepConfig[] | null
  // 生产环境标记：控制台部署/回滚的二次确认与角色限制以此为准
  is_production: boolean
  rollback_require_approval: boolean
  // 环境级应用接入默认配置（S16）
  default_registry_credential_id?: string
  default_registry_project?: string
  default_namespace?: string
  default_pipeline_template_id?: string
  // v2.0 多环境生命周期与安全护栏
  sort_order?: number
  promote_from_env_id?: string | null
  allow_create_namespace?: boolean
  allow_pod_exec?: boolean
  is_frozen?: boolean
  freeze_reason?: string
  allowed_deploy_roles?: string[]
  require_promoted_artifact?: boolean
  kubeconfig_expires_at?: string | null
  buildkit_mode?: 'job' | 'daemon'
  buildkit_daemon_addr?: string
  auto_archive_git_tag?: boolean
  archive_git_tag_prefix?: string
  auto_sleep_enabled?: boolean
  auto_sleep_cron?: string
  auto_wake_cron?: string
  last_connection_status: 'healthy' | 'unhealthy' | 'unknown'
  last_connection_at: string | null
  created_at: string
  updated_at: string
  // 环境关联统计（List 接口装配，可选）
  counts?: {
    applications: number
    deployments: number
    active_deployments: number
    registered_takeovers: number
  }
}

export interface CreateEnvironmentPayload {
  name: string
  env_type?: EnvironmentType
  host_tags?: string[]
  build_env_id?: string | null
  k8s_cluster_url?: string
  kubeconfig?: string
  argocd_url?: string
  argocd_token?: string
  argocd_destination_server?: string
  argocd_project?: string
  gitops_repo_id?: string
  gitops_branch?: string
  registry_url?: string
  is_active?: boolean
  require_approval?: boolean
  default_approvers?: string[]
  approval_steps_config?: ApprovalStepConfig[]
  is_production?: boolean
  rollback_require_approval?: boolean
  default_registry_credential_id?: string
  default_registry_project?: string
  default_namespace?: string
  default_pipeline_template_id?: string
  sort_order?: number
  promote_from_env_id?: string | null
  allow_create_namespace?: boolean
  allow_pod_exec?: boolean
  is_frozen?: boolean
  freeze_reason?: string
  allowed_deploy_roles?: string[]
  require_promoted_artifact?: boolean
  kubeconfig_expires_at?: string | null
  buildkit_mode?: 'job' | 'daemon'
  buildkit_daemon_addr?: string
  auto_archive_git_tag?: boolean
  archive_git_tag_prefix?: string
  auto_sleep_enabled?: boolean
  auto_sleep_cron?: string
  auto_wake_cron?: string
}

export interface UpdateEnvironmentPayload {
  name?: string
  env_type?: EnvironmentType
  host_tags?: string[]
  build_env_id?: string | null
  k8s_cluster_url?: string
  kubeconfig?: string
  argocd_url?: string
  argocd_token?: string
  argocd_destination_server?: string
  argocd_project?: string
  gitops_repo_id?: string
  gitops_branch?: string
  registry_url?: string
  is_active?: boolean
  require_approval?: boolean
  default_approvers?: string[]
  approval_steps_config?: ApprovalStepConfig[] | null
  is_production?: boolean
  rollback_require_approval?: boolean
  default_registry_credential_id?: string
  default_registry_project?: string
  default_namespace?: string
  default_pipeline_template_id?: string
  sort_order?: number
  promote_from_env_id?: string | null
  allow_create_namespace?: boolean
  allow_pod_exec?: boolean
  is_frozen?: boolean
  freeze_reason?: string
  allowed_deploy_roles?: string[]
  require_promoted_artifact?: boolean
  kubeconfig_expires_at?: string | null
  buildkit_mode?: 'job' | 'daemon'
  buildkit_daemon_addr?: string
  auto_archive_git_tag?: boolean
  archive_git_tag_prefix?: string
  auto_sleep_enabled?: boolean
  auto_sleep_cron?: string
  auto_wake_cron?: string
}

export interface ConnectionComponentResult {
  ok: boolean
  message: string
  version?: string
}

export interface ConnectionTestResult {
  k8s: ConnectionComponentResult
  argocd: ConnectionComponentResult
  hosts?: ConnectionComponentResult
}
