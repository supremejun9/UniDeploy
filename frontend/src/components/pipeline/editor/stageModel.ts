import type { PipelineNodeDef, PipelineNodeType } from '../../../types/pipeline'
import { NODE_HEIGHT, NODE_WIDTH } from '../dagMeta'

/** 泳道布局常量：列/行几何由这里唯一派生，画布坐标是派生产物而非自由值 */
export const DEFAULT_STAGE_NAME = '默认阶段'
export const STAGE_PAD_X = 20
export const STAGE_COL_GAP = 48
export const STAGE_HEADER_H = 44
export const STAGE_ROW_GAP = 32
export const STAGE_ADD_SLOT_H = 56
export const STAGE_BOTTOM_PAD = 16
export const COL_WIDTH = NODE_WIDTH + STAGE_PAD_X * 2

/** 泳道阶段：数组顺序即列顺序（画布唯一事实源） */
export interface Stage {
  id: string
  name: string
}

/** 业务节点的编排态：与 React Flow 坐标解耦，坐标由 toFlowNodes 派生 */
export interface StagedNode {
  /** = node_name，后端 depends_on 以节点名关联 */
  id: string
  nodeType: PipelineNodeType
  config: Record<string, unknown>
  timeoutSeconds: number | null
  stageId: string
}

/** 依赖边对：source=上游节点名，target=下游节点名 */
export interface EdgePair {
  source: string
  target: string
}

/** 泳道编排模型（编辑器的持久化中间形态，可序列化/反序列化往返） */
export interface StageModel {
  stages: Stage[]
  nodes: StagedNode[]
  edgePairs: EdgePair[]
}

/** 保存请求体的节点项（与后端 SaveNodesInput 对齐） */
export interface SaveNodeInput {
  node_name: string
  node_type: PipelineNodeType
  config: Record<string, unknown>
  depends_on: string[]
  timeout_seconds: number | null
  position_x: number
  position_y: number
}

/** 列几何：列 x 由列序决定 */
export function xOfStage(index: number): number {
  return index * (COL_WIDTH + STAGE_COL_GAP)
}

/** 列内行 y（局部坐标）：列头之下按行号等距排列 */
export function localYOfRow(row: number): number {
  return STAGE_HEADER_H + row * (NODE_HEIGHT + STAGE_ROW_GAP)
}

/** 阶段框高度：列头 + 行数 + 底部「添加节点」占位区 */
export function stageHeight(childCount: number): number {
  return STAGE_HEADER_H + childCount * (NODE_HEIGHT + STAGE_ROW_GAP) + STAGE_ADD_SLOT_H + STAGE_BOTTOM_PAD
}

/** 读取 config 里的阶段名：缺失/空白回退「默认阶段」（旧数据兼容） */
export function stageNameOfConfig(config: Record<string, unknown> | null | undefined): string {
  const raw = config?.stage_name
  if (typeof raw === 'string' && raw.trim() !== '') return raw.trim()
  return DEFAULT_STAGE_NAME
}

/**
 * 反序列化：后端节点定义 → 泳道编排模型。
 * - 按 config.stage_name 聚合节点（同名即同列），缺失归「默认阶段」；
 * - 列顺序按列内最小 position_x 升序恢复，无坐标的列按首次出现序稳定排后；
 * - 行顺序按列内 position_y 升序恢复，无 y 的节点按出现序稳定排后；
 * - depends_on 还原为边对（指向已不存在节点的脏边丢弃）。
 */
export function loadStageModel(defs: PipelineNodeDef[]): StageModel {
  const stages: Stage[] = []
  const byName = new Map<string, Stage>()
  const ensureStage = (raw: unknown): Stage => {
    const name = stageNameOfConfig({ stage_name: raw } as Record<string, unknown>)
    let stage = byName.get(name)
    if (!stage) {
      stage = { id: `stage-${stages.length + 1}`, name }
      byName.set(name, stage)
      stages.push(stage)
    }
    return stage
  }

  const entries = defs.map((d) => {
    const stage = ensureStage(d.config?.stage_name)
    const node: StagedNode = {
      id: d.node_name,
      nodeType: d.node_type,
      config: d.config ?? {},
      timeoutSeconds: d.timeout_seconds ?? null,
      stageId: stage.id,
    }
    return { node, x: d.position_x ?? null, y: d.position_y ?? null }
  })

  // 列序：列内最小 x；无坐标 = Infinity，稳定排序保持首次出现序
  const minXOf = new Map<string, number>()
  for (const e of entries) {
    if (e.x == null) continue
    minXOf.set(e.node.stageId, Math.min(minXOf.get(e.node.stageId) ?? Infinity, e.x))
  }
  const sortedStages = [...stages].sort(
    (a, b) => (minXOf.get(a.id) ?? Infinity) - (minXOf.get(b.id) ?? Infinity),
  )

  // 行序：同列内按 y 升序，无 y = Infinity，稳定排序保持出现序
  const nodes: StagedNode[] = sortedStages.flatMap((stage) =>
    entries
      .filter((e) => e.node.stageId === stage.id)
      .sort((a, b) => (a.y ?? Infinity) - (b.y ?? Infinity))
      .map((e) => e.node),
  )

  const names = new Set(defs.map((d) => d.node_name))
  const edgePairs: EdgePair[] = defs.flatMap((d) =>
    (d.depends_on ?? [])
      .filter((dep) => dep !== d.node_name && names.has(dep))
      .map((dep) => ({ source: dep, target: d.node_name })),
  )

  return { stages: sortedStages, nodes, edgePairs }
}

/**
 * 写死部署目标：从应用环境页签进入时，所有 argocd_deploy 节点只能指向当前应用/环境。
 * 纯函数，供加载、固定环境解析完成、保存前三个边界复用；已一致时不改引用。
 */
export function normalizeDeployTargets(
  model: StageModel,
  fixedAppName?: string,
  fixedEnvName?: string,
): { model: StageModel; corrected: number } {
  if (!fixedAppName && !fixedEnvName) return { model, corrected: 0 }
  let corrected = 0
  const nodes = model.nodes.map((node) => {
    if (node.nodeType !== 'argocd_deploy') return node
    const config = node.config ?? {}
    const patch: Record<string, unknown> = {}
    if (fixedAppName && config.app_name !== fixedAppName) patch.app_name = fixedAppName
    if (fixedEnvName && config.env_name !== fixedEnvName) patch.env_name = fixedEnvName
    if (Object.keys(patch).length === 0) return node
    corrected += 1
    return { ...node, config: { ...config, ...patch } }
  })
  return corrected > 0 ? { model: { ...model, nodes }, corrected } : { model, corrected: 0 }
}

/**
 * 序列化：泳道模型 → 保存请求体。
 * - 列名快照写进 config.stage_name；列序 → position_x，行序 → position_y；
 * - depends_on 由边对推导；
 * - 空阶段没有持久化载体（方案 A 无阶段表），跳过并在 droppedStages 中报告。
 */
export function toSavePayload(
  model: Pick<StageModel, 'stages' | 'nodes' | 'edgePairs'>,
): { nodes: SaveNodeInput[]; droppedStages: string[] } {
  const payload: SaveNodeInput[] = []
  const droppedStages: string[] = []
  model.stages.forEach((stage, stageIndex) => {
    const rows = model.nodes.filter((n) => n.stageId === stage.id)
    if (rows.length === 0) {
      droppedStages.push(stage.name)
      return
    }
    rows.forEach((node, rowIndex) => {
      payload.push({
        node_name: node.id,
        node_type: node.nodeType,
        config: { ...node.config, stage_name: stage.name },
        depends_on: model.edgePairs.filter((e) => e.target === node.id).map((e) => e.source),
        timeout_seconds: node.timeoutSeconds,
        position_x: xOfStage(stageIndex),
        position_y: localYOfRow(rowIndex),
      })
    })
  })
  return { nodes: payload, droppedStages }
}

/** 把业务节点按松手局部 y 吸附到目标列的行槽：移除后按 y 推导行号插入（同列=行重排，跨列=归列） */
export function insertNodeAtRow(
  nodes: StagedNode[],
  nodeId: string,
  stageId: string,
  localY: number,
): StagedNode[] {
  const moved = nodes.find((n) => n.id === nodeId)
  if (!moved) return nodes
  const rest = nodes.filter((n) => n.id !== nodeId)
  const stageNodes = rest.filter((n) => n.stageId === stageId)
  const raw = Math.round((localY - STAGE_HEADER_H) / (NODE_HEIGHT + STAGE_ROW_GAP))
  const row = Math.max(0, Math.min(raw, stageNodes.length))
  const withMoved: StagedNode = { ...moved, stageId }
  let inserted = false
  const out: StagedNode[] = []
  for (const n of rest) {
    if (n.stageId === stageId && stageNodes.indexOf(n) === row) {
      out.push(withMoved)
      inserted = true
    }
    out.push(n)
  }
  if (!inserted) out.push(withMoved)
  return out
}

/**
 * 连线校验（泳道语义）：依赖只允许自左向右跨列。
 * 返回错误码；null 表示允许。
 */
export function checkStageConnection(
  stages: Stage[],
  nodes: StagedNode[],
  sourceId: string,
  targetId: string,
): 'self' | 'same_stage' | 'right_to_left' | null {
  if (sourceId === targetId) return 'self'
  const indexOf = (id: string) => {
    const node = nodes.find((n) => n.id === id)
    return node ? stages.findIndex((s) => s.id === node.stageId) : -1
  }
  const si = indexOf(sourceId)
  const ti = indexOf(targetId)
  if (si < 0 || ti < 0) return 'self'
  if (si === ti) return 'same_stage'
  if (si > ti) return 'right_to_left'
  return null
}

/**
 * 全量边方向校验（搬移/换列后把关）：要求每条边 from 列序 < to 列序（跨多列合法）。
 * 返回第一条违例边；null 表示全部合法。搬移提交前调用，违例即拒绝提交。
 */
export function firstEdgeDirectionViolation(
  stages: Stage[],
  nodes: StagedNode[],
  edgePairs: EdgePair[],
): EdgePair | null {
  const colOf = new Map(nodes.map((n) => [n.id, stages.findIndex((s) => s.id === n.stageId)]))
  for (const e of edgePairs) {
    const si = colOf.get(e.source)
    const ti = colOf.get(e.target)
    if (si == null || ti == null || si < 0 || ti < 0) continue
    if (si >= ti) return e
  }
  return null
}

/** 节点名白名单（与后端 pipeline_dag_nodes.go nodeNamePattern 一致） */
export const NODE_NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/

/** 节点名校验：非空 + 白名单字符集 + 不与其它节点重名 */
export function isValidNodeName(name: string, otherNames: string[]): boolean {
  const trimmed = name.trim()
  if (!trimmed || !NODE_NAME_PATTERN.test(trimmed)) return false
  return !otherNames.includes(trimmed)
}

/**
 * 列内拓扑排序（自动排版）：同阶段内按依赖深度升序稳定重排，
 * 跨列顺序不变。脏依赖（指向未知节点）与环不参与深度计算。
 */
export function reorderRowsByDepth(nodes: StagedNode[], edgePairs: EdgePair[]): StagedNode[] {
  const known = new Set(nodes.map((n) => n.id))
  const depsOf = (id: string) =>
    edgePairs.filter((e) => e.target === id).map((e) => e.source).filter((s) => known.has(s))
  const depth = new Map<string, number>()
  const visiting = new Set<string>()
  const depthOf = (id: string): number => {
    const memo = depth.get(id)
    if (memo != null) return memo
    if (visiting.has(id)) return 0
    visiting.add(id)
    const deps = depsOf(id)
    const d = deps.length === 0 ? 0 : 1 + Math.max(...deps.map(depthOf))
    visiting.delete(id)
    depth.set(id, d)
    return d
  }
  return nodes.map((n) => ({ node: n, d: depthOf(n.id) }))
    .sort((a, b) => a.d - b.d)
    .map((e) => e.node)
}

/** 阶段名防撞：同名阶段保存后会按名合并成一列，新列名必须在现有名中去重 */
export function uniqueStageName(existing: string[], base: string): string {
  if (!existing.includes(base)) return base
  let i = 2
  while (existing.includes(`${base} ${i}`)) i += 1
  return `${base} ${i}`
}
