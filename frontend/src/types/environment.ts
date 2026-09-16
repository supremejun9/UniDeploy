export interface Environment {
  id: string
  name: string
  k8s_cluster_url: string
  argocd_url: string
  registry_url: string
  is_active: boolean
  require_approval: boolean
  default_approvers: string[]
  // 生产环境标记：控制台部署/回滚的二次确认与角色限制以此为准
  is_production: boolean
  rollback_require_approval: boolean
  last_connection_status: 'healthy' | 'unhealthy' | 'unknown'
  last_connection_at: string | null
  created_at: string
  updated_at: string
}

export interface CreateEnvironmentPayload {
  name: string
  k8s_cluster_url: string
  kubeconfig: string
  argocd_url: string
  argocd_token: string
  registry_url: string
  is_active?: boolean
  require_approval?: boolean
  default_approvers?: string[]
}

export interface UpdateEnvironmentPayload {
  name?: string
  k8s_cluster_url?: string
  kubeconfig?: string
  argocd_url?: string
  argocd_token?: string
  registry_url?: string
  is_active?: boolean
  require_approval?: boolean
  default_approvers?: string[]
}

export interface ConnectionComponentResult {
  ok: boolean
  message: string
  version?: string
}

export interface ConnectionTestResult {
  k8s: ConnectionComponentResult
  argocd: ConnectionComponentResult
}
