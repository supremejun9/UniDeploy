import type { Edge, Node } from '@xyflow/react'
import type { PipelineNodeType } from '../../../types/pipeline'
import type { Stage, StageModel } from './stageModel'

/** 编辑器画布业务节点的业务数据（React Flow v12 要求 data 兼容 Record） */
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
