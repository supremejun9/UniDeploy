import type { Edge as DagFlowEdgeShape } from './editor/types'
import {
  AuditOutlined,
  BellOutlined,
  BranchesOutlined,
  BugOutlined,
  CloudServerOutlined,
  CodeOutlined,
  CoffeeOutlined,
  DeploymentUnitOutlined,
  ExperimentOutlined,
  RadarChartOutlined,
  SafetyCertificateOutlined,
  SecurityScanOutlined,
  ToolOutlined,
} from '@ant-design/icons'
import type { PipelineNodeRunStatus, PipelineNodeType } from '../../types/pipeline'
import { pipelineNodeTypes, pipelineStatus, slate } from '../../theme/tokens'

/** 节点在画布上的固定尺寸（布局函数与命中计算共用）；高度预留名称/摘要两行，避免文字截断 */
export const NODE_WIDTH = 204
export const NODE_HEIGHT = 142
/** 运行查看页节点卡更紧凑：窄卡 + 矮卡，和编辑画布区分 */
export const RUN_NODE_WIDTH = 128
export const RUN_NODE_HEIGHT = 104

interface NodeTypeMeta {
  type: PipelineNodeType
  label: string
  icon: typeof CodeOutlined
  /** 节点主题色（边框/图标），取自设计令牌语义色 */
  color: string
  /** 拖入画布时的默认 config */
  defaultConfig: Record<string, string>
  /** 属性面板提示语 */
  hint: string
}

/** 四种后端节点类型的展示元数据（旧数据/回退渲染用） */
export const NODE_TYPE_META: Record<PipelineNodeType, NodeTypeMeta> = {
  shell: {
    type: 'shell',
    label: 'Shell 脚本',
    icon: CodeOutlined,
    color: pipelineNodeTypes.shell,
    defaultConfig: { image: '', script: '' },
    hint: '在平台集群拉起单容器 Job 执行脚本；image 可换任意可执行镜像',
  },
  git_clone: {
    type: 'git_clone',
    label: '源码克隆',
    icon: BranchesOutlined,
    color: pipelineNodeTypes.gitClone,
    defaultConfig: { git_ref: '', depth: '1' },
    hint: '集群内浅克隆流水线应用仓库（仅平台接入的 GitLab），打包上传对象存储产出 WORKSPACE_REF/GIT_COMMIT 供下游节点消费',
  },
  java_compile: {
    type: 'java_compile',
    label: 'Java 编译与采集',
    icon: CoffeeOutlined,
    color: pipelineNodeTypes.javaCompile,
    defaultConfig: {
      compile_cmd: 'mvn clean package -Dmaven.test.skip=true -B',
      auto_enable_branches: 'release/*,hotfix/*,master,main',
      collect_codeql_db: 'true',
      policy: 'advisory',
    },
    hint: '在任意 JDK8/11/17/21 Maven 编译镜像中完成一次编译，按分支策略无侵入挂载采集 CodeQL 数据库，并产出 COMPILED_WORKSPACE_REF 供 BuildKit 与 SonarQube 免二次编译直接复用',
  },
  buildkit: {
    type: 'buildkit',
    label: '镜像构建 · BuildKit',
    icon: ToolOutlined,
    color: pipelineNodeTypes.buildkit,
    defaultConfig: { source: 'upstream', image_tag: '' },
    hint: '复用流水线 Native 构建链路（凭证取自流水线配置）；默认为「上游节点提供」，优先复用 Java 编译产物工作区或源码克隆工作区，成功后产出 IMAGE_REF 供下游部署',
  },
  murphysec_scan: {
    type: 'murphysec_scan',
    label: '墨菲安全 · SCA',
    icon: SecurityScanOutlined,
    color: pipelineNodeTypes.murphysec,
    defaultConfig: {
      policy: 'advisory',
      default_enabled: 'true',
    },
    hint: '扫描 Maven / Gradle / npm / pnpm / GoMod 等开源组件依赖漏洞并同步至墨菲安全平台；默认旁路告警（UNSTABLE）不阻断正常发版',
  },
  codeql_scan: {
    type: 'codeql_scan',
    label: 'CodeQL · 深度审计',
    icon: AuditOutlined,
    color: pipelineNodeTypes.codeql,
    defaultConfig: {
      policy: 'advisory',
      auto_enable_branches: 'release/*,hotfix/*,master,main',
      enable_monkeycode: 'true',
    },
    hint: '执行 CodeQL Java 安全规则数据流分析，归档标准 SARIF 2.1.0 报告供下载与 SonarQube 导入，并自动上传 OBS 创建 MonkeyCode AI 深度白盒审计任务',
  },
  sonarqube_scan: {
    type: 'sonarqube_scan',
    label: 'SonarQube · 代码质量',
    icon: RadarChartOutlined,
    color: pipelineNodeTypes.sonarqube,
    defaultConfig: {
      project_type: 'auto',
      policy: 'advisory',
      default_enabled: 'true',
      wait_quality_gate: 'false',
    },
    hint: '按历史规范自动派生 ProjectKey 执行 Java 或前端代码质量与技术债扫描；当上游启用了 CodeQL 时自动挂载导入 SARIF 安全报告',
  },
  argocd_deploy: {
    type: 'argocd_deploy',
    label: 'ArgoCD 部署',
    icon: DeploymentUnitOutlined,
    color: pipelineNodeTypes.argocd,
    defaultConfig: { app_name: '', env_name: '' },
    hint: '消费上游产出的镜像引用创建部署记录，走平台部署全链路（互斥/审批/事件）',
  },
  ssh_deploy: {
    type: 'ssh_deploy',
    label: 'SSH 主机部署',
    icon: CloudServerOutlined,
    color: pipelineNodeTypes.ssh,
    defaultConfig: {
      host: '',
      port: '22',
      username: 'root',
      auth_type: 'password',
      password: '',
      private_key: '',
      image: '${IMAGE_REF}',
      container_name: '',
      ports: '8080:80',
    },
    hint: '在集群内拉起临时容器经 SSH 连目标机执行 docker 滚动替换（pull → stop/rm → run）；凭证经 K8s Secret 挂载，不落日志',
  },
  notify: {
    type: 'notify',
    label: '消息通知',
    icon: BellOutlined,
    color: pipelineNodeTypes.notify,
    defaultConfig: { webhook_url: '', message: '', format: 'wecom' },
    hint: '进程内向企业微信/钉钉/飞书群机器人推送文本消息，不拉 K8s Job；message 支持 ${VAR} 引用上游产出，超 4000 字符截断',
  },
  approval: {
    type: 'approval',
    label: '人工审批',
    icon: SafetyCertificateOutlined,
    color: pipelineNodeTypes.approval,
    defaultConfig: { approvers: '', timeout_hours: '48' },
    hint: '运行到该节点时流水线挂起，审批人在运行详情页通过/拒绝后继续或失败；超时未审批转失败，产出 APPROVED_BY/APPROVAL_COMMENT 供下游引用',
  },
}

/** 拖入/复制节点的构造规格：type 存后端 node_type，prefix 派生 node_name，defaultConfig 预填表单 */
export interface NodeSpec {
  type: PipelineNodeType
  prefix: string
  defaultConfig: Record<string, unknown>
}

/** 节点库条目：shell 变体（单测/静态检查/通知）与原生类型统一抽象，变体经 config.preset 关联展示 */
export interface PaletteItem extends NodeTypeMeta {
  /** 变体标识，随 config.preset 持久化；原生类型与 key 相同 */
  key: string
  /** node_name 前缀（notify-1 / test-1 / lint-1 …） */
  prefix: string
  /** 节点库卡片一句话说明（画布卡片摘要走 nodeSummary，与此互不复用） */
  desc: string
}

const item = (p: PaletteItem): PaletteItem => p

/** 节点库分类（企业级流水线三类折叠面板）；同一 node_type 的变体只差预填 config 与展示元数据 */
export const PALETTE_GROUPS: Array<{ key: string; title: string; items: PaletteItem[] }> = [
  {
    key: 'basic',
    title: '基础任务',
    items: [
      item({ key: 'shell', type: 'shell', label: 'Shell 脚本', prefix: 'shell', desc: '执行自定义 Shell 命令', icon: CodeOutlined, color: pipelineNodeTypes.shell, defaultConfig: { image: '', script: '' }, hint: NODE_TYPE_META.shell.hint }),
      item({ key: 'notify', type: 'notify', label: '消息通知', prefix: 'notify', desc: '推送企微 / 钉钉 / 飞书群机器人', icon: BellOutlined, color: pipelineNodeTypes.notify, defaultConfig: { ...NODE_TYPE_META.notify.defaultConfig }, hint: NODE_TYPE_META.notify.hint }),
      item({ key: 'approval', type: 'approval', label: '人工审批', prefix: 'approval', desc: '流水线卡点人工确认', icon: SafetyCertificateOutlined, color: pipelineNodeTypes.approval, defaultConfig: { ...NODE_TYPE_META.approval.defaultConfig }, hint: NODE_TYPE_META.approval.hint }),
      item({
        key: 'webhook-curl',
        type: 'shell',
        label: 'Webhook 通知 (curl)',
        prefix: 'notify',
        desc: '向 Webhook 推送 JSON 消息',
        icon: BellOutlined,
        color: pipelineNodeTypes.notify,
        defaultConfig: { image: 'curlimages/curl:8.12.1', webhook_url: '', message: '', preset: 'notify', script: '' },
        hint: '向 Webhook 推送 JSON 消息（企业微信/钉钉/自建机器人）；保存后以 curl 脚本在集群内执行',
      }),
    ],
  },
  {
    key: 'build',
    title: '构建与测试',
    items: [
      item({ key: 'git_clone', type: 'git_clone', label: '源码克隆', prefix: 'clone', desc: '拉取 Git 仓库源码', icon: BranchesOutlined, color: pipelineNodeTypes.gitClone, defaultConfig: { ...NODE_TYPE_META.git_clone.defaultConfig }, hint: NODE_TYPE_META.git_clone.hint }),
      item({ key: 'java_compile', type: 'java_compile', label: 'Java 编译与采集', prefix: 'javac', desc: 'Maven 编译 + 无侵入 CodeQL 建库', icon: CoffeeOutlined, color: pipelineNodeTypes.javaCompile, defaultConfig: { ...NODE_TYPE_META.java_compile.defaultConfig }, hint: NODE_TYPE_META.java_compile.hint }),
      item({ key: 'buildkit', type: 'buildkit', label: '镜像构建 (BuildKit)', prefix: 'buildkit', desc: '多架构容器镜像编译', icon: ToolOutlined, color: pipelineNodeTypes.buildkit, defaultConfig: { ...NODE_TYPE_META.buildkit.defaultConfig }, hint: NODE_TYPE_META.buildkit.hint }),
      item({
        key: 'unit-test',
        type: 'shell',
        label: '单元测试',
        prefix: 'test',
        desc: '执行自动化单元测试',
        icon: ExperimentOutlined,
        color: pipelineNodeTypes.gitClone,
        defaultConfig: { image: 'golang:1.25', script: 'go test ./...\n', preset: 'unit-test' },
        hint: '在容器内跑测试命令；可改镜像与命令适配 Maven/NPM 等任意技术栈',
      }),
      item({
        key: 'lint',
        type: 'shell',
        label: '静态检查',
        prefix: 'lint',
        desc: '运行轻量 Lint 检查',
        icon: BugOutlined,
        color: pipelineNodeTypes.buildkit,
        defaultConfig: { image: 'golangci/golangci-lint:v2.1-alpine', script: 'golangci-lint run\n', preset: 'lint' },
        hint: '在容器内跑静态分析；可改镜像与命令适配 eslint/ruff 等任意工具链',
      }),
    ],
  },
  {
    key: 'security',
    title: '安全与质量 (DevSecOps)',
    items: [
      item({ key: 'murphysec_scan', type: 'murphysec_scan', label: '墨菲安全 · SCA', prefix: 'murphysec', desc: '开源依赖组件漏洞扫描', icon: SecurityScanOutlined, color: pipelineNodeTypes.murphysec, defaultConfig: { ...NODE_TYPE_META.murphysec_scan.defaultConfig }, hint: NODE_TYPE_META.murphysec_scan.hint }),
      item({ key: 'codeql_scan', type: 'codeql_scan', label: 'CodeQL · 深度审计', prefix: 'codeql', desc: 'SARIF 数据流分析 + MonkeyCode AI', icon: AuditOutlined, color: pipelineNodeTypes.codeql, defaultConfig: { ...NODE_TYPE_META.codeql_scan.defaultConfig }, hint: NODE_TYPE_META.codeql_scan.hint }),
      item({ key: 'sonarqube_scan', type: 'sonarqube_scan', label: 'SonarQube · 代码质量', prefix: 'sonarqube', desc: '代码异味 / 覆盖率 / SARIF 汇聚', icon: RadarChartOutlined, color: pipelineNodeTypes.sonarqube, defaultConfig: { ...NODE_TYPE_META.sonarqube_scan.defaultConfig }, hint: NODE_TYPE_META.sonarqube_scan.hint }),
    ],
  },
  {
    key: 'deploy',
    title: '部署',
    items: [
      item({ key: 'argocd_deploy', type: 'argocd_deploy', label: 'ArgoCD 部署', prefix: 'deploy', desc: 'ArgoCD 应用发布', icon: DeploymentUnitOutlined, color: pipelineNodeTypes.argocd, defaultConfig: { app_name: '', env_name: '' }, hint: NODE_TYPE_META.argocd_deploy.hint }),
      item({ key: 'ssh_deploy', type: 'ssh_deploy', label: 'SSH 主机部署', prefix: 'ssh', desc: 'SSH 目标机滚动替换', icon: CloudServerOutlined, color: pipelineNodeTypes.ssh, defaultConfig: { ...NODE_TYPE_META.ssh_deploy.defaultConfig }, hint: NODE_TYPE_META.ssh_deploy.hint }),
    ],
  },
]

/** 变体/类型 key → 节点库条目（画布卡片与属性面板按 config.preset 反查展示元数据） */
export const PALETTE_ITEM_MAP: Record<string, PaletteItem> = Object.fromEntries(
  PALETTE_GROUPS.flatMap((g) => g.items).map((i) => [i.key, i]),
)

/** 按后端 node_type 取基础规格（StageNode 快捷添加、复制变体节点的回退） */
export function specOfNodeType(type: PipelineNodeType): NodeSpec {
  const meta = NODE_TYPE_META[type]
  const prefixMap: Partial<Record<PipelineNodeType, string>> = {
    argocd_deploy: 'deploy',
    ssh_deploy: 'ssh',
    git_clone: 'clone',
    java_compile: 'javac',
    murphysec_scan: 'murphysec',
    codeql_scan: 'codeql',
    sonarqube_scan: 'sonarqube',
  }
  const prefix = prefixMap[type] ?? type
  return { type, prefix, defaultConfig: { ...meta.defaultConfig } }
}

/** 从节点库条目取拖入规格（含变体预填 config） */
export function specOfItemType(key: string): NodeSpec | null {
  const i = PALETTE_ITEM_MAP[key]
  if (!i) return null
  return { type: i.type, prefix: i.prefix, defaultConfig: { ...i.defaultConfig } }
}

/** 节点运行状态 → 画布节点视觉（颜色/浅底/文案/虚线），取值派生自设计 token */
export interface NodeStatusVisual {
  color: string
  /** 状态浅底色（运行中卡片背景、甘特条底衬） */
  softBg: string
  text: string
  dashed: boolean
  spinning: boolean
  /** 缓慢呼吸动画（pending 专属）：与 skipped 的静态虚线拉开「等待 vs 不执行」的视觉差 */
  breathing: boolean
}

export const NODE_STATUS_STYLE: Record<PipelineNodeRunStatus, NodeStatusVisual> = {
  pending: { color: pipelineStatus.pending.color, softBg: pipelineStatus.pending.softBg, text: '等待中', dashed: false, spinning: false, breathing: true },
  running: { color: pipelineStatus.running.color, softBg: pipelineStatus.running.softBg, text: '运行中', dashed: false, spinning: true, breathing: false },
  success: { color: pipelineStatus.success.color, softBg: pipelineStatus.success.softBg, text: '成功', dashed: false, spinning: false, breathing: false },
  warning: { color: pipelineStatus.warning.color, softBg: pipelineStatus.warning.softBg, text: '告警放行', dashed: false, spinning: false, breathing: false },
  failed: { color: pipelineStatus.failed.color, softBg: pipelineStatus.failed.softBg, text: '失败', dashed: false, spinning: false, breathing: false },
  skipped: { color: pipelineStatus.skipped.color, softBg: pipelineStatus.skipped.softBg, text: '已跳过', dashed: true, spinning: false, breathing: false },
  aborted: { color: pipelineStatus.aborted.color, softBg: pipelineStatus.aborted.softBg, text: '已中止', dashed: false, spinning: false, breathing: false },
}

/** 画布卡片/属性面板展示元数据：优先按 config.preset 反查变体，回退 node_type 基础元数据 */
export function metaOfNode(nodeType: PipelineNodeType, config: Record<string, unknown> | null | undefined): NodeTypeMeta {
  const preset = config?.preset
  if (typeof preset === 'string' && PALETTE_ITEM_MAP[preset]) return PALETTE_ITEM_MAP[preset]
  return NODE_TYPE_META[nodeType]
}

/** node_name 自动编号：prefix + 当前最大序号 +1（shell-1 / notify-2） */
export function nextNodeName(existing: string[], prefix: string): string {
  let max = 0
  for (const name of existing) {
    const m = new RegExp(`^${prefix}-(\\d+)$`).exec(name)
    if (m) max = Math.max(max, Number(m[1]))
  }
  return `${prefix}-${max + 1}`
}

/** shell 单引号安全包裹：内部单引号以 '\'' 转义 */
export function shellQuote(s: string): string {
  return `'${s.replace(/'/g, `'\\''`)}'`
}

/**
 * 消息通知变体的脚本合成：Webhook URL + 消息内容 → curl POST JSON。
 * JSON 层由 JSON.stringify 转义，shell 层单引号包裹，两重转义互不干扰。
 */
export function buildNotifyScript(webhookUrl: string, message: string): string {
  const body = JSON.stringify({ msg_type: 'text', content: { text: message } })
  return `curl -sS -X POST -H 'Content-Type: application/json' -d ${shellQuote(body)} ${shellQuote(webhookUrl)}\n`
}

/**
 * DAG 边统一视觉：平滑阶梯线 + 指向下游的箭头（依赖方向自左向右）。
 * compact 用于同阶段竖向短连线，箭头缩小以适配卡片之间的窄间距。
 */
export function makeDagEdge(id: string, source: string, target: string, compact = false): DagFlowEdgeShape {
  const size = compact ? 10 : 16
  return {
    id,
    source,
    target,
    type: 'smoothstep',
    style: { strokeWidth: compact ? 1.6 : 1.8, stroke: slate[300] },
    markerEnd: { type: 'arrowclosed', width: size, height: size, color: slate[400] },
  }
}

/** 节点卡片第二行执行摘要：按类型提取关键配置，空配置返回 undefined（卡片省略该行） */
export function nodeSummary(
  nodeType: PipelineNodeType,
  config: Record<string, unknown>,
): string | undefined {
  const str = (key: string) => {
    const v = config[key]
    return typeof v === 'string' ? v.trim() : ''
  }
  if (nodeType === 'shell') {
    // 通知变体优先显示 Webhook 主机，其余显示脚本首行预览
    const preset = config['preset']
    if (preset === 'notify') {
      const url = str('webhook_url')
      if (!url) return undefined
      if (url === '******') return 'Webhook: 已配置'
      try {
        return `Webhook: ${new URL(url).host}`
      } catch {
        return 'Webhook: 未配置'
      }
    }
    const first = str('script').split('\n').find((l) => l.trim() !== '')
    if (!first) return undefined
    return first.length > 34 ? `${first.slice(0, 34)}…` : first
  }
  if (nodeType === 'git_clone') {
    const ref = str('git_ref')
    if (!ref) return undefined
    return `ref: ${ref}`
  }
  if (nodeType === 'java_compile') {
    const cmd = str('compile_cmd') || 'mvn clean package'
    return cmd.length > 30 ? `${cmd.slice(0, 30)}…` : cmd
  }
  if (nodeType === 'murphysec_scan') {
    const policy = str('policy') === 'enforcing' ? '阻断门禁' : '旁路告警'
    const grp = str('projects_name')
    return grp ? `${policy} · ${grp}` : `${policy} · 开源依赖扫描`
  }
  if (nodeType === 'codeql_scan') {
    const policy = str('policy') === 'enforcing' ? '阻断门禁' : '旁路告警'
    const branches = str('auto_enable_branches')
    return branches ? `${policy} · ${branches}` : `${policy} · 按需开启`
  }
  if (nodeType === 'sonarqube_scan') {
    const policy = str('policy') === 'enforcing' ? '阻断门禁' : '旁路告警'
    const ptype = str('project_type') || 'auto'
    const typeLabel = ptype === 'java' ? 'Java' : ptype === 'frontend' ? '前端' : '自动识别'
    return `${policy} · ${typeLabel}`
  }
  if (nodeType === 'notify') {
    const url = str('webhook_url')
    if (!url) return undefined
    if (url === '******') return 'Webhook: 已配置'
    try {
      return `Webhook: ${new URL(url).host}`
    } catch {
      return 'Webhook: 未配置'
    }
  }
  if (nodeType === 'approval') {
    const approvers = str('approvers')
    return approvers ? `审批: ${approvers}` : undefined
  }
  if (nodeType === 'buildkit') {
    const tag = str('image_tag')
    if (tag) return `Target: ${tag}`
    const shortImg = (ref: string) => {
      const last = ref.split('/').pop() ?? ref
      return last.length > 26 ? `${last.slice(0, 26)}…` : last
    }
    const baseImg = str('base_image')
    const runImg = str('runtime_image')
    if (baseImg && runImg) return `${shortImg(baseImg)} → ${shortImg(runImg)}`
    if (baseImg) return `基础镜像: ${shortImg(baseImg)}`
    if (runImg) return `运行镜像: ${shortImg(runImg)}`
    const tpl = str('template_id') || str('build_template_id')
    if (tpl) return '平台构建模板'
    const df = str('dockerfile_path')
    if (df) return `Dockerfile: ${df}`
    const src = str('source')
    if (src === 'git_repo') return '直连仓库构建'
    return undefined
  }
  if (nodeType === 'ssh_deploy') {
    // SSH 部署：目标机优先（部署位置是关键信息），容器名次之
    const host = str('host')
    const name = str('container_name')
    if (!host && !name) return undefined
    return [host, name].filter(Boolean).join(' · ')
  }
  const app = str('app_name')
  const env = str('env_name')
  if (!app && !env) return undefined
  return [app, env].filter(Boolean).join(' · ')
}
