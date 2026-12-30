import type { Paged } from './api'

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
  /** 差异免管字段（JSON Pointer）：透传 ArgoCD ignoreDifferences，不再参与漂移检测 */
  ignore_fields?: string[]
}

// 应用的一次部署位置：环境 + 命名空间（同名应用可部署到多个环境/命名空间）
export interface DeploymentLocation {
  environment_id: string
  environment_name: string
  namespace: string
  /** 生产标记来自环境显式字段 is_production，列表页据此渲染红色标签 */
  is_production?: boolean
  /** 环境部署形态（gitops / host）：列表页据此区分 K8s 与 Docker 主机应用 */
  env_type?: string
}

/** 应用最近一次成功发布摘要（列表页「当前版本 / 最近发布」列使用） */
export interface ApplicationLatestDeployment {
  id: string
  image_tag: string
  environment_id?: string
  environment_name?: string
  deployed_by?: string
  deployed_at: string
  /** deployment（ArgoCD 部署记录）或 pipeline（主机 SSH 流水线） */
  source?: 'deployment' | 'pipeline'
}

/** 应用在单个环境的 GitOps 绑定（详情接口按环境返回，权威来源绑定表） */
export interface ApplicationGitOpsBinding {
  id?: string
  environment_id: string
  namespace?: string
  repo_url: string
  revision: string
  kustomize_path?: string
  chart_path?: string
  values_path?: string
  workload_kind?: string
  workload_name?: string
  target_container?: string
  origin?: string
  auto_sync?: boolean
  self_heal?: boolean
  hpa_managed?: boolean
  ignore_fields?: string[]
  last_nonzero_replicas?: number
  argocd_application?: string
  project?: string
  last_synced_commit_sha?: string
}

export interface ApplicationEnvVersion {
  environment_id: string
  environment_name: string
  is_production: boolean
  env_type?: string
  sort_order: number
  namespace?: string
  workload_name?: string
  image_tag?: string
  image_digest?: string
  deployment_id?: string
  deployment_status?: string
  deployed_at?: string
  desired_replicas?: number
  ready_replicas?: number
  hpa_managed?: boolean
  is_sleeping?: boolean
  health_status?: 'healthy' | 'unhealthy' | 'sleeping' | 'unknown'
  promote_next_env_id?: string
}

export interface EnvVarSummary {
  name: string
  value?: string
  /** "" | "secretKeyRef" | "configMapKeyRef" | "fieldRef" | "resourceFieldRef" */
  ref_type?: string
  ref_name?: string
  ref_key?: string
}

export interface ProbeSpec {
  enabled: boolean
  type?: 'http' | 'tcp'
  path?: string
  port?: number
  initial_delay_seconds?: number
  period_seconds?: number
}

export interface ServicePortSummary {
  service_name: string
  type: string
  port: number
  target_port: string
  protocol: string
  source?: 'gitops' | 'live_k8s'
}

export interface IngressHostSummary {
  ingress_name: string
  host: string
  path: string
  tls: boolean
  source?: 'gitops' | 'live_k8s'
}

export interface NetworkCompanionCandidate {
  kind: 'Service' | 'Ingress'
  name: string
  namespace: string
  file_name: string
  summary: string
  yaml?: string
  already_managed: boolean
  is_shared?: boolean
  shared_with?: string[]
  conflict_reason?: string
  importable: boolean
}

export interface NetworkCompanionDiscoveryResult {
  environment_name: string
  namespace: string
  workload_name: string
  items: NetworkCompanionCandidate[]
}

export interface ContainerSummary {
  name: string
  image: string
  is_target: boolean
  cpu_request?: string
  memory_request?: string
  cpu_limit?: string
  memory_limit?: string
  envs?: EnvVarSummary[]
  secret_refs?: string[]
}

export interface ManifestSummary {
  workload_kind: string
  workload_name: string
  namespace: string
  target_container: string
  image: string
  replicas: number
  hpa_managed: boolean
  restarted_at?: string
  pull_secrets?: string[]
  containers: ContainerSummary[]
  readiness_probe?: ProbeSpec
  services?: ServicePortSummary[]
  ingresses?: IngressHostSummary[]
  rendered_yaml: string
}

export interface Application {
  deployment_config?: DeploymentConfig
  deployment_config_error?: string
  // GitOps 配置快照同步时间;仅展示提示,编辑表单走 template-values 实时读
  deployment_config_synced_at?: string
  takeover?: TakeoverBinding
  graduation_attempted_at?: string
  gitops?: {
    repo_url: string
    revision: string
    kustomize_path?: string
    chart_path?: string
    values_path?: string
    workload_kind?: string
    workload_name?: string
    target_container?: string
    origin?: string
    auto_sync?: boolean
    self_heal?: boolean
    hpa_managed?: boolean
    ignore_fields?: string[]
    last_nonzero_replicas?: number
    environment_id?: string
    namespace?: string
    argocd_application?: string
    project?: string
  }
  // 详情接口返回的多环境绑定；列表接口不装配。仅在无该字段时回退 gitops 主绑定
  gitops_bindings?: ApplicationGitOpsBinding[]
  // 列表接口装配的部署位置；详情等接口可能不带
  deployment_locations?: DeploymentLocation[]
  // 列表接口 with_runtime=true 装配的聚合运行状态；详情接口可能不带
  runtime_status?: ApplicationRuntimeStatus
  // 列表接口装配的最近一次成功发布摘要（覆盖 ArgoCD 部署与主机 SSH 流水线）
  latest_deployment?: ApplicationLatestDeployment
  /** 所属项目/业务组（可空，删除项目组不级联删除应用） */
  project_id?: string | null
  project_name?: string
  /** 列表接口装配的多环境版本矩阵摘要 */
  env_versions?: ApplicationEnvVersion[]
  id: string
  name: string
  git_repo: string
  dockerfile_path: string
  /** Dockerfile 来源三选一：repo 仓库内（默认）/ template 平台模板 / inline 自定义内容 */
  dockerfile_source?: DockerfileSource
  build_template_id?: string
  /** 钉住的构建模板版本号（>0 按版本快照解析；缺省/0 兼容历史数据） */
  build_template_version?: number
  build_template_params?: Record<string, string>
  dockerfile_inline?: string
  default_replicas: number
  cpu_request?: string
  memory_request?: string
  cpu_limit: string
  memory_limit: string
  registry_type: string
  registry_url: string
  registry_project: string
  registry_credential_id: string
  created_by: string
  created_at: string
  updated_at: string
}

// 聚合运行状态：healthy 所有位置 ready==desired（未部署按 0/0 健康）；
// unhealthy 存在 ready<desired；读取失败且无 unhealthy 为 unknown
export interface ApplicationRuntimeStatus {
  desired_replicas: number
  ready_replicas: number
  status: 'healthy' | 'unhealthy' | 'sleeping' | 'unknown'
  sleeping?: boolean
  locations?: {
    environment_name: string
    namespace: string
    desired_replicas: number
    ready_replicas: number
    not_found: boolean
    error?: string
  }[]
}

// 列表页状态 Tab 计数（q/环境/命名空间过滤后的全量，unknown 仅计入 total）
export interface ApplicationStatusCounts {
  total: number
  healthy: number
  unhealthy: number
}

export interface ApplicationListResult extends Paged<Application> {
  status_counts?: ApplicationStatusCounts
}

export interface DeploymentConfig {
  replicas: number
  hpa_managed?: boolean
  containers: {
    name: string
    cpu_request?: string
    memory_request?: string
    cpu_limit: string
    memory_limit: string
  }[]
  envs?: EnvVarSummary[]
  readiness_probe?: ProbeSpec
}

export interface ImageTagInfo {
  tag: string
  created_at: string
  size?: number
  source?: 'artifact' | 'registry' | 'both'
  git_commit?: string
  git_ref?: string
  build_number?: number
  digest?: string
  pushed_at?: string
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
  project_id?: string
  page?: number
  page_size?: number
  with_runtime?: boolean
  with_matrix?: boolean
  status?: 'healthy' | 'unhealthy'
}

// 应用部署位置筛选选项（环境下拉与命名空间下拉数据源）
export interface DeploymentLocationOptions {
  environments: { id: string; name: string; is_production: boolean }[]
  namespaces: string[]
}

/** 应用下拉选项（批次 3.8）：后端轻量接口返回的 id+name */
export interface ApplicationOption {
  id: string
  name: string
}

export type DockerfileSource = 'repo' | 'template' | 'inline'

export interface HostDeployInit {
  base_image?: string
  runtime_base_image?: string
  host_ids?: string[]
  transport?: 'direct' | 'job'
  deploy_mode?: 'docker_run' | 'docker_compose'
  container_name?: string
  ports?: string
  restart_policy?: string
  network?: string
  volumes?: string
  env_vars?: string
}

export interface CreateApplicationPayload {
  environment_id?: string
  namespace?: string
  project_id?: string | null
  name: string
  git_repo: string
  dockerfile_path?: string
  dockerfile_source?: DockerfileSource
  build_template_id?: string
  build_template_version?: number
  build_template_params?: Record<string, string>
  dockerfile_inline?: string
  default_replicas?: number
  cpu_request?: string
  memory_request?: string
  cpu_limit?: string
  memory_limit?: string
  service_port?: number
  create_service?: boolean
  ingress_host?: string
  ingress_class?: string
  registry_type?: string
  registry_url?: string
  registry_project?: string
  registry_credential_id?: string
  host_deploy_config?: HostDeployInit
}

// 镜像仓库/Dockerfile 已按环境隔离（build-config API），应用级仅保留名称/源码仓/项目组
export interface UpdateApplicationPayload {
  name?: string
  git_repo?: string
  project_id?: string | null
  default_replicas?: number
  cpu_request?: string
  memory_request?: string
  cpu_limit?: string
  memory_limit?: string
}

// 应用实际运行配置(集群 Deployment 只读读取,与 GitOps 期望配置互为对照)
export interface ApplicationRuntimeConfig {
  environment_id: string
  environment_name: string
  namespace: string
  desired_replicas: number
  ready_replicas: number
  // 未部署/读取失败记录无容器信息,后端 nil slice 序列化为 null
  containers:
    | {
        name: string
        cpu_request?: string
        memory_request?: string
        cpu_limit: string
        memory_limit: string
      }[]
    | null
  not_found: boolean
  error?: string
}

// 目标集群中已存在的同名 Deployment 摘要（兼容历史预检返回）
export interface ExistingWorkloadDeployment {
  name: string
  namespace: string
  image: string
  replicas: number
  ready_replicas: number
  already_managed: boolean
}

/** v2.0 环境接入预检返回的集群存量工作负载明细（覆盖同名与异名负载原地收编） */
export interface ExistingClusterWorkload {
  name: string
  namespace: string
  kind: string
  images: string[]
  containers: string[]
  replicas: number
  ready_replicas?: number
  hpa_managed: boolean
  has_service: boolean
  has_ingress: boolean
  plaintext_sensitive_env?: string[]
  managed: boolean
}

export type EnvironmentOnboardPreflightStatus =
  | 'ready'
  | 'already_bound'
  | 'takeover_locked'
  | 'existing_workload'

export interface EnvironmentOnboardPreflight {
  environment_id: string
  environment_name: string
  status: EnvironmentOnboardPreflightStatus
  reason?: string
  blocking_env_name?: string
  allow_create_namespace?: boolean
  existing_workloads?: ExistingClusterWorkload[]
  existing_deployments?: ExistingWorkloadDeployment[]
  conflict_deployments?: ExistingWorkloadDeployment[]
  namespaces?: string[]
  suggested_namespace?: string
}

export interface BindEnvironmentPayload {
  environment_id: string
  namespace: string
  mode?: 'init' | 'adopt'
  clone_from_env_id?: string
  service_port?: number
  create_service?: boolean
  ingress_host?: string
  ingress_class?: string
  workload_name?: string
  workload_kind?: string
  target_container?: string
  include_services?: boolean
  include_ingresses?: boolean
}

export interface ActionPermission {
  allowed: boolean
  reason?: string
}

export interface ApplicationEnvPermissions {
  application_id?: string
  environment_id?: string
  effective_role?: string
  member_role?: string
  is_admin?: boolean
  is_frozen?: boolean
  freeze_reason?: string
  // 后端扁平权限矩阵字段（GET /v1/applications/:id/permissions）
  can_deploy?: boolean
  deploy_reason?: string
  can_edit_config?: boolean
  edit_config_reason?: string
  can_edit_secrets?: boolean
  edit_secrets_reason?: string
  can_restart?: boolean
  restart_reason?: string
  can_scale?: boolean
  scale_reason?: string
  can_rollback?: boolean
  rollback_reason?: string
  can_unbind?: boolean
  unbind_reason?: string
  can_delete_pod?: boolean
  delete_pod_reason?: string
  can_pod_logs?: boolean
  pod_logs_reason?: string
  can_pod_exec?: boolean
  pod_exec_reason?: string
  // 兼容历史嵌套形态及既有单测 mock
  deploy?: ActionPermission
  rollback?: ActionPermission
  edit_config?: ActionPermission
  edit_secrets?: ActionPermission
  restart?: ActionPermission
  scale?: ActionPermission
  unbind?: ActionPermission
  recreate_pod?: ActionPermission
  pod_logs?: ActionPermission
  pod_exec?: ActionPermission
  actions?: Record<string, ActionPermission>
}

export interface ScaleApplicationPayload {
  environment_id: string
  action: 'sleep' | 'wake'
  replicas?: number
  reason?: string
}

export interface ScaleApplicationResult {
  commit_id?: string
  pending_approval?: boolean
  deployment_id?: string
  record?: { id: string; status: string }
}

export interface UnbindEnvironmentPayload {
  destroy_workload?: boolean
  confirm_name?: string
  reason?: string
}
