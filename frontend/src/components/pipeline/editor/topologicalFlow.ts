import { nextNodeName, specOfItemType, specOfNodeType } from '../dagMeta'
import type { StageModel, StagedNode } from './stageModel'
import type { PipelineNodeType } from '../../../types/pipeline'

export interface TopologicalNodeSpec {
  type: PipelineNodeType
  prefix?: string
  defaultConfig?: Record<string, unknown>
  presetKey?: string
}

/**
 * 按 depends_on（edgePairs）计算节点的拓扑层级（深度 0, 1, 2...）：
 * - 无上游依赖的节点在第 0 列；
 * - 有上游依赖的节点位于 max(上游深度) + 1 列；
 * - 成环时安全防递归溢出。
 */
export function computeTopologicalLayers<T extends { id: string }>(
  nodes: T[],
  edgePairs: Array<{ source: string; target: string }>,
): T[][] {
  if (nodes.length === 0) return []
  const byId = new Map(nodes.map((n) => [n.id, n]))
  const depsOf = new Map<string, string[]>()
  for (const n of nodes) depsOf.set(n.id, [])
  for (const { source, target } of edgePairs) {
    if (byId.has(source) && byId.has(target) && source !== target) {
      const list = depsOf.get(target)!
      if (!list.includes(source)) list.push(source)
    }
  }

  const depth = new Map<string, number>()
  const resolveDepth = (id: string, visiting: Set<string>): number => {
    const cached = depth.get(id)
    if (cached !== undefined) return cached
    if (visiting.has(id)) return 0
    visiting.add(id)
    const deps = depsOf.get(id) ?? []
    let d = 0
    for (const dep of deps) {
      d = Math.max(d, resolveDepth(dep, visiting) + 1)
    }
    visiting.delete(id)
    depth.set(id, d)
    return d
  }

  for (const n of nodes) resolveDepth(n.id, new Set())

  const cols: T[][] = []
  for (const n of nodes) {
    const col = depth.get(n.id) ?? 0
    if (!cols[col]) cols[col] = []
    cols[col].push(n)
  }
  return cols.filter((c) => c && c.length > 0)
}

function buildSpec(spec: TopologicalNodeSpec) {
  const base = spec.presetKey ? specOfItemType(spec.presetKey) : null
  const fallback = specOfNodeType(spec.type)
  return {
    type: base?.type ?? spec.type,
    prefix: spec.prefix ?? base?.prefix ?? fallback.prefix,
    defaultConfig: { ...(base?.defaultConfig ?? fallback.defaultConfig), ...(spec.defaultConfig ?? {}) },
  }
}

/**
 * 将模型的 stages 重建为与当前拓扑层级 1:1 对应的「步骤 1 / 步骤 2 ...」，
 * 保证保存给后端的 stage_name 与 position_x/y 永远与横向流一致。
 */
export function syncModelToTopologicalStages(model: StageModel): StageModel {
  const layers = computeTopologicalLayers(model.nodes, model.edgePairs)
  if (layers.length === 0) {
    return { stages: [], nodes: [], edgePairs: [] }
  }
  const stages = layers.map((_, idx) => ({
    id: `stage-step-${idx + 1}`,
    name: `步骤 ${idx + 1}`,
  }))
  const stageOfNode = new Map<string, string>()
  layers.forEach((col, idx) => {
    const sid = stages[idx].id
    for (const n of col) stageOfNode.set(n.id, sid)
  })
  const nodes: StagedNode[] = layers.flatMap((col, idx) =>
    col.map((n) => ({
      ...n,
      stageId: stageOfNode.get(n.id) ?? stages[idx].id,
    })),
  )
  return { stages, nodes, edgePairs: model.edgePairs }
}

/**
 * 在拓扑第 colIdx 列之后插入一个串行节点（colIdx < 0 或空模型时作为首个根节点插入）：
 * - 新节点依赖 prevCol 所有节点；
 * - nextCol 中原依赖 prevCol 的节点自动改接依赖新节点，保持链路连续。
 */
export function insertSerialAfterLayer(
  model: StageModel,
  colIdx: number,
  spec: TopologicalNodeSpec,
): { model: StageModel; createdId: string } {
  const resolved = buildSpec(spec)
  const createdId = nextNodeName(
    model.nodes.map((n) => n.id),
    resolved.prefix,
  )
  const layers = computeTopologicalLayers(model.nodes, model.edgePairs)
  const prevCol = colIdx >= 0 && colIdx < layers.length ? layers[colIdx] : []
  const nextCol = colIdx >= 0 && colIdx + 1 < layers.length ? layers[colIdx + 1] : []

  const newNode: StagedNode = {
    id: createdId,
    nodeType: resolved.type,
    stageId: model.stages[0]?.id ?? 'stage-step-1',
    config: resolved.defaultConfig,
    timeoutSeconds: null,
  }

  const prevIds = new Set(prevCol.map((n) => n.id))
  const nextIds = new Set(nextCol.map((n) => n.id))

  // 重新接管 prevCol -> nextCol 的边：改为 prevCol -> createdId -> nextCol
  const nextEdges: Array<{ source: string; target: string }> = []
  const rewiredNextTargets = new Set<string>()
  for (const edge of model.edgePairs) {
    if (prevIds.has(edge.source) && nextIds.has(edge.target)) {
      rewiredNextTargets.add(edge.target)
      continue
    }
    nextEdges.push(edge)
  }
  for (const prev of prevCol) {
    nextEdges.push({ source: prev.id, target: createdId })
  }
  for (const target of rewiredNextTargets) {
    nextEdges.push({ source: createdId, target })
  }

  const synced = syncModelToTopologicalStages({
    stages: model.stages,
    nodes: [...model.nodes, newNode],
    edgePairs: nextEdges,
  })
  return { model: synced, createdId }
}

/**
 * 在拓扑第 colIdx 列新增一个并行任务节点：
 * - 复制该列首个节点的上游依赖，使其自然落在同一拓扑列并行执行；
 * - 若下一列有汇聚依赖当前列节点的下游，也一并接上新节点，形成工整的菱形并行汇合。
 */
export function addParallelInLayer(
  model: StageModel,
  colIdx: number,
  spec: TopologicalNodeSpec,
): { model: StageModel; createdId: string } {
  const layers = computeTopologicalLayers(model.nodes, model.edgePairs)
  if (colIdx < 0 || colIdx >= layers.length) {
    return insertSerialAfterLayer(model, layers.length - 1, spec)
  }
  const resolved = buildSpec(spec)
  const createdId = nextNodeName(
    model.nodes.map((n) => n.id),
    resolved.prefix,
  )
  const col = layers[colIdx]
  const refNode = col[0]
  const colIds = new Set(col.map((n) => n.id))

  const upstreamSources = model.edgePairs
    .filter((e) => e.target === refNode.id)
    .map((e) => e.source)

  // 找到直接依赖本列中任一节点的下游节点，便于自动汇聚
  const downstreamTargets = new Set<string>()
  for (const e of model.edgePairs) {
    if (colIds.has(e.source) && !colIds.has(e.target)) {
      downstreamTargets.add(e.target)
    }
  }

  const newNode: StagedNode = {
    id: createdId,
    nodeType: resolved.type,
    stageId: refNode.stageId,
    config: resolved.defaultConfig,
    timeoutSeconds: null,
  }

  const nextEdges = [...model.edgePairs]
  for (const src of upstreamSources) {
    nextEdges.push({ source: src, target: createdId })
  }
  for (const tgt of downstreamTargets) {
    nextEdges.push({ source: createdId, target: tgt })
  }

  const synced = syncModelToTopologicalStages({
    stages: model.stages,
    nodes: [...model.nodes, newNode],
    edgePairs: nextEdges,
  })
  return { model: synced, createdId }
}

/**
 * 删除节点并自动桥接上下游依赖（upstream → downstream），
 * 避免删掉中间某个步骤（如 test-1）导致整条流水线断链。
 */
export function removeNodeBridgingDeps(model: StageModel, nodeId: string): StageModel {
  if (!model.nodes.some((n) => n.id === nodeId)) return model
  const upstream = model.edgePairs.filter((e) => e.target === nodeId).map((e) => e.source)
  const downstream = model.edgePairs.filter((e) => e.source === nodeId).map((e) => e.target)

  const keptEdges = model.edgePairs.filter((e) => e.source !== nodeId && e.target !== nodeId)
  const edgeKey = (s: string, t: string) => `${s}\u0000${t}`
  const seen = new Set(keptEdges.map((e) => edgeKey(e.source, e.target)))

  for (const u of upstream) {
    for (const d of downstream) {
      if (u === d) continue
      const k = edgeKey(u, d)
      if (!seen.has(k)) {
        seen.add(k)
        keptEdges.push({ source: u, target: d })
      }
    }
  }

  return syncModelToTopologicalStages({
    stages: model.stages,
    nodes: model.nodes.filter((n) => n.id !== nodeId),
    edgePairs: keptEdges,
  })
}
