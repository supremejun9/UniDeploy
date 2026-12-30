import type { PipelineNodeType } from '../../../types/pipeline'
import type { StagedNode } from './stageModel'

export interface UpstreamVarItem {
  key: string
  label: string
  source: string
  group: 'upstream' | 'global'
}

const NODE_OUTPUT_CATALOG: Partial<Record<PipelineNodeType, Array<{ key: string; label: string }>>> = {
  git_clone: [
    { key: 'GIT_COMMIT', label: '源码 Commit 哈希' },
    { key: 'WORKSPACE_REF', label: '源码工作区压缩包地址' },
    { key: 'GIT_REPO_URL', label: '脱敏源码仓库地址' },
    { key: 'APP_NAME', label: '应用标准名称' },
  ],
  java_compile: [
    { key: 'COMPILED_WORKSPACE_REF', label: '编译后工作区压缩包（免二次编译）' },
    { key: 'CODEQL_DB_REF', label: 'CodeQL 编译数据库压缩包' },
    { key: 'JAR_PATH', label: '构建产物目录（如 target）' },
  ],
  buildkit: [
    { key: 'IMAGE_REF', label: '构建产物镜像完整地址' },
    { key: 'IMAGE_DIGEST', label: '构建镜像摘要 Digest' },
  ],
  murphysec_scan: [
    { key: 'MURPHYSEC_STATUS', label: '墨菲安全扫描状态' },
    { key: 'MURPHYSEC_REPORT_URL', label: '墨菲安全报告看板地址' },
  ],
  codeql_scan: [
    { key: 'SARIF_ARTIFACT_KEY', label: '持久化 SARIF 2.1.0 报告键' },
    { key: 'CODEQL_ISSUE_COUNT', label: 'CodeQL 检出漏洞总数' },
    { key: 'MONKEYCODE_TASK_ID', label: 'MonkeyCode AI 审计任务 ID' },
    { key: 'MONKEYCODE_REPORT_URL', label: 'MonkeyCode AI 审计报告链接' },
  ],
  sonarqube_scan: [
    { key: 'SONAR_PROJECT_KEY', label: 'SonarQube 项目唯一标识' },
    { key: 'SONAR_DASHBOARD_URL', label: 'SonarQube 质量看板链接' },
    { key: 'SONAR_QUALITY_GATE', label: 'SonarQube 质量门禁结果' },
  ],
  approval: [
    { key: 'APPROVED_BY', label: '审批通过人' },
    { key: 'APPROVAL_COMMENT', label: '审批意见' },
  ],
  argocd_deploy: [
    { key: 'DEPLOYMENT_ID', label: '本次部署记录 ID' },
  ],
}

const GLOBAL_VARS: UpstreamVarItem[] = [
  { key: 'APP', label: '应用名称', source: '系统内置', group: 'global' },
  { key: 'TAG', label: '触发镜像版本号', source: '触发参数', group: 'global' },
  { key: 'GIT_REF', label: '触发分支 / Tag', source: '触发参数', group: 'global' },
  { key: 'ENABLE_CODEQL_SCAN', label: '是否开启 CodeQL 扫描', source: '安全参数', group: 'global' },
  { key: 'SKIP_SECURITY_SCAN', label: '紧急跳过全部安全扫描', source: '安全参数', group: 'global' },
]

/**
 * 沿 depends_on（edgePairs）逆向 BFS 收集当前节点的全部祖先上游节点，
 * 仅返回运行时真实可达的变量清单，供属性表单「点选插入变量」。
 */
export function collectUpstreamVariables(
  nodeId: string,
  nodes: StagedNode[],
  edgePairs: Array<{ source: string; target: string }>,
): UpstreamVarItem[] {
  const byId = new Map(nodes.map((n) => [n.id, n]))
  const parentsOf = new Map<string, string[]>()
  for (const edge of edgePairs) {
    const list = parentsOf.get(edge.target) ?? []
    if (!list.includes(edge.source)) list.push(edge.source)
    parentsOf.set(edge.target, list)
  }

  const visited = new Set<string>()
  const queue = [...(parentsOf.get(nodeId) ?? [])]
  const upstreamVars: UpstreamVarItem[] = []
  const seenKeys = new Set<string>()

  while (queue.length > 0) {
    const curr = queue.shift()!
    if (visited.has(curr) || curr === nodeId) continue
    visited.add(curr)
    const node = byId.get(curr)
    if (node) {
      for (const output of NODE_OUTPUT_CATALOG[node.nodeType] ?? []) {
        if (!seenKeys.has(output.key)) {
          seenKeys.add(output.key)
          upstreamVars.push({
            key: output.key,
            label: output.label,
            source: `来自 ${node.id}`,
            group: 'upstream',
          })
        }
      }
    }
    for (const parent of parentsOf.get(curr) ?? []) {
      if (!visited.has(parent)) queue.push(parent)
    }
  }

  const globals = GLOBAL_VARS.filter((v) => !seenKeys.has(v.key))
  return [...upstreamVars, ...globals]
}
