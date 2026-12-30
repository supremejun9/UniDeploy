import { apiDelete, apiGet, apiPost, apiPut } from './client'

import type {
  AddApplicationMemberPayload,
  Application,
  ApplicationEnvPermissions,
  ApplicationGitOpsBinding,
  ApplicationListParams,
  ApplicationListResult,
  ApplicationMember,
  ApplicationOption,
  ApplicationRuntimeConfig,
  BindEnvironmentPayload,
  CreateApplicationPayload,
  DeploymentConfig,
  DeploymentLocationOptions,
  DockerfileSource,
  EnvironmentOnboardPreflight,
  ImageTagInfo,
  ManifestSummary,
  NetworkCompanionDiscoveryResult,
  ProbeSpec,
  ScaleApplicationPayload,
  ScaleApplicationResult,
  UnbindEnvironmentPayload,
  UpdateApplicationPayload,
} from '../types/application'
import type { DeploymentRecord } from '../types/deployment'

export async function listApplications(
  params: ApplicationListParams,
): Promise<ApplicationListResult> {
  const res = await apiGet<ApplicationListResult>('/v1/applications', { params })
  return res.data
}

// 应用部署位置筛选选项：环境下拉与命名空间下拉数据源
export async function listDeploymentLocationOptions(environmentId?: string): Promise<DeploymentLocationOptions> {
  const res = await apiGet<DeploymentLocationOptions>('/v1/applications/deployment-locations', {
    params: environmentId ? { environment_id: environmentId } : undefined,
  })
  return res.data
}

/** 应用下拉选项（批次 3.8）：后端轻量接口，替代全量串行分页遍历 */
export async function listApplicationOptions(): Promise<ApplicationOption[]> {
  const res = await apiGet<ApplicationOption[]>(
    '/v1/applications/options',
  )
  return res.data
}

/**
 * 拉取全量应用（按页遍历）：替代硬编码 page_size:100 的单页请求，
 * 应用数超过单页上限时不再静默丢数据。安全上限 50 页，防接口异常时死循环。
 */
export async function listAllApplications(): Promise<Application[]> {
  const pageSize = 100
  const out: Application[] = []
  for (let page = 1; page <= 50; page++) {
    const res = await listApplications({ page, page_size: pageSize })
    out.push(...res.items)
    if (out.length >= res.total || res.items.length < pageSize) {
      return out
    }
  }
  return out
}

export async function getApplication(id: string): Promise<Application> {
  const res = await apiGet<Application>(
    `/v1/applications/${id}`,
  )
  return res.data
}

// 应用实际运行配置(集群 Deployment 只读读取,与 GitOps 期望配置互为对照)
export async function getApplicationRuntimeConfig(
  id: string,
): Promise<ApplicationRuntimeConfig[]> {
  const res = await apiGet<ApplicationRuntimeConfig[]>(`/v1/applications/${id}/runtime-config`)
  return res.data
}

export async function createApplication(payload: CreateApplicationPayload): Promise<Application> {
  const res = await apiPost<Application>(
    '/v1/applications',
    payload,
    { timeout: 30000 }, // K8s namespace validation followed by GitOps initialization.
  )
  return res.data
}

export async function updateApplication(
  id: string,
  payload: UpdateApplicationPayload,
): Promise<Application> {
  const res = await apiPut<Application>(
    `/v1/applications/${id}`,
    payload,
  )
  return res.data
}

export async function deleteApplication(
  id: string,
  historical?: { confirmation: string; reason: string },
  liveCleanup?: {
    argoEnvIds: string[]
    gitEnvIds: string[]
    confirmed: string
    reason: string
    destroyWorkload?: boolean
    confirmName?: string
  },
): Promise<void> {
  let data: unknown
  if (historical) data = { cleanup_argo: true, ...historical }
  else if (liveCleanup) {
    data = {
      cleanup_argo: false,
      cleanup_argo_env_ids: liveCleanup.argoEnvIds,
      cleanup_git_env_ids: liveCleanup.gitEnvIds,
      cleanup_confirmed: liveCleanup.confirmed,
      reason: liveCleanup.reason,
      ...(liveCleanup.destroyWorkload
        ? {
            destroy_workload: true,
            confirm_name: liveCleanup.confirmName ?? liveCleanup.confirmed,
          }
        : {}),
    }
  }
  await apiDelete<void>(`/v1/applications/${id}`, {
    data,
    timeout: historical || liveCleanup ? 60_000 : undefined,
  })
}

// 接管设置：免管字段整体覆写（合并 checksum 免管后透传 ArgoCD ignoreDifferences）
export async function updateTakeoverIgnoreFields(
  id: string,
  fields: string[],
): Promise<GitOpsIgnoreFieldsResult> {
  const res = await apiPut<GitOpsIgnoreFieldsResult>(
    `/v1/applications/${id}/takeover/ignore-fields`,
    { fields },
    { timeout: 40_000 },
  )
  return res.data
}

export interface GitOpsIgnoreFieldsResult {
  environment_id: string
  argocd_application: string
  fields: string[]
  checksum_fields?: string[]
}

/** 读取应用在指定环境的 ArgoCD 免管字段（覆盖接管中与已毕业 GitOps 应用） */
export async function getGitOpsIgnoreFields(
  id: string,
  environmentId?: string,
): Promise<GitOpsIgnoreFieldsResult> {
  const res = await apiGet<GitOpsIgnoreFieldsResult>(
    `/v1/applications/${id}/gitops/ignore-fields`,
    environmentId ? { params: { environment_id: environmentId } } : undefined,
  )
  return res.data
}

/** 更新应用在指定环境的 ArgoCD 免管字段（覆盖接管中与已毕业 GitOps 应用） */
export async function updateGitOpsIgnoreFields(
  id: string,
  fields: string[],
  environmentId?: string,
): Promise<GitOpsIgnoreFieldsResult> {
  const res = await apiPut<GitOpsIgnoreFieldsResult>(
    `/v1/applications/${id}/gitops/ignore-fields`,
    { environment_id: environmentId, fields },
    { timeout: 40_000 },
  )
  return res.data
}

export interface ManagedArgoApp {
  name: string
  project: string
  environment_id: string
  environment_name: string
  state?: 'sent' | 'acknowledged' | 'done'
}

export interface ApplicationDeletionPreview {
  items: ManagedArgoApp[]
  confirmation: string
  in_progress: boolean
  cleanup_git_files: boolean
}

export async function listManagedArgoApps(id: string): Promise<ApplicationDeletionPreview> {
  const res = await apiGet<ApplicationDeletionPreview>(`/v1/applications/${id}/managed-argo-apps`)
  return res.data
}

export interface LiveCleanupTarget {
  environment_id: string
  environment_name: string
  argo_app: string
  project: string
  namespace: string
  repo_url: string
  values_dir: string
  values_path: string
  revision: string
}

export interface LiveCleanupPreview {
  targets: LiveCleanupTarget[]
  /** 非空表示不可选实时清理（接管/历史清单应用走原清单核验收尾） */
  blocked?: string
}

export async function listLiveCleanupTargets(id: string): Promise<LiveCleanupPreview> {
  const res = await apiGet<LiveCleanupPreview>(
    `/v1/applications/${id}/live-cleanup-targets`,
  )
  return res.data
}

export async function listApplicationImages(
  id: string,
  limit = 50,
  environmentId?: string,
): Promise<ImageTagInfo[]> {
  const res = await apiGet<ImageTagInfo[]>(
    `/v1/applications/${id}/images`,
    { params: { limit, ...(environmentId ? { environment_id: environmentId } : {}) } },
  )
  return res.data
}

// 应用源码仓分支/Tag 列表（流水线触发构建的 TAG 下拉数据源）
export interface ApplicationGitRefs {
  branches: string[]
  tags: string[]
}

export async function listApplicationGitRefs(id: string): Promise<ApplicationGitRefs> {
  const res = await apiGet<ApplicationGitRefs>(`/v1/applications/${id}/git-refs`)
  return res.data
}

// 应用成员管理（R01）：读需应用归属，增删仅 owner 与 admin（后端判定）
export async function listApplicationMembers(id: string): Promise<ApplicationMember[]> {
  const res = await apiGet<ApplicationMember[]>(
    `/v1/applications/${id}/members`,
  )
  return res.data
}

export async function addApplicationMember(
  id: string,
  payload: AddApplicationMemberPayload,
): Promise<ApplicationMember> {
  const res = await apiPost<ApplicationMember>(
    `/v1/applications/${id}/members`,
    payload,
  )
  return res.data
}

export async function removeApplicationMember(id: string, userId: string): Promise<void> {
  await apiDelete<void>(`/v1/applications/${id}/members/${userId}`)
}

export interface ApplicationValues {
  deployment_config?: DeploymentConfig
  deployment_config_error?: string
  manifest_summary?: ManifestSummary
  repo_url: string
  branch: string
  kustomize_path?: string
  chart_path?: string
  file_path: string
  content: string
  /** v2.0 多文件 Kustomize 清单（kustomization.yaml / deployment.yaml / service.yaml / ingress.yaml） */
  files?: Record<string, string>
  /** krusty 纯内存最终渲染预览 YAML（只读） */
  rendered_yaml?: string
  last_commit_id: string
  read_only_reason?: string
  /** 当前环境是否需要变更审批（生产或开启部署审批） */
  requires_approval?: boolean
  /** 按环境读取时的目标环境 ID（应用维度读取为空） */
  environment_id?: string
  /** 存量单文件配置在所有环境共享时的提示文案 */
  env_note?: string
}

export interface EnvOverridePayload {
  name: string
  value?: string
  delete?: boolean
}

export interface UpdateDeploymentConfigPayload {
  replicas?: number
  containers: {
    name: string
    cpu_request?: string
    memory_request?: string
    cpu_limit?: string
    memory_limit?: string
  }[]
  envs?: EnvOverridePayload[]
  replace_all_literal_envs?: boolean
  readiness_probe?: ProbeSpec
  last_commit_id: string
  base_commit_sha?: string
  description?: string
}

export interface ConfigChangeSaveResult {
  commit_id?: string
  pending_approval?: boolean
  deployment_id?: string
}

export async function saveDeploymentConfig(
  id: string,
  payload: UpdateDeploymentConfigPayload,
  environmentId?: string,
): Promise<ConfigChangeSaveResult> {
  const res = await apiPut<ConfigChangeSaveResult>(`/v1/applications/${id}/deployment-config`, payload, {
    timeout: 90000,
    params: environmentId ? { environment_id: environmentId } : undefined,
  })
  return res.data
}
export async function getApplicationValues(id: string, environmentId?: string): Promise<ApplicationValues> {
  const res = await apiGet<ApplicationValues>(
    `/v1/applications/${id}/template-values`,
    { params: environmentId ? { environment_id: environmentId } : undefined },
  )
  return res.data
}
export async function discoverApplicationNetworkCompanions(
  id: string,
  environmentId?: string,
): Promise<NetworkCompanionDiscoveryResult> {
  const res = await apiGet<NetworkCompanionDiscoveryResult>(
    `/v1/applications/${id}/template-values/discover-network`,
    { params: environmentId ? { environment_id: environmentId } : undefined },
  )
  return res.data
}
export async function saveApplicationValues(
  id: string,
  payload: {
    content?: string
    file_path?: string
    files?: Record<string, string>
    last_commit_id: string
    base_commit_sha?: string
    message: string
  },
  environmentId?: string,
): Promise<ConfigChangeSaveResult> {
  const res = await apiPut<ConfigChangeSaveResult>(`/v1/applications/${id}/template-values`, payload, {
    timeout: 90000,
    params: environmentId ? { environment_id: environmentId } : undefined,
  })
  return res.data
}

export interface RestartApplicationResult {
  commit_id?: string
  pending_approval?: boolean
  deployment_id?: string
  record?: DeploymentRecord
}

/** 一键滚动重启：更新 kubectl.kubernetes.io/restartedAt（生产/审批环境自动生成滚动重启审批单） */
export async function restartApplication(
  id: string,
  payload: { environment_id?: string; reason?: string },
): Promise<RestartApplicationResult> {
  const res = await apiPost<RestartApplicationResult>(
    `/v1/applications/${id}/restart`,
    payload,
    { timeout: 60000 },
  )
  return res.data
}

/** 更新环境级 ArgoCD 同步与自动自愈策略（auto_sync / self_heal） */
export async function updateGitOpsSyncPolicy(
  id: string,
  payload: { environment_id: string; auto_sync?: boolean; self_heal?: boolean },
): Promise<ApplicationGitOpsBinding> {
  const res = await apiPut<ApplicationGitOpsBinding>(
    `/v1/applications/${id}/gitops/sync-policy`,
    payload,
    { timeout: 30000 },
  )
  return res.data
}

export interface ApplicationBuildConfig {
  environment_id: string
  /** Git 仓库为应用级共享，仅回显 */
  git_repo: string
  registry_type: string
  registry_url: string
  registry_project?: string
  registry_credential_id?: string
  dockerfile_source: DockerfileSource
  dockerfile_path?: string
  build_template_id?: string
  /** 钉住的构建模板版本号（>0 按版本快照解析；缺省/0 兼容历史数据） */
  build_template_version?: number
  build_template_params?: Record<string, string>
  dockerfile_inline?: string
  /** inline Dockerfile 的 ARG 参数覆盖值：仅非空值生效，空值=ARG 默认值 */
  inline_params?: Record<string, string>
  /** true = 该环境尚未单独保存，当前值为创建应用时填写的应用级初始值 */
  inherited: boolean
}

export async function getApplicationBuildConfig(id: string, environmentId: string): Promise<ApplicationBuildConfig> {
  const res = await apiGet<ApplicationBuildConfig>(
    `/v1/applications/${id}/build-config`,
    { params: { environment_id: environmentId } },
  )
  return res.data
}

export async function saveApplicationBuildConfig(
  id: string,
  environmentId: string,
  payload: {
    registry_type: string
    registry_url?: string
    registry_project?: string
    registry_credential_id?: string
    dockerfile_source: DockerfileSource
    dockerfile_path?: string
    build_template_id?: string
    build_template_version?: number
    build_template_params?: Record<string, string>
    dockerfile_inline?: string
    inline_params?: Record<string, string>
  },
): Promise<ApplicationBuildConfig> {
  const res = await apiPut<ApplicationBuildConfig>(`/v1/applications/${id}/build-config`, payload, {
    params: { environment_id: environmentId },
  })
  return res.data
}

/** 接入新环境前置探测：校验接管锁、已有绑定及目标集群全命名空间的存量同名 Deployment */
export async function preflightEnvironmentOnboard(
  id: string,
  environmentId: string,
): Promise<EnvironmentOnboardPreflight> {
  const res = await apiGet<EnvironmentOnboardPreflight>(`/v1/applications/${id}/environments/${environmentId}/preflight`, {
    timeout: 20000,
  })
  return res.data
}

/** 显式接入新环境：支持无存量全新初始化（envs/<env>/<app>/）与存量负载 0 重启原地收编 */
export async function bindApplicationEnvironment(
  id: string,
  payload: BindEnvironmentPayload,
): Promise<ApplicationGitOpsBinding> {
  const res = await apiPost<ApplicationGitOpsBinding>(`/v1/applications/${id}/environments`, payload, {
    timeout: 30000,
  })
  return res.data
}

/** 查询当前用户在指定应用×环境的操作权限及拦截原因 */
export async function getApplicationEnvPermissions(
  id: string,
  environmentId: string,
): Promise<ApplicationEnvPermissions> {
  const res = await apiGet<ApplicationEnvPermissions>(`/v1/applications/${id}/permissions`, {
    params: { environment_id: environmentId },
  })
  return res.data
}

/** 非生产环境一键休眠停机（Scale to 0）或恢复运行（按 last_nonzero_replicas 恢复） */
export async function scaleApplication(
  id: string,
  payload: ScaleApplicationPayload,
): Promise<ScaleApplicationResult> {
  const res = await apiPost<ScaleApplicationResult>(`/v1/applications/${id}/scale`, payload, {
    timeout: 60000,
  })
  return res.data
}

/** 解除单环境绑定（默认仅解除平台纳管并清理该环境 envs/<env>/<app>/，保留集群运行 Pod） */
export async function unbindApplicationEnvironment(
  id: string,
  envId: string,
  body?: UnbindEnvironmentPayload,
): Promise<void> {
  await apiDelete<void>(`/v1/applications/${id}/environments/${envId}`, {
    data: body,
    timeout: 45000,
  })
}


// ---- 非 K8s 主机环境的 Docker 容器实时查询 / 日志 / 重启 ----

export interface HostDockerContainer {
  host_id: string
  host_name: string
  host_addr: string
  container_id: string
  name: string
  image: string
  state: string
  status: string
  ports: string
  created_at: string
  cpu_percent?: string
  mem_usage?: string
  mem_percent?: string
}

export interface HostDockerHostError {
  host_id: string
  host_name: string
  host_addr: string
  error: string
}

export interface HostDockerListResult {
  environment_id: string
  filter_prefix: string
  containers: HostDockerContainer[]
  host_errors?: HostDockerHostError[]
}

export async function listHostDockerContainers(
  applicationId: string,
  environmentId: string,
): Promise<HostDockerListResult> {
  const res = await apiGet<HostDockerListResult>(
    `/v1/applications/${encodeURIComponent(applicationId)}/docker/containers`,
    { params: { environment_id: environmentId }, timeout: 20000 },
  )
  return res.data
}

export async function getHostDockerContainerLogs(
  applicationId: string,
  params: { environment_id: string; host_id: string; container: string; tail?: number },
): Promise<{ logs: string }> {
  const res = await apiGet<{ logs: string }>(
    `/v1/applications/${encodeURIComponent(applicationId)}/docker/logs`,
    { params, timeout: 20000 },
  )
  return res.data
}

export async function restartHostDockerContainer(
  applicationId: string,
  payload: { environment_id: string; host_id: string; container: string },
): Promise<{ restarted: boolean }> {
  const res = await apiPost<{ restarted: boolean }>(
    `/v1/applications/${encodeURIComponent(applicationId)}/docker/restart`,
    payload,
    { timeout: 35000 },
  )
  return res.data
}
