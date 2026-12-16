import { client } from './client'
import type { ApiEnvelope } from '../types/api'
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
} from '../types/setting'
import type { Role } from '../types/role'

// ---- 通知配置 ----

export async function getNotificationSettings(): Promise<NotificationSettings> {
  const res = await client.get<
    ApiEnvelope<NotificationSettings>,
    ApiEnvelope<NotificationSettings>
  >('/v1/settings/notifications')
  return res.data
}

export async function updateNotificationSettings(
  payload: NotificationSettings,
): Promise<NotificationSettings> {
  const res = await client.put<
    ApiEnvelope<NotificationSettings>,
    ApiEnvelope<NotificationSettings>
  >('/v1/settings/notifications', payload)
  return res.data
}

// ---- LDAP 配置 ----

export async function getLDAPConfig(): Promise<LDAPConfig> {
  const res = await client.get<ApiEnvelope<LDAPConfig>, ApiEnvelope<LDAPConfig>>(
    '/v1/settings/ldap',
  )
  return res.data
}

export async function updateLDAPConfig(payload: LDAPConfig): Promise<LDAPConfig> {
  const res = await client.put<ApiEnvelope<LDAPConfig>, ApiEnvelope<LDAPConfig>>(
    '/v1/settings/ldap',
    payload,
  )
  return res.data
}

export async function testLDAPConnection(): Promise<{ ok: boolean; message: string }> {
  const res = await client.post<
    ApiEnvelope<{ ok: boolean; message: string }>,
    ApiEnvelope<{ ok: boolean; message: string }>
  >('/v1/settings/ldap/test')
  return res.data
}

export async function syncLDAPUsers(): Promise<LDAPSyncResult> {
  const res = await client.post<ApiEnvelope<LDAPSyncResult>, ApiEnvelope<LDAPSyncResult>>(
    '/v1/settings/ldap/sync',
  )
  return res.data
}

export async function listLDAPUsers(): Promise<LDAPUser[]> {
  const res = await client.get<ApiEnvelope<LDAPUser[]>, ApiEnvelope<LDAPUser[]>>(
    '/v1/settings/ldap/users',
  )
  return res.data
}

// ---- Jenkins 全局配置 ----

export async function getJenkinsConfig(): Promise<JenkinsConfig> {
  const res = await client.get<ApiEnvelope<JenkinsConfig>, ApiEnvelope<JenkinsConfig>>(
    '/v1/settings/jenkins',
  )
  return res.data
}

export async function updateJenkinsConfig(payload: JenkinsConfig): Promise<JenkinsConfig> {
  const res = await client.put<ApiEnvelope<JenkinsConfig>, ApiEnvelope<JenkinsConfig>>(
    '/v1/settings/jenkins',
    payload,
  )
  return res.data
}

export async function testJenkinsConnection(
  payload: Partial<JenkinsConfig> = {},
): Promise<{ ok: boolean; message: string }> {
  const res = await client.post<
    ApiEnvelope<{ ok: boolean; message: string }>,
    ApiEnvelope<{ ok: boolean; message: string }>
  >('/v1/settings/jenkins/test', payload)
  return res.data
}

// ---- 平台运行参数 ----

export async function getPlatformSettings(): Promise<PlatformSettingsView> {
  const res = await client.get<
    ApiEnvelope<PlatformSettingsView>,
    ApiEnvelope<PlatformSettingsView>
  >('/v1/settings/platform')
  return res.data
}

export async function updatePlatformSettings(
  payload: PlatformSettings,
): Promise<PlatformSettingsView> {
  const res = await client.put<
    ApiEnvelope<PlatformSettingsView>,
    ApiEnvelope<PlatformSettingsView>
  >('/v1/settings/platform', payload)
  return res.data
}

// ---- 镜像仓库凭证 ----

export async function listCredentials(): Promise<RegistryCredential[]> {
  const res = await client.get<
    ApiEnvelope<RegistryCredential[]>,
    ApiEnvelope<RegistryCredential[]>
  >('/v1/credentials')
  return res.data
}

export interface CredentialPayload {
  name: string
  type: string
  username: string
  /** 编辑时留空表示沿用已保存密钥 */
  secret?: string
  registry_url?: string
  region?: string
  project_id?: string
}

export async function createCredential(payload: CredentialPayload): Promise<RegistryCredential> {
  const res = await client.post<
    ApiEnvelope<RegistryCredential>,
    ApiEnvelope<RegistryCredential>
  >('/v1/credentials', payload)
  return res.data
}

export async function updateCredential(
  id: string,
  payload: Partial<CredentialPayload>,
): Promise<RegistryCredential> {
  const res = await client.put<
    ApiEnvelope<RegistryCredential>,
    ApiEnvelope<RegistryCredential>
  >(`/v1/credentials/${id}`, payload)
  return res.data
}

export async function deleteCredential(id: string): Promise<void> {
  await client.delete(`/v1/credentials/${id}`)
}

export async function testCredential(id: string): Promise<{ ok: boolean; message: string }> {
  const res = await client.post<
    ApiEnvelope<{ ok: boolean; message: string }>,
    ApiEnvelope<{ ok: boolean; message: string }>
  >(`/v1/credentials/${id}/test`)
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
  const res = await client.get<
    ApiEnvelope<CredentialOption[]>,
    ApiEnvelope<CredentialOption[]>
  >('/v1/registry/credential-options')
  return res.data
}

// 凭证对应仓库的项目/组织列表（Harbor 项目、华为云 SWR 组织）
export async function listCredentialProjects(credentialId: string): Promise<string[]> {
  const res = await client.get<ApiEnvelope<string[]>, ApiEnvelope<string[]>>(
    `/v1/registry/credentials/${credentialId}/projects`,
  )
  return res.data
}

// ---- GitLab 仓库接入配置 ----

export async function listGitLabRepos(): Promise<GitLabRepo[]> {
  const res = await client.get<ApiEnvelope<GitLabRepo[]>, ApiEnvelope<GitLabRepo[]>>(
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
}

export async function createGitLabRepo(payload: GitLabRepoPayload): Promise<GitLabRepo> {
  const res = await client.post<ApiEnvelope<GitLabRepo>, ApiEnvelope<GitLabRepo>>(
    '/v1/settings/gitlab/repos',
    payload,
  )
  return res.data
}

export async function updateGitLabRepo(
  id: string,
  payload: Partial<GitLabRepoPayload>,
): Promise<GitLabRepo> {
  const res = await client.put<ApiEnvelope<GitLabRepo>, ApiEnvelope<GitLabRepo>>(
    `/v1/settings/gitlab/repos/${id}`,
    payload,
  )
  return res.data
}

export async function deleteGitLabRepo(id: string): Promise<void> {
  await client.delete(`/v1/settings/gitlab/repos/${id}`)
}

export async function testGitLabRepo(id: string): Promise<{ ok: boolean; message: string }> {
  const res = await client.post<
    ApiEnvelope<{ ok: boolean; message: string }>,
    ApiEnvelope<{ ok: boolean; message: string }>
  >(`/v1/settings/gitlab/repos/${id}/test`)
  return res.data
}

// ---- 角色管理 ----

export async function listRoles(): Promise<Role[]> {
  const res = await client.get<ApiEnvelope<Role[]>, ApiEnvelope<Role[]>>('/v1/roles')
  return res.data
}

export async function createRole(payload: {
  name: string
  description: string
  permissions: string[]
}): Promise<Role> {
  const res = await client.post<ApiEnvelope<Role>, ApiEnvelope<Role>>('/v1/roles', payload)
  return res.data
}

export async function updateRole(
  id: string,
  payload: { name: string; description: string; permissions: string[] },
): Promise<Role> {
  const res = await client.put<ApiEnvelope<Role>, ApiEnvelope<Role>>(
    `/v1/roles/${id}`,
    payload,
  )
  return res.data
}

export async function deleteRole(id: string): Promise<void> {
  await client.delete(`/v1/roles/${id}`)
}

// ---- Native 构建凭证（Maven settings.xml / NPM .npmrc / Git 私仓令牌）----

export async function listBuildCredentials(): Promise<BuildCredential[]> {
  const res = await client.get<
    ApiEnvelope<BuildCredential[]>,
    ApiEnvelope<BuildCredential[]>
  >('/v1/settings/build-credentials')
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
}

export async function createBuildCredential(payload: BuildCredentialPayload): Promise<BuildCredential> {
  const res = await client.post<
    ApiEnvelope<BuildCredential>,
    ApiEnvelope<BuildCredential>
  >('/v1/settings/build-credentials', payload)
  return res.data
}

export async function updateBuildCredential(
  id: string,
  payload: Partial<BuildCredentialPayload>,
): Promise<BuildCredential> {
  const res = await client.put<
    ApiEnvelope<BuildCredential>,
    ApiEnvelope<BuildCredential>
  >(`/v1/settings/build-credentials/${id}`, payload)
  return res.data
}

export async function deleteBuildCredential(id: string): Promise<void> {
  await client.delete(`/v1/settings/build-credentials/${id}`)
}

export async function listBuildCredentialOptions(): Promise<BuildCredentialOption[]> {
  const res = await client.get<
    ApiEnvelope<BuildCredentialOption[]>,
    ApiEnvelope<BuildCredentialOption[]>
  >('/v1/settings/build-credential-options')
  return res.data
}

// ---- Native 基础镜像库（系统设置集中维护，流水线下拉选择）----

export async function listBaseImages(): Promise<BaseImage[]> {
  const res = await client.get<ApiEnvelope<BaseImage[]>, ApiEnvelope<BaseImage[]>>(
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
  const res = await client.post<ApiEnvelope<BaseImage>, ApiEnvelope<BaseImage>>(
    '/v1/settings/base-images',
    payload,
  )
  return res.data
}

export async function updateBaseImage(
  id: string,
  payload: Partial<BaseImagePayload>,
): Promise<BaseImage> {
  const res = await client.put<ApiEnvelope<BaseImage>, ApiEnvelope<BaseImage>>(
    `/v1/settings/base-images/${id}`,
    payload,
  )
  return res.data
}

export async function deleteBaseImage(id: string): Promise<void> {
  await client.delete(`/v1/settings/base-images/${id}`)
}

export async function listBaseImageOptions(): Promise<BaseImageOption[]> {
  const res = await client.get<ApiEnvelope<BaseImageOption[]>, ApiEnvelope<BaseImageOption[]>>(
    '/v1/settings/base-image-options',
  )
  return res.data
}

// ---- 平台托管 Dockerfile 模板（系统设置集中维护，应用三选一引用）----

export async function listBuildTemplates(): Promise<BuildTemplate[]> {
  const res = await client.get<ApiEnvelope<BuildTemplate[]>, ApiEnvelope<BuildTemplate[]>>(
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
  const res = await client.post<ApiEnvelope<BuildTemplate>, ApiEnvelope<BuildTemplate>>(
    '/v1/settings/build-templates',
    payload,
  )
  return res.data
}

export async function updateBuildTemplate(
  id: string,
  payload: Partial<BuildTemplatePayload>,
): Promise<BuildTemplate> {
  const res = await client.put<ApiEnvelope<BuildTemplate>, ApiEnvelope<BuildTemplate>>(
    `/v1/settings/build-templates/${id}`,
    payload,
  )
  return res.data
}

export async function deleteBuildTemplate(id: string): Promise<void> {
  await client.delete(`/v1/settings/build-templates/${id}`)
}

export async function previewBuildTemplate(
  id: string,
  params: Record<string, string>,
): Promise<BuildTemplatePreview> {
  const res = await client.post<
    ApiEnvelope<BuildTemplatePreview>,
    ApiEnvelope<BuildTemplatePreview>
  >(`/v1/settings/build-templates/${id}/preview`, { params })
  return res.data
}

export async function listBuildTemplateOptions(): Promise<BuildTemplateOption[]> {
  const res = await client.get<
    ApiEnvelope<BuildTemplateOption[]>,
    ApiEnvelope<BuildTemplateOption[]>
  >('/v1/settings/build-template-options')
  return res.data
}

export async function listBuildTemplateVersions(id: string): Promise<BuildTemplateVersion[]> {
  const res = await client.get<
    ApiEnvelope<BuildTemplateVersion[]>,
    ApiEnvelope<BuildTemplateVersion[]>
  >(`/v1/settings/build-templates/${id}/versions`)
  return res.data
}
