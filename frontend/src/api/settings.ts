import { apiDelete, apiGet, apiPost, apiPut } from './client'

import type {
  NotificationSettings,
  LDAPConfig,
  LDAPUser,
  LDAPSyncResult,
  JenkinsConfig,
  PlatformSettings,
  PlatformSettingsView,
  RegistryCredential,
  GitLabRepo,
  BuildCredential,
  BuildCredentialOption,
  BuildCredentialType,
  BaseImage,
  BaseImageOption,
  BuildTemplate,
  BuildTemplateOption,
  BuildTemplateParam,
  BuildTemplatePreview,
  BuildTemplateVersion,
  DeployHost,
  DeployHostOption,
  DeployHostTestResult,
  ExpiringCredentialItem,
  NotificationTestResult,
  PipelineTemplate,
  PipelineTemplateNode,
  PipelineTemplateScene,
  PipelineTemplateTargetEnvType,
  PullSecretRepushResult,
  ResourceReferencesResult,
  SecurityScannerTestResult,
  SecurityScannerTestTarget,
  SecurityScannersSettings,
  SecurityScannersSummary,
  SSHAuthType,
} from '../types/setting'
import type { Role } from '../types/role'

// ---- 通知配置 ----

export async function getNotificationSettings(): Promise<NotificationSettings> {
  const res = await apiGet<NotificationSettings>('/v1/settings/notifications')
  return res.data
}

export async function updateNotificationSettings(
  payload: NotificationSettings,
): Promise<NotificationSettings> {
  const res = await apiPut<NotificationSettings>('/v1/settings/notifications', payload)
  return res.data
}

export async function testNotificationSettings(channel?: string): Promise<NotificationTestResult> {
  const res = await apiPost<NotificationTestResult>(
    '/v1/settings/notifications/test',
    channel ? { channel } : {},
    { timeout: 30000 },
  )
  return res.data
}

export async function listExpiringCredentials(days = 7): Promise<ExpiringCredentialItem[]> {
  type RawExpiringItem = ExpiringCredentialItem & {
    category?: string
    sub_type?: string
    days_remaining?: number
  }
  const res = await apiGet<RawExpiringItem[] | { items?: RawExpiringItem[] }>(
    '/v1/settings/expiring-credentials',
    { params: { days } },
  )
  const rawList = Array.isArray(res.data) ? res.data : (res.data?.items ?? [])
  return rawList.map((item) => ({
    ...item,
    kind: item.kind || item.category || '',
    type: item.type || item.sub_type,
    days_left: item.days_left ?? item.days_remaining,
  }))
}

// ---- LDAP 配置 ----

export async function getLDAPConfig(): Promise<LDAPConfig> {
  const res = await apiGet<LDAPConfig>(
    '/v1/settings/ldap',
  )
  return res.data
}

export async function updateLDAPConfig(payload: LDAPConfig): Promise<LDAPConfig> {
  const res = await apiPut<LDAPConfig>(
    '/v1/settings/ldap',
    payload,
  )
  return res.data
}

export async function testLDAPConnection(): Promise<{ ok: boolean; message: string }> {
  const res = await apiPost<{ ok: boolean; message: string }>('/v1/settings/ldap/test')
  return res.data
}

export async function syncLDAPUsers(): Promise<LDAPSyncResult> {
  const res = await apiPost<LDAPSyncResult>(
    '/v1/settings/ldap/sync',
    undefined,
    { timeout: 120_000 },
  )
  return res.data
}

export async function listLDAPUsers(): Promise<LDAPUser[]> {
  const res = await apiGet<LDAPUser[]>(
    '/v1/settings/ldap/users',
  )
  return res.data
}

// ---- Jenkins 全局配置 ----

export async function getJenkinsConfig(): Promise<JenkinsConfig> {
  const res = await apiGet<JenkinsConfig>(
    '/v1/settings/jenkins',
  )
  return res.data
}

export async function updateJenkinsConfig(payload: JenkinsConfig): Promise<JenkinsConfig> {
  const res = await apiPut<JenkinsConfig>(
    '/v1/settings/jenkins',
    payload,
  )
  return res.data
}

export async function testJenkinsConnection(
  payload: Partial<JenkinsConfig> = {},
): Promise<{ ok: boolean; message: string }> {
  const res = await apiPost<{ ok: boolean; message: string }>('/v1/settings/jenkins/test', payload)
  return res.data
}

// ---- DevSecOps 安全扫描集成全局配置 ----

export async function getSecurityScannersSettings(): Promise<SecurityScannersSettings> {
  const res = await apiGet<SecurityScannersSettings>('/v1/settings/security-scanners')
  return res.data
}

export async function updateSecurityScannersSettings(
  payload: SecurityScannersSettings,
): Promise<SecurityScannersSettings> {
  const res = await apiPut<SecurityScannersSettings>('/v1/settings/security-scanners', payload)
  return res.data
}

export async function testSecurityScannerConnection(
  target: SecurityScannerTestTarget,
  settings?: SecurityScannersSettings,
): Promise<SecurityScannerTestResult> {
  const res = await apiPost<SecurityScannerTestResult>(
    '/v1/settings/security-scanners/test',
    { target, settings },
    { timeout: 25000 },
  )
  return res.data
}

export async function getSecurityScannersSummary(): Promise<SecurityScannersSummary> {
  const res = await apiGet<SecurityScannersSummary>('/v1/settings/security-scanners-summary')
  return res.data
}

// ---- 平台运行参数 ----

export async function getPlatformSettings(): Promise<PlatformSettingsView> {
  const res = await apiGet<PlatformSettingsView>('/v1/settings/platform')
  return res.data
}

export async function updatePlatformSettings(
  payload: PlatformSettings,
): Promise<PlatformSettingsView> {
  const res = await apiPut<PlatformSettingsView>('/v1/settings/platform', payload)
  return res.data
}

// ---- 镜像仓库凭证 ----

export async function listCredentials(): Promise<RegistryCredential[]> {
  const res = await apiGet<RegistryCredential[]>('/v1/credentials')
  return res.data
}

export interface CredentialPayload {
  name: string
  type: string
  username: string
  /** 编辑时留空表示沿用已保存密钥 */
  secret?: string
  registry_url?: string
  insecure_skip_tls_verify?: boolean
  region?: string
  project_id?: string
  expires_at?: string | null
}

export async function createCredential(payload: CredentialPayload): Promise<RegistryCredential> {
  const res = await apiPost<RegistryCredential>('/v1/credentials', payload)
  return res.data
}

export async function updateCredential(
  id: string,
  payload: Partial<CredentialPayload>,
): Promise<RegistryCredential> {
  const res = await apiPut<RegistryCredential>(`/v1/credentials/${id}`, payload)
  return res.data
}

export async function deleteCredential(id: string): Promise<void> {
  await apiDelete<void>(`/v1/credentials/${id}`)
}

export async function testCredential(id: string): Promise<{ ok: boolean; message: string }> {
  const res = await apiPost<{ ok: boolean; message: string }>(`/v1/credentials/${id}/test`)
  return res.data
}

export async function getCredentialReferences(id: string): Promise<ResourceReferencesResult> {
  const res = await apiGet<ResourceReferencesResult>(`/v1/credentials/${id}/references`)
  return res.data
}

export async function repushCredentialPullSecrets(id: string): Promise<PullSecretRepushResult> {
  const res = await apiPost<PullSecretRepushResult>(
    `/v1/credentials/${id}/repush-pull-secrets`,
    undefined,
    { timeout: 60000 },
  )
  return res.data
}

// ---- 应用表单镜像仓库选项（登录用户可读）----

export interface CredentialOption {
  id: string
  name: string
  type: string
  username: string
  registry_url?: string
  region?: string
  project_id?: string
}

export async function listCredentialOptions(): Promise<CredentialOption[]> {
  const res = await apiGet<CredentialOption[]>('/v1/registry/credential-options')
  return res.data
}

// 凭证对应仓库的项目/组织列表（Harbor 项目、华为云 SWR 组织）
export async function listCredentialProjects(credentialId: string): Promise<string[]> {
  const res = await apiGet<string[]>(
    `/v1/registry/credentials/${credentialId}/projects`,
  )
  return res.data
}

// ---- GitLab 仓库接入配置 ----

export async function listGitLabRepos(): Promise<GitLabRepo[]> {
  const res = await apiGet<GitLabRepo[]>(
    '/v1/settings/gitlab/repos',
  )
  return res.data
}

export interface GitLabRepoPayload {
  name: string
  url: string
  /** 编辑时留空表示沿用已保存 Token */
  token?: string
  default_branch?: string
  purpose: string
  expires_at?: string | null
}

export async function createGitLabRepo(payload: GitLabRepoPayload): Promise<GitLabRepo> {
  const res = await apiPost<GitLabRepo>(
    '/v1/settings/gitlab/repos',
    payload,
  )
  return res.data
}

export async function updateGitLabRepo(
  id: string,
  payload: Partial<GitLabRepoPayload>,
): Promise<GitLabRepo> {
  const res = await apiPut<GitLabRepo>(
    `/v1/settings/gitlab/repos/${id}`,
    payload,
  )
  return res.data
}

export async function deleteGitLabRepo(id: string): Promise<void> {
  await apiDelete<void>(`/v1/settings/gitlab/repos/${id}`)
}

export async function testGitLabRepo(id: string): Promise<{ ok: boolean; message: string }> {
  const res = await apiPost<{ ok: boolean; message: string }>(`/v1/settings/gitlab/repos/${id}/test`)
  return res.data
}

export async function getGitLabRepoReferences(id: string): Promise<ResourceReferencesResult> {
  const res = await apiGet<ResourceReferencesResult>(`/v1/settings/gitlab/repos/${id}/references`)
  return res.data
}

// ---- 角色管理 ----

export async function listRoles(): Promise<Role[]> {
  const res = await apiGet<Role[]>('/v1/roles')
  return res.data
}

export async function createRole(payload: {
  name: string
  description: string
  permissions: string[]
}): Promise<Role> {
  const res = await apiPost<Role>('/v1/roles', payload)
  return res.data
}

export async function updateRole(
  id: string,
  payload: { name: string; description: string; permissions: string[] },
): Promise<Role> {
  const res = await apiPut<Role>(
    `/v1/roles/${id}`,
    payload,
  )
  return res.data
}

export async function deleteRole(id: string): Promise<void> {
  await apiDelete<void>(`/v1/roles/${id}`)
}

// ---- Native 构建凭证（Maven settings.xml / NPM .npmrc / Git 私仓令牌）----

export async function listBuildCredentials(): Promise<BuildCredential[]> {
  const res = await apiGet<BuildCredential[]>('/v1/settings/build-credentials')
  return res.data
}

export interface BuildCredentialPayload {
  name: string
  type: BuildCredentialType
  /** 编辑时留空表示沿用已保存内容 */
  secret?: string
  /** git_token 专用：私仓 host（如 gitlab.company.com） */
  host?: string
  remarks?: string
  expires_at?: string | null
}

export async function createBuildCredential(payload: BuildCredentialPayload): Promise<BuildCredential> {
  const res = await apiPost<BuildCredential>('/v1/settings/build-credentials', payload)
  return res.data
}

export async function updateBuildCredential(
  id: string,
  payload: Partial<BuildCredentialPayload>,
): Promise<BuildCredential> {
  const res = await apiPut<BuildCredential>(`/v1/settings/build-credentials/${id}`, payload)
  return res.data
}

export async function deleteBuildCredential(id: string): Promise<void> {
  await apiDelete<void>(`/v1/settings/build-credentials/${id}`)
}

export async function getBuildCredentialReferences(id: string): Promise<ResourceReferencesResult> {
  const res = await apiGet<ResourceReferencesResult>(`/v1/settings/build-credentials/${id}/references`)
  return res.data
}

export async function listBuildCredentialOptions(): Promise<BuildCredentialOption[]> {
  const res = await apiGet<BuildCredentialOption[]>('/v1/settings/build-credential-options')
  return res.data
}

// ---- Native 基础镜像库（系统设置集中维护，流水线下拉选择）----

export async function listBaseImages(): Promise<BaseImage[]> {
  const res = await apiGet<BaseImage[]>(
    '/v1/settings/base-images',
  )
  return res.data
}

export interface BaseImagePayload {
  name: string
  image_ref: string
  remarks?: string
}

export async function createBaseImage(payload: BaseImagePayload): Promise<BaseImage> {
  const res = await apiPost<BaseImage>(
    '/v1/settings/base-images',
    payload,
  )
  return res.data
}

export async function updateBaseImage(
  id: string,
  payload: Partial<BaseImagePayload>,
): Promise<BaseImage> {
  const res = await apiPut<BaseImage>(
    `/v1/settings/base-images/${id}`,
    payload,
  )
  return res.data
}

export async function deleteBaseImage(id: string): Promise<void> {
  await apiDelete<void>(`/v1/settings/base-images/${id}`)
}

export async function listBaseImageOptions(): Promise<BaseImageOption[]> {
  const res = await apiGet<BaseImageOption[]>(
    '/v1/settings/base-image-options',
  )
  return res.data
}

// ---- 平台托管 Dockerfile 模板（系统设置集中维护，应用三选一引用）----

export async function listBuildTemplates(): Promise<BuildTemplate[]> {
  const res = await apiGet<BuildTemplate[]>(
    '/v1/settings/build-templates',
  )
  return res.data
}

export interface BuildTemplatePayload {
  name: string
  category?: string
  params_schema?: BuildTemplateParam[]
  content: string
  remarks?: string
}

export async function createBuildTemplate(payload: BuildTemplatePayload): Promise<BuildTemplate> {
  const res = await apiPost<BuildTemplate>(
    '/v1/settings/build-templates',
    payload,
  )
  return res.data
}

export async function updateBuildTemplate(
  id: string,
  payload: Partial<BuildTemplatePayload>,
): Promise<BuildTemplate> {
  const res = await apiPut<BuildTemplate>(
    `/v1/settings/build-templates/${id}`,
    payload,
  )
  return res.data
}

export async function deleteBuildTemplate(id: string): Promise<void> {
  await apiDelete<void>(`/v1/settings/build-templates/${id}`)
}

export async function previewBuildTemplate(
  id: string,
  params: Record<string, string>,
): Promise<BuildTemplatePreview> {
  const res = await apiPost<BuildTemplatePreview>(`/v1/settings/build-templates/${id}/preview`, { params })
  return res.data
}

export async function listBuildTemplateOptions(): Promise<BuildTemplateOption[]> {
  const res = await apiGet<BuildTemplateOption[]>('/v1/settings/build-template-options')
  return res.data
}

export async function listBuildTemplateVersions(id: string): Promise<BuildTemplateVersion[]> {
  const res = await apiGet<BuildTemplateVersion[]>(`/v1/settings/build-templates/${id}/versions`)
  return res.data
}

// ---- 全局部署主机池（系统设置 → 部署资源 → 部署主机）----

export interface DeployHostPayload {
  name: string
  host: string
  port?: number
  username: string
  auth_type: SSHAuthType
  password?: string
  private_key?: string
  known_hosts?: string
  tags?: string[]
  remarks?: string
}

export async function listDeployHosts(): Promise<DeployHost[]> {
  const res = await apiGet<DeployHost[]>('/v1/settings/deploy-hosts')
  return res.data
}

export async function createDeployHost(payload: DeployHostPayload): Promise<DeployHost> {
  const res = await apiPost<DeployHost>('/v1/settings/deploy-hosts', payload)
  return res.data
}

export async function updateDeployHost(id: string, payload: Partial<DeployHostPayload>): Promise<DeployHost> {
  const res = await apiPut<DeployHost>(`/v1/settings/deploy-hosts/${id}`, payload)
  return res.data
}

export async function deleteDeployHost(id: string): Promise<void> {
  await apiDelete<void>(`/v1/settings/deploy-hosts/${id}`)
}

export async function testDeployHost(id: string): Promise<DeployHostTestResult> {
  const res = await apiPost<DeployHostTestResult>(`/v1/settings/deploy-hosts/${id}/test`)
  return res.data
}

export async function listDeployHostOptions(envId?: string): Promise<DeployHostOption[]> {
  const res = await apiGet<DeployHostOption[]>(
    '/v1/settings/deploy-host-options',
    envId ? { params: { env_id: envId } } : undefined,
  )
  return res.data
}

// ---- DAG 流水线模板（系统设置 → 部署资源 → 流水线模板）----

export interface PipelineTemplatePayload {
  name: string
  scene?: PipelineTemplateScene
  target_env_type?: PipelineTemplateTargetEnvType
  description?: string
  nodes: PipelineTemplateNode[]
  is_active?: boolean
}

export async function listPipelineTemplates(): Promise<PipelineTemplate[]> {
  const res = await apiGet<PipelineTemplate[]>('/v1/settings/pipeline-templates')
  return res.data
}

export async function createPipelineTemplate(payload: PipelineTemplatePayload): Promise<PipelineTemplate> {
  const res = await apiPost<PipelineTemplate>('/v1/settings/pipeline-templates', payload)
  return res.data
}

export async function updatePipelineTemplate(
  id: string,
  payload: Partial<PipelineTemplatePayload>,
): Promise<PipelineTemplate> {
  const res = await apiPut<PipelineTemplate>(`/v1/settings/pipeline-templates/${id}`, payload)
  return res.data
}

export async function deletePipelineTemplate(id: string): Promise<void> {
  await apiDelete<void>(`/v1/settings/pipeline-templates/${id}`)
}

export async function clonePipelineTemplate(id: string, name?: string): Promise<PipelineTemplate> {
  const res = await apiPost<PipelineTemplate>(`/v1/settings/pipeline-templates/${id}/clone`, name ? { name } : {})
  return res.data
}

export async function listPipelineTemplateOptions(envType?: string): Promise<PipelineTemplate[]> {
  const res = await apiGet<PipelineTemplate[]>(
    '/v1/settings/pipeline-template-options',
    envType ? { params: { env_type: envType } } : undefined,
  )
  return res.data
}

export type PipelineTemplateBatchTargetStatus =
  | 'unconfigured'
  | 'upgradeable'
  | 'up_to_date'
  | 'other_template'
  | 'custom'

export interface PipelineTemplateBatchTargetItem {
  application_id: string
  application_name: string
  pipeline_id?: string
  status: PipelineTemplateBatchTargetStatus
  node_count: number
  current_template_id?: string
  current_template_name?: string
  current_template_version?: number
  recommended: boolean
}

export interface PipelineTemplateBatchTargetsResult {
  template_id: string
  template_name: string
  template_version: number
  env_id: string
  env_name: string
  env_type: string
  items: PipelineTemplateBatchTargetItem[]
}

export interface BatchApplyPipelineTemplatePayload {
  env_id: string
  application_ids: string[]
  overwrite_customized?: boolean
  preserve_app_config?: boolean
}

export interface BatchApplyPipelineTemplateSkipped {
  application_id: string
  application_name: string
  reason: string
}

export interface BatchApplyPipelineTemplateFailure {
  application_id: string
  application_name: string
  reason: string
}

export interface BatchApplyPipelineTemplateResult {
  applied: number
  created: number
  skipped: BatchApplyPipelineTemplateSkipped[]
  failures: BatchApplyPipelineTemplateFailure[]
}

export async function getPipelineTemplateBatchTargets(
  templateId: string,
  envId: string,
): Promise<PipelineTemplateBatchTargetsResult> {
  const res = await apiGet<PipelineTemplateBatchTargetsResult>(
    `/v1/settings/pipeline-templates/${templateId}/batch-targets`,
    { params: { env_id: envId } },
  )
  return res.data
}

export async function batchApplyPipelineTemplate(
  templateId: string,
  payload: BatchApplyPipelineTemplatePayload,
): Promise<BatchApplyPipelineTemplateResult> {
  const res = await apiPost<BatchApplyPipelineTemplateResult>(
    `/v1/settings/pipeline-templates/${templateId}/batch-apply`,
    payload,
    { timeout: 120_000 },
  )
  return res.data
}
