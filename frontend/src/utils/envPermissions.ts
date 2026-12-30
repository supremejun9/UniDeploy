import type { ActionPermission, ApplicationEnvPermissions } from '../types/application'

export type EnvPermissionActionKey =
  | 'deploy'
  | 'rollback'
  | 'edit_config'
  | 'edit_secrets'
  | 'restart'
  | 'scale'
  | 'unbind'
  | 'recreate_pod'
  | 'pod_logs'
  | 'pod_exec'

export interface ResolvedActionPermission {
  allowed: boolean
  reason: string
}

const FLAT_FIELD_MAP: Record<
  EnvPermissionActionKey,
  {
    allowedKey: keyof ApplicationEnvPermissions
    reasonKey: keyof ApplicationEnvPermissions
  }
> = {
  deploy: { allowedKey: 'can_deploy', reasonKey: 'deploy_reason' },
  rollback: { allowedKey: 'can_rollback', reasonKey: 'rollback_reason' },
  edit_config: { allowedKey: 'can_edit_config', reasonKey: 'edit_config_reason' },
  edit_secrets: { allowedKey: 'can_edit_secrets', reasonKey: 'edit_secrets_reason' },
  restart: { allowedKey: 'can_restart', reasonKey: 'restart_reason' },
  scale: { allowedKey: 'can_scale', reasonKey: 'scale_reason' },
  unbind: { allowedKey: 'can_unbind', reasonKey: 'unbind_reason' },
  recreate_pod: { allowedKey: 'can_delete_pod', reasonKey: 'delete_pod_reason' },
  pod_logs: { allowedKey: 'can_pod_logs', reasonKey: 'pod_logs_reason' },
  pod_exec: { allowedKey: 'can_pod_exec', reasonKey: 'pod_exec_reason' },
}

/**
 * 统一解析后端 /v1/applications/:id/permissions?environment_id=... 返回的环境级动作权限：
 * - 优先解析后端扁平字段（can_deploy / deploy_reason、can_delete_pod / delete_pod_reason 等）；
 * - 兼容历史嵌套字段（perms.deploy）与 actions 映射（perms.actions.deploy）；
 * - 若后端尚未返回该动作字段或接口未返回，回退前端本地基础权限判定。
 */
export function resolveEnvActionPermission(
  perms: ApplicationEnvPermissions | undefined,
  action: EnvPermissionActionKey,
  fallbackAllowed: boolean,
  fallbackReason: string,
): ResolvedActionPermission {
  if (perms) {
    const flatMeta = FLAT_FIELD_MAP[action]
    const flatAllowed = perms[flatMeta.allowedKey]
    if (typeof flatAllowed === 'boolean') {
      const flatReason = perms[flatMeta.reasonKey]
      return {
        allowed: flatAllowed,
        reason: (typeof flatReason === 'string' && flatReason) || fallbackReason,
      }
    }
    if (action === 'edit_secrets' && typeof perms.can_edit_config === 'boolean') {
      return {
        allowed: perms.can_edit_config,
        reason: perms.edit_config_reason || fallbackReason,
      }
    }
  }
  const fromMap = perms?.actions?.[action]
  const fromTop = perms?.[action] as ActionPermission | undefined
  const entry = fromTop ?? fromMap
  if (entry && typeof entry.allowed === 'boolean') {
    return {
      allowed: entry.allowed,
      reason: entry.reason || fallbackReason,
    }
  }
  return {
    allowed: fallbackAllowed,
    reason: fallbackReason,
  }
}
