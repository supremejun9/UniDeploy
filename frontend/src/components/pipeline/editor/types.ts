import type { CSSProperties } from 'react'
import type { PipelineNodeType } from '../../../types/pipeline'
import type { Stage, StageModel } from './stageModel'

export interface XYPosition {
  x: number
  y: number
}

export interface Node<
  TData extends Record<string, unknown> = Record<string, unknown>,
  TType extends string | undefined = string | undefined,
> {
  id: string
  type?: TType
  position: XYPosition
  data: TData
  parentId?: string
  draggable?: boolean
  selectable?: boolean
  deletable?: boolean
  connectable?: boolean
  selected?: boolean
  style?: CSSProperties
}

export interface Edge<TData extends Record<string, unknown> = Record<string, unknown>> {
  id: string
  source: string
  target: string
  type?: string
  selected?: boolean
  zIndex?: number
  data?: TData
  style?: CSSProperties
  markerEnd?: {
    type: 'arrow' | 'arrowclosed'
    width?: number
    height?: number
    color?: string
  }
}

export type NodeChange<TNode = Node> =
  | { type: 'select'; id: string; selected: boolean }
  | { type: 'position'; id: string; position?: XYPosition; dragging?: boolean }
  | { type: 'remove'; id: string }
  | { type: 'dimensions'; id: string }
  | { type: 'add' | 'replace'; item: TNode; id?: string }

export type EdgeChange<TEdge = Edge> =
  | { type: 'select'; id: string; selected: boolean }
  | { type: 'remove'; id: string }
  | { type: 'add' | 'replace'; item: TEdge; id?: string }

export type OnEdgesChange<TEdge = Edge> = (changes: EdgeChange<TEdge>[]) => void
export type OnDelete<TNode = Node, TEdge = Edge> = (params: { nodes: TNode[]; edges: TEdge[] }) => void

/** 编辑器画布业务节点的业务数据 */
export interface DagNodeData extends Record<string, unknown> {
  nodeName: string
  nodeType: PipelineNodeType
  config: Record<string, unknown>
  timeoutSeconds?: number | null
  /** 上游依赖节点名：卡片上直接展示，避免只看连线判断先后 */
  dependsOn?: string[]
}

export type DagFlowNode = Node<DagNodeData, 'dagNode'>

/** 泳道阶段 group 节点数据 */
export interface StageNodeData extends Record<string, unknown> {
  name: string
  childCount: number
  height: number
  /** 阶段序号（从 0 开始，用于展示 01/02 与左右移动） */
  stageIndex?: number
  stageTotal?: number
  /** 运行视图：阶段内失败节点数（阶段标题右上角展示） */
  failedCount?: number
}

export type StageFlowNode = Node<StageNodeData, 'stage'>

/** 画布节点联合：stage 列节点 + dagNode 业务节点 */
export type EditorFlowNode = StageFlowNode | DagFlowNode

/** 依赖边：source=上游节点名（node_name），target=下游节点名 */
export type DagFlowEdge = Edge

export type { Stage, StageModel }
