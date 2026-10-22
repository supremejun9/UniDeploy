import type { Edge, Node } from '@xyflow/react'
import type { PipelineNodeType } from '../../../types/pipeline'

/** 编辑器画布节点的业务数据（React Flow v12 要求 data 兼容 Record） */
export interface DagNodeData extends Record<string, unknown> {
  nodeName: string
  nodeType: PipelineNodeType
  config: Record<string, unknown>
  timeoutSeconds?: number | null
}

export type DagFlowNode = Node<DagNodeData>

/** 依赖边：source=上游节点名（node_name），target=下游节点名 */
export type DagFlowEdge = Edge
