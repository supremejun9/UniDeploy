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

// 应用的一次部署位置：环境 + 命名空间（同名应用可部署到多个环境/命名空间）
export interface DeploymentLocation {
  environment_id: string
  environment_name: string
  namespace: string
}

export interface Application {
  deployment_config?: DeploymentConfig
  deployment_config_error?: string
  takeover?: TakeoverBinding
  gitops?: {
    repo_url: string
    revision: string
    chart_path: string
    values_path: string
    environment_id?: string
    namespace?: string
  }
  // 列表接口装配的部署位置；详情等接口可能不带
  deployment_locations?: DeploymentLocation[]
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
  environment_id?: string
  namespace?: string
  page?: number
  page_size?: number
}

// 应用部署位置筛选选项（环境下拉与命名空间下拉数据源）
export interface DeploymentLocationOptions {
  environments: { id: string; name: string }[]
  namespaces: string[]
}

export interface CreateApplicationPayload {
  environment_id?: string
  namespace?: string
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
