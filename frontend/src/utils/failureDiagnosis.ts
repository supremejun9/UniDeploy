import type { PodEvent } from '../api/deployments'

export type DiagnosisActionKind =
  | 'pod_logs'
  | 'app_deploy_config'
  | 'app_build_config'
  | 'settings_hosts'
  | 'none'

export interface FailureDiagnosis {
  id: string
  title: string
  summary: string
  suggestion: string
  actionLabel?: string
  actionKind: DiagnosisActionKind
}

interface PodLike {
  name: string
  status?: string
  state?: string
  stateReason?: string
  restarts?: number
}

/**
 * 基于部署错误信息、K8s Warning 事件与 Pod 容器状态识别常见失败根因，
 * 把底层报错翻译成研发一眼能懂的白话诊断与下一步排查动作。
 */
export function diagnoseDeploymentFailure(params: {
  errorMessage?: string
  events?: PodEvent[]
  pods?: PodLike[]
}): FailureDiagnosis | null {
  const parts: string[] = []
  if (params.errorMessage) parts.push(params.errorMessage)
  for (const e of params.events ?? []) {
    if (e.type === 'Warning' || e.reason) {
      parts.push(`${e.reason ?? ''} ${e.message ?? ''}`)
    }
  }
  for (const p of params.pods ?? []) {
    parts.push(`${p.status ?? ''} ${p.state ?? ''} ${p.stateReason ?? ''}`)
  }
  const haystack = parts.join('\n').toLowerCase()
  if (!haystack.trim()) return null

  if (
    haystack.includes('imagepullbackoff') ||
    haystack.includes('errimagepull') ||
    haystack.includes('failed to pull image') ||
    haystack.includes('pull access denied') ||
    haystack.includes('manifest unknown')
  ) {
    return {
      id: 'image_pull',
      title: '镜像拉取失败',
      summary: '目标集群无法拉取指定镜像，通常是镜像 Tag 不存在、拼写有误或私有仓库凭证失效。',
      suggestion: '请确认镜像已成功推送到仓库，并检查「应用设置 → 构建配置」中关联的镜像凭证是否有效。',
      actionLabel: '检查构建与镜像配置',
      actionKind: 'app_build_config',
    }
  }

  if (haystack.includes('oomkilled') || haystack.includes('exit code 137') || haystack.includes('out of memory')) {
    return {
      id: 'oom_killed',
      title: '容器内存不足（OOMKilled）',
      summary: '应用运行时内存超过当前配置的内存上限，已被系统强制终止。',
      suggestion: '建议适当调大内存限制（如 Java 应用同步调小 -Xmx 留出堆外空间），保存后重新发布。',
      actionLabel: '去调大内存上限',
      actionKind: 'app_deploy_config',
    }
  }

  if (haystack.includes('crashloopbackoff') || haystack.includes('back-off restarting failed container')) {
    return {
      id: 'crash_loop',
      title: '应用启动后反复崩溃（CrashLoopBackOff）',
      summary: '容器镜像已拉取成功，但进程启动后立刻退出，常见原因为缺少环境变量、端口冲突或依赖连不通。',
      suggestion: '请直接切换到下方「Pod 日志」查看报错堆栈，重点关注启动日志最后 50 行。',
      actionLabel: '查看 Pod 日志',
      actionKind: 'pod_logs',
    }
  }

  if (
    haystack.includes('insufficient cpu') ||
    haystack.includes('insufficient memory') ||
    haystack.includes('failedscheduling') ||
    haystack.includes('0/') && haystack.includes('nodes are available')
  ) {
    return {
      id: 'scheduling',
      title: '集群资源不足，Pod 无法调度',
      summary: '目标集群当前没有足够剩余 CPU / 内存的节点来运行新副本。',
      suggestion: '可尝试在部署配置中适当降低 CPU / 内存请求值，或联系运维扩容集群节点。',
      actionLabel: '调整资源规格',
      actionKind: 'app_deploy_config',
    }
  }

  if (
    haystack.includes('readiness probe failed') ||
    haystack.includes('liveness probe failed') ||
    haystack.includes('unhealthy')
  ) {
    return {
      id: 'probe_failed',
      title: '健康检查未通过',
      summary: '容器已启动，但健康检查接口未返回预期响应，导致新实例无法就绪切流。',
      suggestion: '请核对健康检查路径与端口是否和应用代码一致，或查看启动日志确认服务是否慢启动超时。',
      actionLabel: '查看 Pod 日志',
      actionKind: 'pod_logs',
    }
  }

  if (haystack.includes('known_hosts') || haystack.includes('主机指纹')) {
    return {
      id: 'ssh_host_key',
      title: '目标主机 SSH 指纹未固化或不匹配',
      summary: '生产环境主机要求预先确认 SSH 公钥指纹以防中间人攻击。',
      suggestion: '请前往「系统设置 → 部署主机」点击对应主机的「测试连接」并一键固化指纹。',
      actionLabel: '前往部署主机管理',
      actionKind: 'settings_hosts',
    }
  }

  if (
    haystack.includes('authentication failed') ||
    haystack.includes('could not read username') ||
    haystack.includes('permission denied (publickey')
  ) {
    return {
      id: 'git_auth',
      title: '代码仓库拉取认证失败',
      summary: '构建节点无法访问源码仓库，通常是 Git Token 过期、权限不足或仓库地址错误。',
      suggestion: '请检查代码仓库地址与构建凭证中的 Git Token 是否有效。',
      actionLabel: '检查构建配置',
      actionKind: 'app_build_config',
    }
  }

  if (haystack.includes('超时') || haystack.includes('deadline exceeded') || haystack.includes('timeout')) {
    return {
      id: 'timeout',
      title: '等待就绪超时',
      summary: '平台在规定时间内未等到全部新副本变为健康状态。',
      suggestion: '请优先查看下方 Warning 事件与 Pod 日志，确认是否卡在拉镜像、调度或启动阶段。',
      actionLabel: '查看 Pod 日志',
      actionKind: 'pod_logs',
    }
  }

  return null
}
