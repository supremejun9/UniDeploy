import { describe, expect, it } from 'vitest'
import { collectUpstreamVariables } from './upstreamVariables'
import type { StagedNode } from './stageModel'

function node(id: string, nodeType: StagedNode['nodeType']): StagedNode {
  return { id, nodeType, stageId: 's1', config: {}, timeoutSeconds: null }
}

describe('collectUpstreamVariables 上游可达变量收集', () => {
  it('仅收集当前节点祖先上游真实产出的变量，不包含下游未执行节点的产出', () => {
    const nodes: StagedNode[] = [
      node('clone-1', 'git_clone'),
      node('build-1', 'buildkit'),
      node('approval-1', 'approval'),
      node('deploy-1', 'argocd_deploy'),
      node('notify-1', 'notify'),
    ]
    const edges = [
      { source: 'clone-1', target: 'build-1' },
      { source: 'build-1', target: 'approval-1' },
      { source: 'approval-1', target: 'deploy-1' },
      { source: 'deploy-1', target: 'notify-1' },
    ]

    // build-1 只能看到 clone-1 的产出 + 全局变量，不能看到下游 deploy-1/approval-1 的产出
    const buildVars = collectUpstreamVariables('build-1', nodes, edges)
    expect(buildVars.filter((v) => v.group === 'upstream').map((v) => v.key)).toEqual([
      'GIT_COMMIT',
      'WORKSPACE_REF',
      'GIT_REPO_URL',
      'APP_NAME',
    ])
    expect(buildVars.map((v) => v.key)).not.toContain('DEPLOYMENT_ID')
    expect(buildVars.map((v) => v.key)).toContain('APP')

    // notify-1 在最下游，能看到全部上游产出
    const notifyVars = collectUpstreamVariables('notify-1', nodes, edges)
    expect(notifyVars.filter((v) => v.group === 'upstream').map((v) => v.key)).toEqual([
      'DEPLOYMENT_ID',
      'APPROVED_BY',
      'APPROVAL_COMMENT',
      'IMAGE_REF',
      'IMAGE_DIGEST',
      'GIT_COMMIT',
      'WORKSPACE_REF',
      'GIT_REPO_URL',
      'APP_NAME',
    ])
  })

  it('无上游的起始节点只返回触发参数与全局内置变量（含安全扫描动态开关）', () => {
    const vars = collectUpstreamVariables('clone-1', [node('clone-1', 'git_clone')], [])
    expect(vars.filter((v) => v.group === 'upstream')).toEqual([])
    expect(vars.map((v) => v.key)).toEqual([
      'APP',
      'TAG',
      'GIT_REF',
      'ENABLE_CODEQL_SCAN',
      'SKIP_SECURITY_SCAN',
    ])
  })

  it('DevSecOps 链路节点产出变量可被下游汇聚节点收集', () => {
    const nodes: StagedNode[] = [
      node('clone-1', 'git_clone'),
      node('javac-1', 'java_compile'),
      node('codeql-1', 'codeql_scan'),
      node('sonar-1', 'sonarqube_scan'),
    ]
    const edges = [
      { source: 'clone-1', target: 'javac-1' },
      { source: 'javac-1', target: 'codeql-1' },
      { source: 'codeql-1', target: 'sonar-1' },
    ]
    const sonarVars = collectUpstreamVariables('sonar-1', nodes, edges)
      .filter((v) => v.group === 'upstream')
      .map((v) => v.key)
    expect(sonarVars).toContain('COMPILED_WORKSPACE_REF')
    expect(sonarVars).toContain('CODEQL_DB_REF')
    expect(sonarVars).toContain('SARIF_ARTIFACT_KEY')
  })
})
