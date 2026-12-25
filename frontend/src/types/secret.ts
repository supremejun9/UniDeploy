export interface ConfigFileItem {
  name: string
  content: string
  config_map_name?: string
  mount_path?: string
  as_env_from?: boolean
}

export interface UpsertConfigFilePayload {
  environment_id: string
  name: string
  content: string
  mount_path?: string
  as_env_from?: boolean
  base_commit_sha?: string
  description?: string
}

export interface DeleteConfigFilePayload {
  environment_id: string
  name: string
  base_commit_sha?: string
  description?: string
}

export interface ApplicationSecretItem {
  id: string
  application_id: string
  environment_id: string
  secret_name: string
  description: string
  keys: string[]
  attach_env_from: boolean
  last_synced_at?: string | null
  last_sync_error?: string
  created_by: string
  updated_by: string
  created_at: string
  updated_at: string
}

export interface UpsertApplicationSecretPayload {
  environment_id: string
  secret_name: string
  description?: string
  data: Record<string, string>
  attach_env_from?: boolean
  sync_now?: boolean
}
