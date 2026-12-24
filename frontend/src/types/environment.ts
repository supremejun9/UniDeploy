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
  build_env_id?: string
  k8s_cluster_url?: string
  kubeconfig?: string
  argocd_url?: string
  argocd_token?: string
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
}

export interface UpdateEnvironmentPayload {
  name?: string
  env_type?: EnvironmentType
  host_tags?: string[]
  build_env_id?: string
  k8s_cluster_url?: string
  kubeconfig?: string
  argocd_url?: string
  argocd_token?: string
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
