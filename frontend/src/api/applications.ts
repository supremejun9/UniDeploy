import { apiDelete, apiGet, apiPost, apiPut } from './client'

import type {
  AddApplicationMemberPayload,
  Application,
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
  UpdateApplicationPayload,
  TakeoverBinding,
} from '../types/application'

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
  liveCleanup?: { argoEnvIds: string[]; gitEnvIds: string[]; confirmed: string; reason: string },
): Promise<void> {
  let data: unknown
  if (historical) data = { cleanup_argo: true, ...historical }
  else if (liveCleanup) data = { cleanup_argo: false, cleanup_argo_env_ids: liveCleanup.argoEnvIds, cleanup_git_env_ids: liveCleanup.gitEnvIds, cleanup_confirmed: liveCleanup.confirmed, reason: liveCleanup.reason }
  await apiDelete<void>(`/v1/applications/${id}`, {
    data,
    timeout: historical || liveCleanup ? 60_000 : undefined,
  })
}

// 毕业手动入口：接管登记的绑定转移为 GitOps（批次 A），ArgoCD/模板仓资源归应用生命周期。
// 跨环境已毕业应用再次毕业时：默认转正保留（unbindOnly=false，登记本环境绑定、不丢环境）；
// 显式 unbindOnly=true 走「解除离开」（旧行为，清空 takeover 不登记新绑定）。
export async function graduateApplication(
  id: string,
  opts?: { unbindOnly?: boolean },
): Promise<void> {
  const body = opts?.unbindOnly === undefined ? undefined : { unbind_only: opts.unbindOnly }
  await apiPost<void>(`/v1/applications/${id}/graduate`, body)
}

// 接管设置：免管字段整体覆写（合并 checksum 免管后透传 ArgoCD ignoreDifferences）
export async function updateTakeoverIgnoreFields(
  id: string,
  fields: string[],
): Promise<TakeoverBinding> {
  const res = await apiPut<TakeoverBinding>(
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
  repo_url: string
  branch: string
  chart_path: string
  file_path: string
  content: string
  last_commit_id: string
  read_only_reason?: string
  /** 按环境读取时的目标环境 ID（应用维度读取为空） */
  environment_id?: string
  /** 存量单文件 values 在所有环境共享时的提示文案 */
  env_note?: string
}

export interface UpdateDeploymentConfigPayload {
  replicas?: number
  containers: { name: string; cpu_limit?: string; memory_limit?: string }[]
  last_commit_id: string
}

export async function saveDeploymentConfig(
  id: string,
  payload: UpdateDeploymentConfigPayload,
  environmentId?: string,
): Promise<{ commit_id: string }> {
  const res = await apiPut<{ commit_id: string }>(`/v1/applications/${id}/deployment-config`, payload, {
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
export async function saveApplicationValues(
  id: string,
  payload: { content: string; last_commit_id: string; message: string },
  environmentId?: string,
): Promise<{ commit_id: string }> {
  const res = await apiPut<{ commit_id: string }>(`/v1/applications/${id}/template-values`, payload, {
    timeout: 90000,
    params: environmentId ? { environment_id: environmentId } : undefined,
  })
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

/** 显式接入新环境：初始化该环境 values.yaml 并登记 application_gitops_bindings */
export async function bindApplicationEnvironment(
  id: string,
  payload: BindEnvironmentPayload,
): Promise<ApplicationGitOpsBinding> {
  const res = await apiPost<ApplicationGitOpsBinding>(`/v1/applications/${id}/environments`, payload, {
    timeout: 30000,
  })
  return res.data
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
