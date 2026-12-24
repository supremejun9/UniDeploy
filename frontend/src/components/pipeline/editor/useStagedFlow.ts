import { createContext, useCallback, useContext, useEffect, useMemo, useReducer, useRef, useState } from 'react'
import type { NodeChange, OnDelete, OnEdgesChange, XYPosition } from '@xyflow/react'
import { makeDagEdge, nextNodeName, specOfItemType, specOfNodeType } from '../dagMeta'
import {
  insertNodeAtRow,
  isValidNodeName,
  localXOfCol,
  localYOfRow,
  normalizeDeployTargets as normalizeStageDeployTargets,
  reorderRowsByDepth,
  stageHeight,
  stageLayout,
  uniqueStageName,
} from './stageModel'
import { firstEdgeDirectionViolation } from './stageModel'
import type { StageModel, StagedNode } from './stageModel'
import {
  addParallelInLayer as addParallelInLayerModel,
  insertSerialAfterLayer as insertSerialAfterLayerModel,
  removeNodeBridgingDeps,
  type TopologicalNodeSpec,
} from './topologicalFlow'
import type { DagFlowEdge, EditorFlowNode } from './types'
import type { PipelineNodeType } from '../../../types/pipeline'

/** 业务节点松手提交结果：snap=列内吸附 / move=跨列 / escape=落点在列外弹回 / blocked=与既有连线方向冲突被拒 */
export type NodeDropResult = 'snap' | 'move' | 'escape' | 'blocked'

/** 泳道状态中枢对外 API：状态字段由稳定壳以 getter 实时暴露，方法转发到最新渲染快照 */
export interface StagedFlowApi {
  readonly model: StageModel
  readonly flowNodes: EditorFlowNode[]
  readonly flowEdges: DagFlowEdge[]
  readonly selectedId: string | null
  readonly dirty: boolean
  readonly canUndo: boolean
  readonly canRedo: boolean
  select: (id: string | null) => void
  load: (m: StageModel, dirty?: boolean, options?: { autoSelectFirst?: boolean }) => void
  clearDirty: () => void
  undo: () => void
  redo: () => void
  addStage: (name?: string) => string
  renameStage: (id: string, name: string) => boolean
  removeStage: (id: string) => boolean
  moveStage: (id: string, toIndex: number) => void
  addNodeToStage: (
    stageId: string,
    spec: { type: PipelineNodeType; prefix?: string; defaultConfig?: Record<string, unknown>; presetKey?: string },
  ) => string | null
  addSerialDownstream: (sourceId: string) => string | null
  addParallelSibling: (sourceId: string) => string | null
  insertSerialAfterLayer: (colIdx: number, spec: TopologicalNodeSpec) => string | null
  addParallelInLayer: (colIdx: number, spec: TopologicalNodeSpec) => string | null
  removeNodeBridging: (nodeId: string) => void
  assignToStage: (nodeId: string, stageId: string) => boolean
  renameNode: (oldId: string, newId: string) => boolean
  updateNode: (nodeId: string, patch: { config?: Record<string, unknown>; timeoutSeconds?: number | null }) => void
  removeNode: (nodeId: string) => void
  normalizeDeployTargets: (fixedAppName?: string, fixedEnvName?: string) => { corrected: number; model: StageModel }
  connect: (sourceId: string, targetId: string) => boolean
  reorderRowsByDeps: () => void
  commitStageDrop: (nodeId: string, draggedX: number | undefined) => boolean
  commitNodeDrop: (node: { id: string; parentId?: string | null; position: XYPosition }) => NodeDropResult
  endDrag: () => void
  onNodesChange: (changes: NodeChange<EditorFlowNode>[]) => void
  onEdgesChange: OnEdgesChange<DagFlowEdge>
  onDelete: OnDelete<EditorFlowNode, DagFlowEdge>
}

/** undo 栈深度上限：超出丢弃最早快照 */
const UNDO_LIMIT = 50

/**
 * 泳道画布状态中枢：stages/nodes/edgePairs 是唯一事实源，
 * 画布节点（toFlowNodes 派生）与样式边全部派生而来。
 * 拖动过程的位置走 dragPositions 覆盖层，松手才提交回模型并归一化，
 * 保证「坐标 = 布局函数的派生值」不被自由拖拽破坏。
 */
export function useStagedFlow() {
  const [model, setModel] = useState<StageModel>({ stages: [], nodes: [], edgePairs: [] })
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  const [dirty, setDirty] = useState(false)
  const dragPositions = useRef(new Map<string, XYPosition>())
  // dragTick 仅在 endDrag 清空覆盖层后 bump：模型未变的弹回/拒绝场景靠它强制重算 flowNodes
  const [dragTick, bumpDrag] = useReducer((x: number) => x + 1, 0)
  // 每渲染刷新的完整 API 快照：稳定壳的方法转发/getter 都以它为数据源
  const apiRef = useRef<StagedFlowApi | null>(null)
  // undo/redo 快照栈：深拷贝入栈；histTick 仅用于在栈变化后触发重渲染（canUndo/canRedo 读 ref）
  const undoStack = useRef<StageModel[]>([])
  const redoStack = useRef<StageModel[]>([])
  const [, bumpHist] = useReducer((x: number) => x + 1, 0)
  const seq = useRef(0)

  const newStageId = () => {
    seq.current += 1
    return `stage-u${seq.current}-${Math.random().toString(36).slice(2, 8)}`
  }

  const { stages, nodes, edgePairs } = model

  /** 唯一提交入口：模型变化时深拷贝快照入 undo 栈、清空 redo 栈并置 dirty；无变化返回 false */
  const apply = (fn: (m: StageModel) => StageModel): boolean => {
    const next = fn(model)
    if (next === model) return false
    undoStack.current.push(structuredClone(model))
    if (undoStack.current.length > UNDO_LIMIT) undoStack.current.shift()
    redoStack.current = []
    setModel(next)
    setDirty(true)
    bumpHist()
    return true
  }

  /** 撤销：弹出上一快照，当前模型入 redo 栈 */
  const undo = (): void => {
    const prev = undoStack.current.pop()
    if (!prev) return
    redoStack.current.push(structuredClone(model))
    setModel(prev)
    setDirty(true)
    bumpHist()
  }

  /** 重做：与 undo 对称 */
  const redo = (): void => {
    const next = redoStack.current.pop()
    if (!next) return
    undoStack.current.push(structuredClone(model))
    setModel(next)
    setDirty(true)
    bumpHist()
  }

  const canUndo = undoStack.current.length > 0
  const canRedo = redoStack.current.length > 0

  // —— 基础派生：模型/选中变化时全量重建（低频）；拖动中走 applyDrag 仅换被拖节点引用
  const computeBaseNodes = useCallback((): EditorFlowNode[] => {
    const layout = stageLayout(stages, nodes)
    const stageNodes: EditorFlowNode[] = stages.map((stage, stageIndex) => {
      const childCount = nodes.filter((n) => n.stageId === stage.id).length
      const height = stageHeight(childCount)
      const geo = layout.get(stage.id)
      return {
        id: stage.id,
        type: 'stage' as const,
        draggable: true,
        selectable: false,
        deletable: false,
        position: dragPositions.current.get(stage.id) ?? { x: geo?.x ?? 0, y: 0 },
        data: { name: stage.name, childCount, height, stageIndex, stageTotal: stages.length },
        style: { width: geo?.width ?? 0, height },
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
          dragPositions.current.get(n.id) ?? { x: localXOfCol(0), y: localYOfRow(rowIndex) },
        data: {
          nodeName: n.id,
          nodeType: n.nodeType,
          config: n.config,
          timeoutSeconds: n.timeoutSeconds,
          dependsOn: edgePairs.filter((edge) => edge.target === n.id).map((edge) => edge.source),
        },
      }
    })
    return [...stageNodes, ...dagNodes]
  }, [stages, nodes, edgePairs, selectedId])

  const [flowNodes, setFlowNodes] = useState<EditorFlowNode[]>(() => computeBaseNodes())
  // 模型/选中变化或松手清覆盖（dragTick）后全量重算；拖动中的 tick 更新不经过这里
  useEffect(() => {
    setFlowNodes(computeBaseNodes())
  }, [computeBaseNodes, dragTick])

  const flowEdges = useMemo<DagFlowEdge[]>(() => {
    // 同阶段依赖走「下 → 上」短竖线，避免 smoothstep 为左右手柄绕一大圈
    const stageOf = new Map(nodes.map((node) => [node.id, node.stageId]))
    return edgePairs.map(({ source, target }) => {
      const id = `${source}->${target}`
      const sameStage = stageOf.has(source) && stageOf.get(source) === stageOf.get(target)
      return {
        ...makeDagEdge(id, source, target, sameStage),
        // 同阶段依赖用专用边组件直接连接上下卡片边缘，避免左右手柄绕行
        ...(sameStage ? { type: 'sameStage' as const } : null),
        selected: id === selectedEdgeId,
      }
    })
  }, [edgePairs, nodes, selectedEdgeId])

  /** 拖动覆盖：仅被拖节点换引用（data 保持），无变化返回原数组引用（同引用 setState React 跳过重渲染） */
  const applyDrag = (prev: EditorFlowNode[]): EditorFlowNode[] => {
    let changed = false
    const next = prev.map((n) => {
      const pos = dragPositions.current.get(n.id)
      if (!pos) return n
      if (n.position.x === pos.x && n.position.y === pos.y) return n
      changed = true
      return { ...n, position: pos }
    })
    return changed ? next : prev
  }

  // —— 拖动过程：只记覆盖位置并局部换引用，不改模型（坐标不变量由松手提交维持）
  const onNodesChange = (changes: NodeChange<EditorFlowNode>[]) => {
    const next = changes.find((change) => change.type === 'select' && change.selected)
    if (next?.type === 'select') select(next.id)
    else if (changes.some((change) => change.type === 'select' && change.id === selectedId)) setSelectedId(null)

    let touched = false
    for (const c of changes) {
      if (c.type === 'position' && c.position) {
        dragPositions.current.set(c.id, c.position)
        touched = true
      }
    }
    if (touched) setFlowNodes(applyDrag)
  }

  /** 松手：清空覆盖层并 bump——模型已变由 effect 全量重算，模型未变（弹回/拒绝）靠 dragTick 强制重算 */
  const endDrag = () => {
    dragPositions.current.clear()
    bumpDrag()
  }

  /** 松手提交（列节点）：按拖放后的 x 稳定重排列序，坐标随派生归一化；无位移返回 false */
  const commitStageDrop = (nodeId: string, draggedX: number | undefined): boolean =>
    apply((m) => {
      const layout = stageLayout(m.stages, m.nodes)
      const xs = new Map<string, number>()
      m.stages.forEach((s) =>
        xs.set(
          s.id,
          s.id === nodeId
            ? (draggedX ?? layout.get(s.id)?.x ?? 0)
            : (dragPositions.current.get(s.id)?.x ?? layout.get(s.id)?.x ?? 0),
        ),
      )
      const sorted = [...m.stages].sort((a, b) => (xs.get(a.id) ?? 0) - (xs.get(b.id) ?? 0))
      const changed = sorted.some((s, i) => s.id !== m.stages[i].id)
      return changed ? { ...m, stages: sorted } : m
    })

  /**
   * 松手提交（业务节点）：按落点绝对 x 找目标列 → 行吸附或跨列归列。
   * escape=落点在列外；blocked=移动后与既有连线方向冲突，拒绝提交（模型不动，弹回原位）
   */
  const commitNodeDrop = (node: {
    id: string
    parentId?: string | null
    position: XYPosition
  }): NodeDropResult => {
    const parentId = node.parentId
    if (!parentId) return 'escape'
    const layout = stageLayout(stages, nodes)
    const parentGeo = layout.get(parentId)
    if (!parentGeo) return 'escape'
    const absX = parentGeo.x + node.position.x
    const hit = stages.findIndex((s) => {
      const geo = layout.get(s.id)
      return !!geo && absX >= geo.x && absX < geo.x + geo.width
    })
    if (hit < 0) return 'escape'
    const target = stages[hit]
    // 阶段列统一 y=0，节点 position 相对阶段，可直接作为列内纵向槽位
    const localY = node.position.y
    let result: NodeDropResult = 'snap'
    apply((m) => {
      const next = { ...m, nodes: insertNodeAtRow(m.nodes, node.id, target.id, localY) }
      // 方向把关：搬移后任一边 from 列序 ≥ to 列序即违例，回滚本次提交
      if (firstEdgeDirectionViolation(next.stages, next.nodes, next.edgePairs)) {
        result = 'blocked'
        return m
      }
      result = target.id !== parentId ? 'move' : 'snap'
      return next
    })
    return result
  }

  const select = (id: string | null): void => {
    setSelectedId(id)
    setSelectedEdgeId(null)
  }

  const addStage = (name?: string): string => {
    const id = newStageId()
    const base = name?.trim() || `阶段 ${stages.length + 1}`
    const finalName = uniqueStageName(stages.map((s) => s.name), base)
    apply((m) => ({ ...m, stages: [...m.stages, { id, name: finalName }] }))
    return id
  }

  const renameStage = (id: string, name: string): boolean => {
    const trimmed = name.trim()
    if (!trimmed) return false
    // 改名后与其它列同名会在保存时按名合并成一列，直接拒绝
    if (stages.some((s) => s.id !== id && s.name === trimmed)) return false
    return apply((m) => ({
      ...m,
      stages: m.stages.map((s) => (s.id === id ? { ...s, name: trimmed } : s)),
    }))
  }

  const removeStage = (id: string): boolean => {
    if (nodes.some((n) => n.stageId === id)) return false
    return apply((m) => ({ ...m, stages: m.stages.filter((s) => s.id !== id) }))
  }

  const moveStage = (id: string, toIndex: number): void => {
    apply((m) => {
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
    apply((m) => ({ ...m, nodes: [...m.nodes, node] }))
    return node.id
  }

  /** 串行下游：右侧新建阶段列 + 新节点 + 连线（完整复制源节点 config，保留用户已改配置） */
  const addSerialDownstream = (sourceId: string): string | null => {
    const src = nodes.find((n) => n.id === sourceId)
    if (!src) return null
    const id = newStageId()
    const finalName = uniqueStageName(stages.map((s) => s.name), `阶段 ${stages.length + 1}`)
    const presetKey = typeof src.config.preset === 'string' ? src.config.preset : undefined
    const spec = presetKey ? specOfItemType(presetKey) ?? specOfNodeType(src.nodeType) : specOfNodeType(src.nodeType)
    if (!spec) return null
    const node: StagedNode = { ...makeNode(spec, id), config: structuredClone(src.config) }
    apply((m) => ({
      stages: [...m.stages, { id, name: finalName }],
      nodes: [...m.nodes, node],
      edgePairs: [...m.edgePairs, { source: sourceId, target: node.id }],
    }))
    return node.id
  }

  /** 并行兄弟：同列末尾 + 复制当前入边（完整复制源节点 config，保留用户已改配置） */
  const addParallelSibling = (sourceId: string): string | null => {
    const src = nodes.find((n) => n.id === sourceId)
    if (!src) return null
    const presetKey = typeof src.config.preset === 'string' ? src.config.preset : undefined
    const spec = presetKey ? specOfItemType(presetKey) ?? specOfNodeType(src.nodeType) : specOfNodeType(src.nodeType)
    if (!spec) return null
    const node: StagedNode = { ...makeNode(spec, src.stageId), config: structuredClone(src.config) }
    apply((m) => ({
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
    return apply((m) => ({ ...m, edgePairs: [...m.edgePairs, { source: sourceId, target: targetId }] }))
  }

  /** 属性面板回写：只更新目标节点的 config/超时，保持引用稳定 */
  const updateNode = (nodeId: string, patch: { config?: Record<string, unknown>; timeoutSeconds?: number | null }): void => {
    apply((m) => ({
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

  /** 删除单个节点及其关联连线（检查器底部「删除节点」入口） */
  const removeNode = (nodeId: string): void => {
    apply((m) => ({
      ...m,
      nodes: m.nodes.filter((n) => n.id !== nodeId),
      edgePairs: m.edgePairs.filter((e) => e.source !== nodeId && e.target !== nodeId),
    }))
    if (selectedId === nodeId) setSelectedId(null)
  }

  /** 写死部署目标：一次性纠正全部 argocd_deploy 节点，返回纠正数量与归一化后的模型 */
  const normalizeDeployTargets = (
    fixedAppName?: string,
    fixedEnvName?: string,
  ): { corrected: number; model: StageModel } => {
    let result: { corrected: number; model: StageModel } = { corrected: 0, model }
    apply((m) => {
      result = normalizeStageDeployTargets(m, fixedAppName, fixedEnvName)
      return result.model
    })
    return result
  }

  /** 属性面板换列：追加到目标列末尾；换列后与既有连线方向冲突时拒绝（返回 false，模型不动） */
  const assignToStage = (nodeId: string, stageId: string): boolean =>
    apply((m) => {
      const next = { ...m, nodes: insertNodeAtRow(m.nodes, nodeId, stageId, Number.MAX_SAFE_INTEGER) }
      if (firstEdgeDirectionViolation(next.stages, next.nodes, next.edgePairs)) return m
      return next
    })

  /** 节点重命名：同步更新 nodes 的 id 与 edgePairs 两端引用；非法/重名拒绝（返回 false） */
  const renameNode = (oldId: string, newId: string): boolean => {
    const id = newId.trim()
    if (id === oldId) return true
    if (!isValidNodeName(id, nodes.map((n) => n.id))) return false
    const ok = apply((m) => ({
      ...m,
      nodes: m.nodes.map((n) => (n.id === oldId ? { ...n, id } : n)),
      edgePairs: m.edgePairs.map((e) => ({
        source: e.source === oldId ? id : e.source,
        target: e.target === oldId ? id : e.target,
      })),
    }))
    if (ok && selectedId === oldId) setSelectedId(id)
    return ok
  }

  /** 自动排版：列内按依赖深度稳定重排（跨列顺序不变） */
  const reorderRowsByDeps = (): void => {
    apply((m) => ({ ...m, nodes: reorderRowsByDepth(m.nodes, m.edgePairs) }))
  }

  /** 加载（反序列化结果）：整体重置画布，同时清空撤销栈；编辑器可通过 autoSelectFirst: false 默认不自动展开面板 */
  const load = (
    m: StageModel,
    dirty = false,
    options?: { autoSelectFirst?: boolean },
  ): void => {
    dragPositions.current.clear()
    undoStack.current = []
    redoStack.current = []
    setModel(m)
    setDirty(dirty)
    const shouldSelect = options?.autoSelectFirst ?? true
    setSelectedId(shouldSelect ? (m.nodes[0]?.id ?? null) : null)
  }

  /** 保存成功后由外层调用：清除 dirty 标记（当前模型已是已保存状态） */
  const clearDirty = (): void => {
    setDirty(false)
  }

  const onEdgesChange: OnEdgesChange<DagFlowEdge> = (changes) => {
    const next = changes.find((change) => change.type === 'select' && change.selected)
    if (next?.type === 'select') setSelectedEdgeId(next.id)
    else if (changes.some((change) => change.type === 'select' && change.id === selectedEdgeId)) setSelectedEdgeId(null)
  }

  // React Flow 会同时删除节点及其连线，合成一次草稿操作以便整体撤销。
  const onDelete: OnDelete<EditorFlowNode, DagFlowEdge> = ({ nodes: deletedNodes, edges: deletedEdges }) => {
    const nodeIds = new Set(deletedNodes.map((node) => node.id))
    const edgeIds = new Set(deletedEdges.map((edge) => edge.id))
    apply((m) => ({
      ...m,
      nodes: m.nodes.filter((node) => !nodeIds.has(node.id)),
      edgePairs: m.edgePairs.filter(({ source, target }) => !nodeIds.has(source) && !nodeIds.has(target) && !edgeIds.has(`${source}->${target}`)),
    }))
    select(null)
  }

  const insertSerialAfterLayer = (colIdx: number, spec: TopologicalNodeSpec): string | null => {
    let createdId: string | null = null
    apply((m) => {
      const res = insertSerialAfterLayerModel(m, colIdx, spec)
      createdId = res.createdId
      return res.model
    })
    if (createdId) {
      setSelectedId(createdId)
      setSelectedEdgeId(null)
    }
    return createdId
  }

  const addParallelInLayer = (colIdx: number, spec: TopologicalNodeSpec): string | null => {
    let createdId: string | null = null
    apply((m) => {
      const res = addParallelInLayerModel(m, colIdx, spec)
      createdId = res.createdId
      return res.model
    })
    if (createdId) {
      setSelectedId(createdId)
      setSelectedEdgeId(null)
    }
    return createdId
  }

  const removeNodeBridging = (nodeId: string): void => {
    apply((m) => removeNodeBridgingDeps(m, nodeId))
    if (selectedId === nodeId) setSelectedId(null)
  }

  apiRef.current = {
    model,
    flowNodes,
    flowEdges,
    selectedId,
    dirty,
    canUndo,
    canRedo,
    select,
    load,
    clearDirty,
    undo,
    redo,
    addStage,
    renameStage,
    removeStage,
    moveStage,
    addNodeToStage,
    addSerialDownstream,
    addParallelSibling,
    insertSerialAfterLayer,
    addParallelInLayer,
    removeNodeBridging,
    assignToStage,
    renameNode,
    updateNode,
    removeNode,
    normalizeDeployTargets,
    connect,
    reorderRowsByDeps,
    commitStageDrop,
    commitNodeDrop,
    endDrag,
    onNodesChange,
    onEdgesChange,
    onDelete,
  }

  // 稳定壳：对象引用恒定 → context value 不随渲染变化，拖动 tick 不再广播全画布。
  // 状态字段走 getter（读取即实时），方法一次性箭头函数转发到最新快照。
  return useMemo<StagedFlowApi>(
    () => ({
      get model() {
        return apiRef.current!.model
      },
      get flowNodes() {
        return apiRef.current!.flowNodes
      },
      get flowEdges() {
        return apiRef.current!.flowEdges
      },
      get selectedId() {
        return apiRef.current!.selectedId
      },
      get dirty() {
        return apiRef.current!.dirty
      },
      get canUndo() {
        return apiRef.current!.canUndo
      },
      get canRedo() {
        return apiRef.current!.canRedo
      },
      select: (...args) => apiRef.current!.select(...args),
      load: (...args) => apiRef.current!.load(...args),
      clearDirty: () => apiRef.current!.clearDirty(),
      undo: () => apiRef.current!.undo(),
      redo: () => apiRef.current!.redo(),
      addStage: (...args) => apiRef.current!.addStage(...args),
      renameStage: (...args) => apiRef.current!.renameStage(...args),
      removeStage: (...args) => apiRef.current!.removeStage(...args),
      moveStage: (...args) => apiRef.current!.moveStage(...args),
      addNodeToStage: (...args) => apiRef.current!.addNodeToStage(...args),
      addSerialDownstream: (...args) => apiRef.current!.addSerialDownstream(...args),
      addParallelSibling: (...args) => apiRef.current!.addParallelSibling(...args),
      insertSerialAfterLayer: (...args) => apiRef.current!.insertSerialAfterLayer(...args),
      addParallelInLayer: (...args) => apiRef.current!.addParallelInLayer(...args),
      removeNodeBridging: (...args) => apiRef.current!.removeNodeBridging(...args),
      assignToStage: (...args) => apiRef.current!.assignToStage(...args),
      normalizeDeployTargets: (...args) => apiRef.current!.normalizeDeployTargets(...args),
      renameNode: (...args) => apiRef.current!.renameNode(...args),
      updateNode: (...args) => apiRef.current!.updateNode(...args),
      removeNode: (...args) => apiRef.current!.removeNode(...args),
      connect: (...args) => apiRef.current!.connect(...args),
      reorderRowsByDeps: () => apiRef.current!.reorderRowsByDeps(),
      commitStageDrop: (...args) => apiRef.current!.commitStageDrop(...args),
      commitNodeDrop: (...args) => apiRef.current!.commitNodeDrop(...args),
      endDrag: () => apiRef.current!.endDrag(),
      onNodesChange: (...args) => apiRef.current!.onNodesChange(...args),
      onEdgesChange: (...args) => apiRef.current!.onEdgesChange(...args),
      onDelete: (...args) => apiRef.current!.onDelete(...args),
    }),
    [],
  )
}

export const StagedFlowContext = createContext<StagedFlowApi | null>(null)

/** S8：控制 DAG 编排器是否允许新增实验性 ssh_deploy 节点（历史节点只读/可编辑不受影响） */
export const SSHDeployFeatureContext = createContext<boolean>(false)

/** 节点配置校验问题映射（node_name → 问题列表），供 CanvasNode 在画布卡片上直接高亮告警 */
export const NodeIssuesContext = createContext<Map<string, string[]>>(new Map())

/** 画布子组件（StageNode/CanvasNode）取泳道操作；无 Provider 时返回 null（复用场景安全降级） */
export function useOptionalStagedFlow(): StagedFlowApi | null {
  return useContext(StagedFlowContext)
}
