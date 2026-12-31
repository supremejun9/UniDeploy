import { beforeEach, describe, expect, it } from 'vitest'
import type { PipelineNodeDef } from '../../types/pipeline'
import {
  buildScanPrefsStorageKey,
  clampScanPrefsByPolicy,
  clearPipelineScanPrefs,
  defaultPipelineScanPrefs,
  loadPipelineScanPrefs,
  savePipelineScanPrefs,
} from './scanPrefsStorage'

function makeNode(nodeType: PipelineNodeDef['node_type'], config: Record<string, unknown> = {}): PipelineNodeDef {
  return {
    id: `${nodeType}-id`,
    pipeline_id: 'pipe-1',
    node_name: `${nodeType}-1`,
    node_type: nodeType,
    config,
    depends_on: [],
    position_x: 0,
    position_y: 0,
    created_at: '2026-12-31T00:00:00Z',
    updated_at: '2026-12-31T00:00:00Z',
  }
}

describe('scanPrefsStorage 按应用/环境/流水线严格隔离记忆扫描选择', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('应用 A 关闭墨菲安全后，再次打开应用 A 记住关闭，但应用 B 与应用 A 的其他环境完全不受影响', () => {
    const scopeAppAUat = {
      userId: 'u-1',
      applicationId: 'app-a',
      environmentId: 'env-uat',
      pipelineId: 'pipe-a-uat',
    }
    const scopeAppAProd = {
      userId: 'u-1',
      applicationId: 'app-a',
      environmentId: 'env-prod',
      pipelineId: 'pipe-a-prod',
    }
    const scopeAppBUat = {
      userId: 'u-1',
      applicationId: 'app-b',
      environmentId: 'env-uat',
      pipelineId: 'pipe-b-uat',
    }

    savePipelineScanPrefs(scopeAppAUat, {
      run_component_scan: false,
      enable_codeql_scan: 'false',
      run_sonarqube_scan: true,
    })

    // 同一应用同环境精准恢复
    expect(loadPipelineScanPrefs(scopeAppAUat)).toEqual({
      run_component_scan: false,
      enable_codeql_scan: 'false',
      run_sonarqube_scan: true,
    })
    // 应用 A 的生产环境不受 UAT 影响
    expect(loadPipelineScanPrefs(scopeAppAProd)).toBeNull()
    // 应用 B 的 UAT 环境不受应用 A 影响
    expect(loadPipelineScanPrefs(scopeAppBUat)).toBeNull()
    // 不同用户互不干扰
    expect(
      loadPipelineScanPrefs({ ...scopeAppAUat, userId: 'u-2' }),
    ).toBeNull()
    expect(buildScanPrefsStorageKey(scopeAppAUat)).not.toBe(buildScanPrefsStorageKey(scopeAppBUat))
  })

  it('清除应用 A 的偏好不会影响应用 B 已保存的选择', () => {
    const scopeA = { userId: 'u-1', applicationId: 'app-a', environmentId: 'env-1', pipelineId: 'pipe-a' }
    const scopeB = { userId: 'u-1', applicationId: 'app-b', environmentId: 'env-1', pipelineId: 'pipe-b' }

    savePipelineScanPrefs(scopeA, { run_component_scan: false, enable_codeql_scan: 'auto', run_sonarqube_scan: true })
    savePipelineScanPrefs(scopeB, { run_component_scan: true, enable_codeql_scan: 'true', run_sonarqube_scan: false })

    clearPipelineScanPrefs(scopeA)

    expect(loadPipelineScanPrefs(scopeA)).toBeNull()
    expect(loadPipelineScanPrefs(scopeB)).toEqual({
      run_component_scan: true,
      enable_codeql_scan: 'true',
      run_sonarqube_scan: false,
    })
  })

  it('节点升级为 enforcing 后，非运维/管理员用户的缓存关闭项会被自动收敛回开启', () => {
    const nodes: PipelineNodeDef[] = [
      makeNode('murphysec_scan', { policy: 'enforcing' }),
      makeNode('codeql_scan', { policy: 'enforcing' }),
      makeNode('sonarqube_scan', { policy: 'advisory' }),
    ]
    const saved = {
      run_component_scan: false,
      enable_codeql_scan: 'false' as const,
      run_sonarqube_scan: false,
    }

    // 普通研发：enforcing 节点自动收敛，advisory 节点保留上次选择
    expect(clampScanPrefsByPolicy(saved, nodes, false)).toEqual({
      run_component_scan: true,
      enable_codeql_scan: 'auto',
      run_sonarqube_scan: false,
    })

    // 运维/管理员：保留上次选择
    expect(clampScanPrefsByPolicy(saved, nodes, true)).toEqual(saved)
  })

  it('未保存偏好时按节点 default_enabled 计算默认值', () => {
    const nodes: PipelineNodeDef[] = [
      makeNode('murphysec_scan', { default_enabled: false }),
      makeNode('sonarqube_scan', { default_enabled: true }),
    ]
    expect(defaultPipelineScanPrefs(nodes)).toEqual({
      run_component_scan: false,
      enable_codeql_scan: 'auto',
      run_sonarqube_scan: true,
    })
  })
})
