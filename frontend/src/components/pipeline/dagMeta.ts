import { MarkerType } from '@xyflow/react'
import type { Edge as DagFlowEdgeShape } from '@xyflow/react'
import {
  CodeOutlined,
  DeploymentUnitOutlined,
  ToolOutlined,
} from '@ant-design/icons'
import type { PipelineNodeRunStatus, PipelineNodeType } from '../../types/pipeline'

/** 节点在画布上的固定尺寸（dagre 布局与命中计算共用） */
export const NODE_WIDTH = 240
export const NODE_HEIGHT = 64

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

/** 三种节点类型的展示元数据：节点库、画布节点、属性面板共用同一事实源 */
export const NODE_TYPE_META: Record<PipelineNodeType, NodeTypeMeta> = {
  shell: {
    type: 'shell',
    label: 'Shell 脚本',
    icon: CodeOutlined,
    color: '#2563EB',
    defaultConfig: { image: 'alpine:3.20', script: '' },
    hint: '在平台集群拉起单容器 Job 执行脚本；image 可换任意可执行镜像',
  },
  buildkit: {
    type: 'buildkit',
    label: '镜像构建 (BuildKit)',
    icon: ToolOutlined,
    color: '#7C3AED',
    defaultConfig: { image_tag: '' },
    hint: '复用流水线 Native 构建链路（仓库/Dockerfile/凭证取自流水线配置）；成功后产出 IMAGE_REF 供下游部署',
  },
  argocd_deploy: {
    type: 'argocd_deploy',
    label: 'ArgoCD 部署',
    icon: DeploymentUnitOutlined,
    color: '#16A34A',
    defaultConfig: { app_name: '', env_name: '' },
    hint: '消费上游产出的 IMAGE_REF 创建部署记录，走平台部署全链路（互斥/审批/事件）',
  },
}

/** 节点运行状态 → 画布节点视觉（颜色/文案/虚线），运行视图专用 */
export const NODE_STATUS_STYLE: Record<
  PipelineNodeRunStatus,
  { color: string; text: string; dashed: boolean; spinning: boolean }
> = {
  pending: { color: '#71717A', text: '等待中', dashed: false, spinning: false },
  running: { color: '#2563EB', text: '运行中', dashed: false, spinning: true },
  success: { color: '#16A34A', text: '成功', dashed: false, spinning: false },
  failed: { color: '#DC2626', text: '失败', dashed: false, spinning: false },
  skipped: { color: '#71717A', text: '已跳过', dashed: true, spinning: false },
  aborted: { color: '#D97706', text: '已中止', dashed: false, spinning: false },
}

/** node_name 自动编号：type 前缀 + 当前最大序号 +1（shell-1 / buildkit-2） */
export function nextNodeName(existing: string[], type: PipelineNodeType): string {
  const prefix = type === 'argocd_deploy' ? 'deploy' : type
  let max = 0
  for (const name of existing) {
    const m = new RegExp(`^${prefix}-(\\d+)$`).exec(name)
    if (m) max = Math.max(max, Number(m[1]))
  }
  return `${prefix}-${max + 1}`
}

/** DAG 边统一视觉：平滑阶梯线 + 指向下游的箭头（依赖方向自左向右） */
export function makeDagEdge(id: string, source: string, target: string): DagFlowEdgeShape {
  return {
    id,
    source,
    target,
    type: 'smoothstep',
    style: { strokeWidth: 1.8, stroke: '#CBD5E1' },
    markerEnd: { type: MarkerType.ArrowClosed, width: 16, height: 16, color: '#94A3B8' },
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
    // 脚本首行预览，超长截断
    const first = str('script').split('\n').find((l) => l.trim() !== '')
    if (!first) return undefined
    return first.length > 34 ? `${first.slice(0, 34)}…` : first
  }
  if (nodeType === 'buildkit') {
    const tag = str('image_tag')
    return tag ? `Target: ${tag}` : undefined
  }
  const app = str('app_name')
  const env = str('env_name')
  if (!app && !env) return undefined
  return [app, env].filter(Boolean).join(' · ')
}
