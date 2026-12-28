import { apiDelete, apiGet, apiPost, apiPut } from './client'
import type { DeploymentRecord } from '../types/deployment'
import type {
  ApplicationSecretItem,
  ConfigFileItem,
  DeleteConfigFilePayload,
  UpsertApplicationSecretPayload,
  UpsertConfigFilePayload,
} from '../types/secret'

export interface ConfigFileListResult {
  items: ConfigFileItem[]
  commit_sha: string
}

export interface ConfigFileMutationResult {
  committed?: boolean
  approval_required?: boolean
  deployment?: DeploymentRecord
  rendered_diff?: string
  commit_sha?: string
}

export async function listConfigFiles(
  applicationId: string,
  environmentId: string,
): Promise<ConfigFileListResult> {
  const res = await apiGet<ConfigFileListResult>(
    `/v1/applications/${applicationId}/config-files`,
    { params: { environment_id: environmentId } },
  )
  return res.data
}

export async function upsertConfigFile(
  applicationId: string,
  payload: UpsertConfigFilePayload,
): Promise<ConfigFileMutationResult> {
  const res = await apiPut<ConfigFileMutationResult>(
    `/v1/applications/${applicationId}/config-files`,
    payload,
  )
  return res.data
}

export async function deleteConfigFile(
  applicationId: string,
  payload: DeleteConfigFilePayload,
): Promise<ConfigFileMutationResult> {
  const res = await apiDelete<ConfigFileMutationResult>(
    `/v1/applications/${applicationId}/config-files/${encodeURIComponent(payload.name)}`,
    {
      params: {
        environment_id: payload.environment_id,
        ...(payload.base_commit_sha ? { base_commit_sha: payload.base_commit_sha } : {}),
        ...(payload.description ? { description: payload.description } : {}),
      },
    },
  )
  return res.data
}

export interface ApplicationSecretListResult {
  items: ApplicationSecretItem[]
}

export async function listApplicationSecrets(
  applicationId: string,
  environmentId: string,
): Promise<ApplicationSecretListResult> {
  const res = await apiGet<ApplicationSecretListResult>(
    `/v1/applications/${applicationId}/secrets`,
    { params: { environment_id: environmentId } },
  )
  return res.data
}

export async function createApplicationSecret(
  applicationId: string,
  payload: UpsertApplicationSecretPayload,
): Promise<ApplicationSecretItem> {
  const res = await apiPost<ApplicationSecretItem>(
    `/v1/applications/${applicationId}/secrets`,
    payload,
  )
  return res.data
}

export async function updateApplicationSecret(
  applicationId: string,
  secretId: string,
  payload: Partial<UpsertApplicationSecretPayload>,
): Promise<ApplicationSecretItem> {
  const res = await apiPut<ApplicationSecretItem>(
    `/v1/applications/${applicationId}/secrets/${secretId}`,
    payload,
  )
  return res.data
}

export async function deleteApplicationSecret(
  applicationId: string,
  secretId: string,
): Promise<{ deleted: boolean }> {
  const res = await apiDelete<{ deleted: boolean }>(
    `/v1/applications/${applicationId}/secrets/${secretId}`,
  )
  return res.data
}

export async function syncApplicationSecret(
  applicationId: string,
  secretId: string,
): Promise<ApplicationSecretItem> {
  const res = await apiPost<ApplicationSecretItem>(
    `/v1/applications/${applicationId}/secrets/${secretId}/sync`,
  )
  return res.data
}

export interface TriggerCronJobResult {
  job_name: string
  namespace: string
  cronjob_name: string
  created_at: string
}

export async function triggerCronJob(
  applicationId: string,
  environmentId: string,
): Promise<TriggerCronJobResult> {
  const res = await apiPost<TriggerCronJobResult>(
    `/v1/applications/${applicationId}/cronjobs/trigger`,
    { environment_id: environmentId },
  )
  return res.data
}
