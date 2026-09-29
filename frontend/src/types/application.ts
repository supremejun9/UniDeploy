export interface TakeoverBinding {
  status?: string
  environment_id: string
  namespace: string
  argocd_application: string
  project: string
  repo_url: string
  revision: string
  chart_path: string
  values_path: string
}

export interface Application {
  deployment_config?: DeploymentConfig
  deployment_config_error?: string
  takeover?: TakeoverBinding
  id: string
  name: string
  git_repo: string
  dockerfile_path: string
  default_replicas: number
  cpu_limit: string
  memory_limit: string
  registry_type: string
  registry_url: string
  registry_credential_id: string
  created_by: string
  created_at: string
  updated_at: string
}

export interface DeploymentConfig {
  replicas: number
  containers: { name: string; cpu_limit: string; memory_limit: string }[]
}

export interface ImageTagInfo {
  tag: string
  created_at: string
  size: number
}

// 应用成员（R01 归属模型）：role 仅 owner / member
export interface ApplicationMember {
  user_id: string
  username: string
  role: 'owner' | 'member'
  created_at: string
}

export interface AddApplicationMemberPayload {
  user_id: string
  role: string
}

export interface ApplicationListParams {
  q?: string
  page?: number
  page_size?: number
}

export interface CreateApplicationPayload {
  name: string
  git_repo: string
  dockerfile_path?: string
  default_replicas?: number
  cpu_limit?: string
  memory_limit?: string
  registry_type?: string
  registry_url?: string
  registry_credential_id?: string
}

export interface UpdateApplicationPayload {
  name?: string
  git_repo?: string
  dockerfile_path?: string
  default_replicas?: number
  cpu_limit?: string
  memory_limit?: string
  registry_type?: string
  registry_url?: string
  registry_credential_id?: string
}
