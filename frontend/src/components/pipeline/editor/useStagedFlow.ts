import { createContext, useContext, useMemo, useReducer, useRef, useState } from 'react'
import type { NodeChange, OnEdgesChange, OnNodesDelete, XYPosition } from '@xyflow/react'
import { makeDagEdge, nextNodeName, specOfItemType, specOfNodeType } from '../dagMeta'
import {
  COL_WIDTH,
  STAGE_PAD_X,
  insertNodeAtRow,
  localYOfRow,
  reorderRowsByDepth,
  stageHeight,
  uniqueStageName,
  xOfStage,
} from './stageModel'
import type { StageModel, StagedNode } from './stageModel'
import type { DagFlowEdge, EditorFlowNode } from './types'
import type { PipelineNodeType } from '../../../types/pipeline'

/** 业务节点松手提交结果：snap=列内吸附 / move=跨列 / escape=落点在列外弹回 */
export type NodeDropResult = 'snap' | 'move' | 'escape'

/**
 * 泳道画布状态中枢：stages/nodes/edgePairs 是唯一事实源，
 * 画布节点（toFlowNodes 派生）与样式边全部派生而来。
 * 拖动过程的位置走 dragPositions 覆盖层，松手才提交回模型并归一化，
 * 保证「坐标 = 布局函数的派生值」不被自由拖拽破坏。
 */
export function useStagedFlow() {
  const [model, setModel] = useState<StageModel>({ stages: [], nodes: [], edgePairs: [] })
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const dragPositions = useRef(new Map<string, XYPosition>())
  const [dragTick, bumpDrag] = useReducer((x: number) => x + 1, 0)
  const seq = useRef(0)

  const newStageId = () => {
    seq.current += 1
    return `stage-u${seq.current}-${Math.random().toString(36).slice(2, 8)}`
  }

  const { stages, nodes, edgePairs } = model

  // —— 派生：React Flow 节点数组（stage group + 业务节点，拖动中用覆盖位置）
  const flowNodes = useMemo<EditorFlowNode[]>(() => {
    const stageNodes: EditorFlowNode[] = stages.map((stage, i) => {
      const childCount = nodes.filter((n) => n.stageId === stage.id).length
      const height = stageHeight(childCount)
      return {
        id: stage.id,
        type: 'stage' as const,
        draggable: true,
        position: dragPositions.current.get(stage.id) ?? { x: xOfStage(i), y: 0 },
        data: { name: stage.name, childCount, height },
        style: { width: COL_WIDTH, height },
      }
    })
    const dagNodes: EditorFlowNode[] = nodes.map((n, idx) => {
      const rowIndex = nodes.filter((m, j) => m.stageId === n.stageId && j < idx).length
      return {
        id: n.id,
        type: 'dagNode' as const,
        parentId: n.stageId,
        draggable: true,
        selected: selectedId === n.id,
        position:
          dragPositions.current.get(n.id) ?? { x: STAGE_PAD_X, y: localYOfRow(rowIndex) },
        data: {
          nodeName: n.id,
          nodeType: n.nodeType,
          config: n.config,
          timeoutSeconds: n.timeoutSeconds,
        },
      }
    })
    return [...stageNodes, ...dagNodes]
    // eslint-disable-next-line react-hooks/exhaustive-deps -- dragTick 仅用于触发覆盖位置重算
  }, [stages, nodes, selectedId, dragTick])

  const flowEdges = useMemo<DagFlowEdge[]>(
    () => edgePairs.map((e) => makeDagEdge(`${e.source}->${e.target}`, e.source, e.target)),
    [edgePairs],
  )

  // —— 拖动过程：只记覆盖位置，不改模型（坐标不变量由松手提交维持）
  const onNodesChange = (changes: NodeChange<EditorFlowNode>[]) => {
    let touched = false
    for (const c of changes) {
      if (c.type === 'position' && c.position) {
        dragPositions.current.set(c.id, c.position)
        touched = true
      }
    }
    if (touched) bumpDrag()
  }

  const endDrag = () => {
    dragPositions.current.clear()
    bumpDrag()
  }

  /** 松手提交（列节点）：按拖放后的 x 稳定重排列序，坐标随派生归一化 */
  const commitStageDrop = (nodeId: string, draggedX: number | undefined): boolean => {
    const xs = new Map<string, number>()
    stages.forEach((s, i) =>
      xs.set(
        s.id,
        s.id === nodeId
          ? (draggedX ?? xOfStage(i))
          : (dragPositions.current.get(s.id)?.x ?? xOfStage(i)),
      ),
    )
    const sorted = [...stages].sort((a, b) => (xs.get(a.id) ?? 0) - (xs.get(b.id) ?? 0))
    const changed = sorted.some((s, i) => s.id !== stages[i].id)
    if (changed) setModel((m) => ({ ...m, stages: sorted }))
    return changed
  }

  /** 松手提交（业务节点）：按落点绝对 x 找目标列 → 行吸附或跨列归列；列外返回 escape（弹回原位） */
  const commitNodeDrop = (node: {
    id: string
    parentId?: string | null
    position: XYPosition
  }): NodeDropResult => {
    const parentId = node.parentId
    if (!parentId) return 'escape'
    const parentIdx = stages.findIndex((s) => s.id === parentId)
    if (parentIdx < 0) return 'escape'
    const absX = xOfStage(parentIdx) + node.position.x
    const hit = stages.findIndex((_, i) => absX >= xOfStage(i) && absX < xOfStage(i) + COL_WIDTH)
    if (hit < 0) return 'escape'
    const target = stages[hit]
    setModel((m) => ({
      ...m,
      nodes: insertNodeAtRow(m.nodes, node.id, target.id, node.position.y),
    }))
    return target.id === parentId ? 'snap' : 'move'
  }

  const select = setSelectedId

  const addStage = (name?: string): string => {
    const id = newStageId()
    const base = name?.trim() || `阶段 ${stages.length + 1}`
    const finalName = uniqueStageName(stages.map((s) => s.name), base)
    setModel((m) => ({ ...m, stages: [...m.stages, { id, name: finalName }] }))
    return id
  }

  const renameStage = (id: string, name: string): boolean => {
    const trimmed = name.trim()
    if (!trimmed) return false
    // 改名后与其它列同名会在保存时按名合并成一列，直接拒绝
    if (stages.some((s) => s.id !== id && s.name === trimmed)) return false
    setModel((m) => ({
      ...m,
      stages: m.stages.map((s) => (s.id === id ? { ...s, name: trimmed } : s)),
    }))
    return true
  }

  const removeStage = (id: string): boolean => {
    if (nodes.some((n) => n.stageId === id)) return false
    setModel((m) => ({ ...m, stages: m.stages.filter((s) => s.id !== id) }))
    return true
  }

  const moveStage = (id: string, toIndex: number): void => {
    setModel((m) => {
      const from = m.stages.findIndex((s) => s.id === id)
      if (from < 0) return m
      const next = [...m.stages]
      const [moved] = next.splice(from, 1)
      next.splice(Math.max(0, Math.min(toIndex, next.length)), 0, moved)
      return { ...m, stages: next }
    })
  }

  const makeNode = (spec: { type: PipelineNodeType; prefix: string; defaultConfig: Record<string, unknown> }, stageId: string): StagedNode => ({
    id: nextNodeName(nodes.map((n) => n.id), spec.prefix),
    nodeType: spec.type,
    config: { ...spec.defaultConfig },
    timeoutSeconds: null,
    stageId,
  })

  /** 指定列末尾添加节点（spec 由节点库条目或类型推导） */
  const addNodeToStage = (
    stageId: string,
    spec: { type: PipelineNodeType; prefix?: string; defaultConfig?: Record<string, unknown>; presetKey?: string },
  ): string | null => {
    if (!stages.some((s) => s.id === stageId)) return null
    const resolved = spec.presetKey
      ? specOfItemType(spec.presetKey)
      : specOfNodeType(spec.type)
    if (!resolved) return null
    const node = makeNode(resolved, stageId)
    setModel((m) => ({ ...m, nodes: [...m.nodes, node] }))
    return node.id
  }

  /** 串行下游：右侧新建阶段列 + 新节点 + 连线（沿用源节点的变体预设） */
  const addSerialDownstream = (sourceId: string): string | null => {
    const src = nodes.find((n) => n.id === sourceId)
    if (!src) return null
    const id = newStageId()
    const finalName = uniqueStageName(stages.map((s) => s.name), `阶段 ${stages.length + 1}`)
    const presetKey = typeof src.config.preset === 'string' ? src.config.preset : undefined
    const spec = presetKey ? specOfItemType(presetKey) ?? specOfNodeType(src.nodeType) : specOfNodeType(src.nodeType)
    if (!spec) return null
    const node = makeNode(spec, id)
    setModel((m) => ({
      stages: [...m.stages, { id, name: finalName }],
      nodes: [...m.nodes, node],
      edgePairs: [...m.edgePairs, { source: sourceId, target: node.id }],
    }))
    return node.id
  }

  /** 并行兄弟：同列末尾 + 复制当前入边（沿用源节点的变体预设） */
  const addParallelSibling = (sourceId: string): string | null => {
    const src = nodes.find((n) => n.id === sourceId)
    if (!src) return null
    const presetKey = typeof src.config.preset === 'string' ? src.config.preset : undefined
    const spec = presetKey ? specOfItemType(presetKey) ?? specOfNodeType(src.nodeType) : specOfNodeType(src.nodeType)
    if (!spec) return null
    const node = makeNode(spec, src.stageId)
    setModel((m) => ({
      ...m,
      nodes: [...m.nodes, node],
      edgePairs: [
        ...m.edgePairs,
        ...m.edgePairs
          .filter((e) => e.target === sourceId)
          .map((e) => ({ source: e.source, target: node.id })),
      ],
    }))
    return node.id
  }

  const connect = (sourceId: string, targetId: string): boolean => {
    if (sourceId === targetId) return false
    if (!nodes.some((n) => n.id === sourceId) || !nodes.some((n) => n.id === targetId)) return false
    if (edgePairs.some((e) => e.source === sourceId && e.target === targetId)) return false
    setModel((m) => ({ ...m, edgePairs: [...m.edgePairs, { source: sourceId, target: targetId }] }))
    return true
  }

  const removeNodes = (ids: string[]): void => {
    const set = new Set(ids)
    setModel((m) => ({
      ...m,
      nodes: m.nodes.filter((n) => !set.has(n.id)),
      edgePairs: m.edgePairs.filter((e) => !set.has(e.source) && !set.has(e.target)),
    }))
    if (selectedId && set.has(selectedId)) setSelectedId(null)
  }

  /** 属性面板回写：只更新目标节点的 config/超时，保持引用稳定 */
  const updateNode = (nodeId: string, patch: { config?: Record<string, unknown>; timeoutSeconds?: number | null }): void => {
    setModel((m) => ({
      ...m,
      nodes: m.nodes.map((n) =>
        n.id === nodeId
          ? {
              ...n,
              config: patch.config ?? n.config,
              timeoutSeconds: patch.timeoutSeconds !== undefined ? patch.timeoutSeconds : n.timeoutSeconds,
            }
          : n,
      ),
    }))
  }

  /** 属性面板换列：追加到目标列末尾 */
  const assignToStage = (nodeId: string, stageId: string): void => {
    setModel((m) => ({
      ...m,
      nodes: insertNodeAtRow(m.nodes, nodeId, stageId, Number.MAX_SAFE_INTEGER),
    }))
  }

  /** 自动排版：列内按依赖深度稳定重排（跨列顺序不变） */
  const reorderRowsByDeps = (): void => {
    setModel((m) => ({ ...m, nodes: reorderRowsByDepth(m.nodes, m.edgePairs) }))
  }

  /** 加载（反序列化结果）：整体重置画布 */
  const load = (m: StageModel): void => {
    dragPositions.current.clear()
    setModel(m)
    setSelectedId(null)
  }

  /** 受控边变更：删除边同步回 edgePairs（唯一事实源），其余（选中）忽略 */
  const onEdgesChange: OnEdgesChange<DagFlowEdge> = (changes) => {
    for (const c of changes) {
      if (c.type === 'remove') {
        setModel((m) => ({
          ...m,
          edgePairs: m.edgePairs.filter((e) => `${e.source}->${e.target}` !== c.id),
        }))
      }
    }
  }

  const onNodesDelete: OnNodesDelete<EditorFlowNode> = (deleted) => {
    removeNodes(deleted.filter((n) => n.type === 'dagNode').map((n) => n.id))
  }

  return {
    model,
    flowNodes,
    flowEdges,
    selectedId,
    select,
    load,
    addStage,
    renameStage,
    removeStage,
    moveStage,
    addNodeToStage,
    addSerialDownstream,
    addParallelSibling,
    assignToStage,
    updateNode,
    connect,
    removeNodes,
    reorderRowsByDeps,
    commitStageDrop,
    commitNodeDrop,
    endDrag,
    onNodesChange,
    onEdgesChange,
    onNodesDelete,
  }
}

export type StagedFlowApi = ReturnType<typeof useStagedFlow>

export const StagedFlowContext = createContext<StagedFlowApi | null>(null)

/** 画布子组件（StageNode/CanvasNode）取泳道操作；无 Provider 时返回 null（复用场景安全降级） */
export function useOptionalStagedFlow(): StagedFlowApi | null {
  return useContext(StagedFlowContext)
}
