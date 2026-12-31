import type { PipelineNodeDef } from '../../types/pipeline'

export type CodeQLMode = 'auto' | 'true' | 'false'

export interface PipelineScanPrefs {
  run_component_scan: boolean
  enable_codeql_scan: CodeQLMode
  run_sonarqube_scan: boolean
}

export interface ScanPrefScope {
  userId?: string | null
  applicationId: string
  environmentId?: string | null
  pipelineId: string
}

const STORAGE_PREFIX = 'unideploy:trigger-scan-prefs:v1:'

export function buildScanPrefsStorageKey(scope: ScanPrefScope): string {
  const uid = (scope.userId ?? '').trim() || 'anon'
  const appId = scope.applicationId.trim()
  const envId = (scope.environmentId ?? '').trim() || 'default'
  const pipeId = scope.pipelineId.trim()
  return `${STORAGE_PREFIX}${uid}:${appId}:${envId}:${pipeId}`
}

export function loadPipelineScanPrefs(scope: ScanPrefScope): PipelineScanPrefs | null {
  if (!scope.applicationId || !scope.pipelineId) return null
  try {
    const raw = window.localStorage.getItem(buildScanPrefsStorageKey(scope))
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<PipelineScanPrefs> | null
    if (!parsed || typeof parsed !== 'object') return null
    const codeql: CodeQLMode =
      parsed.enable_codeql_scan === 'true' || parsed.enable_codeql_scan === 'false'
        ? parsed.enable_codeql_scan
        : 'auto'
    return {
      run_component_scan: typeof parsed.run_component_scan === 'boolean' ? parsed.run_component_scan : true,
      enable_codeql_scan: codeql,
      run_sonarqube_scan: typeof parsed.run_sonarqube_scan === 'boolean' ? parsed.run_sonarqube_scan : true,
    }
  } catch {
    return null
  }
}

export function savePipelineScanPrefs(scope: ScanPrefScope, prefs: PipelineScanPrefs): void {
  if (!scope.applicationId || !scope.pipelineId) return
  try {
    const payload: PipelineScanPrefs = {
      run_component_scan: Boolean(prefs.run_component_scan),
      enable_codeql_scan:
        prefs.enable_codeql_scan === 'true' || prefs.enable_codeql_scan === 'false'
          ? prefs.enable_codeql_scan
          : 'auto',
      run_sonarqube_scan: Boolean(prefs.run_sonarqube_scan),
    }
    window.localStorage.setItem(buildScanPrefsStorageKey(scope), JSON.stringify(payload))
  } catch {
    // 忽略无痕模式或存储配额异常，不影响正常触发构建
  }
}

export function clearPipelineScanPrefs(scope: ScanPrefScope): void {
  if (!scope.applicationId || !scope.pipelineId) return
  try {
    window.localStorage.removeItem(buildScanPrefsStorageKey(scope))
  } catch {
    // ignore
  }
}

function isEnforcingNode(n: PipelineNodeDef): boolean {
  return typeof n.config?.policy === 'string' && n.config.policy.trim().toLowerCase() === 'enforcing'
}

function nodeDefaultEnabled(nodes: PipelineNodeDef[] | undefined, nodeType: string): boolean {
  const matched = nodes?.filter((n) => n.node_type === nodeType) ?? []
  if (matched.length === 0) return true
  return matched.some((n) => {
    const raw = n.config?.default_enabled
    if (typeof raw === 'boolean') return raw
    if (typeof raw === 'string') return raw.trim().toLowerCase() !== 'false'
    return true
  })
}

export function defaultPipelineScanPrefs(dagNodes?: PipelineNodeDef[]): PipelineScanPrefs {
  return {
    run_component_scan: nodeDefaultEnabled(dagNodes, 'murphysec_scan'),
    enable_codeql_scan: 'auto',
    run_sonarqube_scan: nodeDefaultEnabled(dagNodes, 'sonarqube_scan'),
  }
}

/**
 * 校验并按 enforcing 门禁权限收敛上次保存的扫描偏好：
 * 若管理员后续将某扫描节点升级为 enforcing 且当前用户无豁免权限，则自动恢复为开启，防止缓存导致提交失败。
 */
export function clampScanPrefsByPolicy(
  prefs: PipelineScanPrefs,
  dagNodes: PipelineNodeDef[] | undefined,
  canBypassEnforcing: boolean,
): PipelineScanPrefs {
  if (canBypassEnforcing || !dagNodes || dagNodes.length === 0) {
    return prefs
  }
  const enforcingMurphy = dagNodes.some((n) => n.node_type === 'murphysec_scan' && isEnforcingNode(n))
  const enforcingCodeQL = dagNodes.some((n) => n.node_type === 'codeql_scan' && isEnforcingNode(n))
  const enforcingSonar = dagNodes.some((n) => n.node_type === 'sonarqube_scan' && isEnforcingNode(n))
  return {
    run_component_scan: enforcingMurphy ? true : prefs.run_component_scan,
    enable_codeql_scan: enforcingCodeQL && prefs.enable_codeql_scan === 'false' ? 'auto' : prefs.enable_codeql_scan,
    run_sonarqube_scan: enforcingSonar ? true : prefs.run_sonarqube_scan,
  }
}
