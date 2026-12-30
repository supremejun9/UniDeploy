import type { PipelineNodeType } from '../../../types/pipeline'

/** 节点配置问题：与后端执行器校验同源，前端用于属性面板与顶部校验状态 */
export interface NodeConfigIssue {
  field: string
  label: string
  message: string
}

const FIELD_LABELS: Record<string, string> = {
  host: '主机',
  host_ids: '目标主机',
  port: 'SSH 端口',
  username: '用户名',
  auth_type: '认证方式',
  password: '密码',
  private_key: '私钥',
  image: '镜像地址',
  container_name: '容器名',
  ports: '端口映射',
  project_name: 'Compose 项目名',
  compose_content: 'Compose YAML',
  compose_path: 'Compose 路径',
  app_name: '目标应用',
  env_name: '目标环境',
  wait_timeout_hours: '等待超时',
  force: '确认工作负载差异',
  webhook_url: 'Webhook URL',
  message: '消息内容',
  format: '消息格式',
  approvers: '审批人',
  timeout_hours: '审批时限',
  git_ref: '分支 / Tag',
  depth: '克隆深度',
  source: '源码来源',
  context_dir: '构建上下文目录',
  script: '脚本',
  policy: '阻断策略',
  threads: 'CodeQL 线程数',
  ram_mb: 'CodeQL 内存上限',
}

const labelOf = (field: string): string => FIELD_LABELS[field] ?? field

const strOf = (config: Record<string, unknown>, key: string): string => {
  const v = config[key]
  return typeof v === 'string' ? v : ''
}

const trimmed = (config: Record<string, unknown>, key: string): string => strOf(config, key).trim()

// 与后端 executors/ssh_deploy.go 白名单同源，前端先拦一道减少无效提交
const SSH_HOST_RE = /^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$/
const SSH_USER_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$/
const SSH_CONTAINER_RE = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/
const SSH_IMAGE_RE = /^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,511}$/
const SSH_PORT_SEG_RE = /^([0-9]{1,5})(:[0-9]{1,5})?(\/[a-z]+)?$/
const VAR_PLACEHOLDER_RE = /\$\{[A-Za-z_][A-Za-z0-9_]*\}/g
const GIT_REF_RE = /^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$/
const GIT_CLONE_MAX_DEPTH = 1000
const NOTIFY_FORMATS = new Set(['wecom', 'dingtalk', 'feishu'])

function push(out: NodeConfigIssue[], field: string, message: string) {
  out.push({ field, label: labelOf(field), message })
}

const strListOf = (config: Record<string, unknown>, key: string): string[] => {
  const v = config[key]
  if (Array.isArray(v)) {
    return v.filter((x): x is string => typeof x === 'string' && x.trim().length > 0).map((x) => x.trim())
  }
  if (typeof v === 'string') {
    return v.split(',').map((x) => x.trim()).filter(Boolean)
  }
  return []
}

/** ssh_deploy 连接/认证字段即时校验：返回 { 字段名: 错误文案 }（引用 host_ids 时跳过手填校验） */
export function sshFieldErrors(config: Record<string, unknown>): Record<string, string> {
  if (strListOf(config, 'host_ids').length > 0) {
    return {}
  }
  const s = (key: string) => strOf(config, key)
  const errors: Record<string, string> = {}
  if (!s('host').trim()) errors.host = '请输入主机'
  else if (!SSH_HOST_RE.test(s('host').trim())) errors.host = '主机需为合法域名或 IPv4'
  const port = s('port').trim()
  if (port && (!/^\d+$/.test(port) || Number(port) < 1 || Number(port) > 65535)) {
    errors.port = '端口需为 1-65535 的数字'
  }
  if (!s('username').trim()) errors.username = '请输入用户名'
  else if (!SSH_USER_RE.test(s('username').trim())) errors.username = '用户名仅允许字母、数字与 . _ -'
  const authType = s('auth_type') || 'password'
  if (authType === 'password') {
    if (!s('password').trim()) errors.password = '请输入密码'
  } else if (authType === 'private_key' && !s('private_key').trim()) {
    errors.private_key = '请输入私钥内容'
  }
  return errors
}

function sshTargetIssues(config: Record<string, unknown>, out: NodeConfigIssue[]) {
  const usesHostPool = strListOf(config, 'host_ids').length > 0
  if (!usesHostPool) {
    const authType = trimmed(config, 'auth_type')
    if (!authType) push(out, 'auth_type', '请选择认证方式')
    else if (authType !== 'password' && authType !== 'private_key') push(out, 'auth_type', '认证方式仅支持密码或私钥')
  }

  const deployMode = trimmed(config, 'deploy_mode') || 'docker_run'
  const image = trimmed(config, 'image')
  if (deployMode === 'docker_run' && !image) {
    push(out, 'image', '请填写镜像地址')
  } else if (image) {
    const normalized = image.replace(VAR_PLACEHOLDER_RE, 'X')
    if (!SSH_IMAGE_RE.test(normalized)) push(out, 'image', '镜像地址非法（含不允许的字符）')
  }

  if (deployMode === 'docker_compose') {
    const proj = (trimmed(config, 'project_name') || trimmed(config, 'container_name')).toLowerCase()
    if (!proj) push(out, 'project_name', '请填写 Compose 项目名')
    const src = trimmed(config, 'compose_source') || 'inline'
    if (src === 'remote_path') {
      if (!trimmed(config, 'compose_path')) push(out, 'compose_path', '请填写目标机上的 compose 文件绝对路径')
    } else {
      if (!trimmed(config, 'compose_content')) push(out, 'compose_content', '请填写 docker-compose.yml 内容')
    }
    return
  }

  const container = trimmed(config, 'container_name')
  if (!container) push(out, 'container_name', '请填写容器名')
  else if (!SSH_CONTAINER_RE.test(container)) push(out, 'container_name', '容器名非法（字母或数字开头，仅允许字母、数字与 . _ -）')

  const ports = trimmed(config, 'ports')
  if (!ports) {
    if (!usesHostPool) {
      push(out, 'ports', '请填写端口映射（如 8080:80）')
    }
  } else {
    for (const seg of ports.split(/\s+/)) {
      const m = SSH_PORT_SEG_RE.exec(seg)
      let bad = !m
      if (m) {
        for (const part of [m[1], (m[2] ?? '').replace(/^:/, '')]) {
          if (!part) continue
          const n = Number(part)
          if (n < 1 || n > 65535) bad = true
        }
      }
      if (bad) {
        push(out, 'ports', `端口映射非法（应为 宿主端口:容器端口[/协议]）: ${seg}`)
        break
      }
    }
  }
}

/**
 * 按后端各执行器的必填项/格式约束校验节点 config：
 * 返回空数组表示配置完整可执行；ssh_deploy 的凭证字段在属性面板内另有即时内联提示
 */
export function nodeConfigErrors(
  nodeType: PipelineNodeType,
  config: Record<string, unknown>,
): NodeConfigIssue[] {
  const out: NodeConfigIssue[] = []
  switch (nodeType) {
    case 'shell': {
      if (config.preset === 'notify') {
        if (!trimmed(config, 'webhook_url')) push(out, 'webhook_url', '请填写 Webhook URL')
        const message = trimmed(config, 'message')
        if (!message) push(out, 'message', '请填写消息内容')
        if (trimmed(config, 'webhook_url') && message && !trimmed(config, 'script')) {
          push(out, 'script', '通知脚本为空，请修改 Webhook URL 或消息内容以重新生成')
        }
      } else {
        if (!trimmed(config, 'script')) push(out, 'script', '请填写脚本')
      }
      break
    }
    case 'notify': {
      if (!trimmed(config, 'webhook_url')) push(out, 'webhook_url', '请填写 Webhook URL')
      if (!trimmed(config, 'message')) push(out, 'message', '请填写消息内容')
      const format = trimmed(config, 'format')
      if (format && !NOTIFY_FORMATS.has(format)) push(out, 'format', '仅支持 wecom / dingtalk / feishu')
      break
    }
    case 'approval': {
      const approvers = trimmed(config, 'approvers')
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
      if (approvers.length === 0) push(out, 'approvers', '请选择审批人')
      const timeout = trimmed(config, 'timeout_hours')
      if (timeout && (!/^\d+$/.test(timeout) || Number(timeout) <= 0)) {
        push(out, 'timeout_hours', '审批时限须为正整数小时')
      }
      break
    }
    case 'git_clone': {
      const ref = trimmed(config, 'git_ref')
      if (ref && !GIT_REF_RE.test(ref)) push(out, 'git_ref', '分支 / Tag 非法（仅允许字母、数字与 . _ / -）')
      const depth = trimmed(config, 'depth')
      if (depth && (!/^\d+$/.test(depth) || Number(depth) < 1 || Number(depth) > GIT_CLONE_MAX_DEPTH)) {
        push(out, 'depth', `克隆深度须为 1-${GIT_CLONE_MAX_DEPTH} 的数字`)
      }
      break
    }
    case 'buildkit': {
      const source = trimmed(config, 'source')
      if (source && source !== 'git' && source !== 'upstream') push(out, 'source', '源码来源仅支持 git / upstream')
      const contextDir = trimmed(config, 'context_dir')
      if (contextDir && contextDir.split(/[/\\]/).some((seg) => seg === '..')) {
        push(out, 'context_dir', '构建上下文目录不允许包含 .. 路径段')
      }
      break
    }
    case 'argocd_deploy': {
      if (!trimmed(config, 'app_name')) push(out, 'app_name', '请填写目标应用')
      if (!trimmed(config, 'env_name')) push(out, 'env_name', '请填写目标环境')
      const wait = trimmed(config, 'wait_timeout_hours')
      if (wait && !/^\d+$/.test(wait)) push(out, 'wait_timeout_hours', '等待超时须为非负整数小时')
      const force = trimmed(config, 'force')
      if (force && force !== 'true' && force !== 'false') push(out, 'force', '确认工作负载差异须为 true 或 false')
      break
    }
    case 'ssh_deploy': {
      const connErrors = sshFieldErrors(config)
      for (const [field, message] of Object.entries(connErrors)) push(out, field, message)
      sshTargetIssues(config, out)
      break
    }
    case 'java_compile':
    case 'murphysec_scan':
    case 'sonarqube_scan': {
      const policy = trimmed(config, 'policy')
      if (policy && policy !== 'advisory' && policy !== 'enforcing') {
        push(out, 'policy', '阻断策略仅支持 advisory（旁路告警）或 enforcing（严格阻断）')
      }
      break
    }
    case 'codeql_scan': {
      const policy = trimmed(config, 'policy')
      if (policy && policy !== 'advisory' && policy !== 'enforcing') {
        push(out, 'policy', '阻断策略仅支持 advisory（旁路告警）或 enforcing（严格阻断）')
      }
      const threads = trimmed(config, 'threads')
      if (threads && (!/^\d+$/.test(threads) || Number(threads) < 1 || Number(threads) > 16)) {
        push(out, 'threads', 'CodeQL 线程数须在 1 ~ 16 之间')
      }
      const ram = trimmed(config, 'ram_mb')
      if (ram && (!/^\d+$/.test(ram) || Number(ram) < 2048 || Number(ram) > 32768)) {
        push(out, 'ram_mb', 'CodeQL 内存上限须在 2048 ~ 32768 MB 之间')
      }
      break
    }
  }
  return out
}

/** 汇总画布全部节点配置问题（用于顶部校验状态与待完善提示） */
export function validateEditorNodes(
  nodes: Array<{ nodeName: string; nodeType: PipelineNodeType; config: Record<string, unknown> }>,
): Array<NodeConfigIssue & { nodeName: string }> {
  const out: Array<NodeConfigIssue & { nodeName: string }> = []
  for (const node of nodes) {
    for (const issue of nodeConfigErrors(node.nodeType, node.config)) {
      out.push({ ...issue, nodeName: node.nodeName })
    }
  }
  return out
}
