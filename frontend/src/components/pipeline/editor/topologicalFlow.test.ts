import { describe, expect, it } from 'vitest'
import {
  addParallelInLayer,
  computeTopologicalLayers,
  insertSerialAfterLayer,
  removeNodeBridgingDeps,
  syncModelToTopologicalStages,
} from './topologicalFlow'
import type { StageModel } from './stageModel'

function makeModel(
  nodes: Array<{ id: string; nodeType?: StageModel['nodes'][number]['nodeType']; stageId?: string; config?: Record<string, unknown> }>,
  edgePairs: Array<{ source: string; target: string }> = [],
): StageModel {
  return {
    stages: [{ id: 's-1', name: '默认阶段' }],
    nodes: nodes.map((n) => ({
      id: n.id,
      nodeType: n.nodeType ?? 'shell',
      stageId: n.stageId ?? 's-1',
      config: n.config ?? {},
      timeoutSeconds: null,
    })),
    edgePairs,
  }
}

describe('topologicalFlow 拓扑编排运算', () => {
  it('computeTopologicalLayers: 串行链自然按依赖深度拆分为横向多列', () => {
    const layers = computeTopologicalLayers(
      [{ id: 'clone-1' }, { id: 'test-1' }, { id: 'build-1' }, { id: 'deploy-1' }],
      [
        { source: 'clone-1', target: 'test-1' },
        { source: 'test-1', target: 'build-1' },
        { source: 'build-1', target: 'deploy-1' },
      ],
    )
    expect(layers.map((col) => col.map((n) => n.id))).toEqual([
      ['clone-1'],
      ['test-1'],
      ['build-1'],
      ['deploy-1'],
    ])
  })

  it('computeTopologicalLayers: 菱形并行分支落在同一列，汇合节点位于下一列', () => {
    const layers = computeTopologicalLayers(
      [{ id: 'clone-1' }, { id: 'test-1' }, { id: 'lint-1' }, { id: 'build-1' }],
      [
        { source: 'clone-1', target: 'test-1' },
        { source: 'clone-1', target: 'lint-1' },
        { source: 'test-1', target: 'build-1' },
        { source: 'lint-1', target: 'build-1' },
      ],
    )
    expect(layers.map((col) => col.map((n) => n.id))).toEqual([
      ['clone-1'],
      ['test-1', 'lint-1'],
      ['build-1'],
    ])
  })

  it('computeTopologicalLayers: 出现环时安全终止且不丢节点', () => {
    const layers = computeTopologicalLayers(
      [{ id: 'a' }, { id: 'b' }],
      [
        { source: 'a', target: 'b' },
        { source: 'b', target: 'a' },
      ],
    )
    expect(layers.flat().map((n) => n.id).sort()).toEqual(['a', 'b'])
  })

  it('insertSerialAfterLayer: 空画布插入首个节点，中间插入自动改接 prev -> new -> next', () => {
    const empty: StageModel = { stages: [], nodes: [], edgePairs: [] }
    const first = insertSerialAfterLayer(empty, -1, { type: 'git_clone', presetKey: 'git_clone' })
    expect(first.createdId).toBe('clone-1')
    expect(first.model.nodes.map((n) => n.id)).toEqual(['clone-1'])
    expect(first.model.stages.map((s) => s.name)).toEqual(['步骤 1'])

    const second = insertSerialAfterLayer(first.model, 0, { type: 'buildkit', presetKey: 'buildkit' })
    expect(second.createdId).toBe('buildkit-1')
    expect(second.model.edgePairs).toEqual([{ source: 'clone-1', target: 'buildkit-1' }])

    // 在第 0 列（clone-1）后插入 shell 节点：自动改接 clone-1 -> shell-1 -> buildkit-1
    const mid = insertSerialAfterLayer(second.model, 0, { type: 'shell', presetKey: 'shell' })
    expect(mid.createdId).toBe('shell-1')
    expect(mid.model.edgePairs).toEqual([
      { source: 'clone-1', target: 'shell-1' },
      { source: 'shell-1', target: 'buildkit-1' },
    ])
    const layers = computeTopologicalLayers(mid.model.nodes, mid.model.edgePairs)
    expect(layers.map((col) => col.map((n) => n.id))).toEqual([['clone-1'], ['shell-1'], ['buildkit-1']])
    expect(mid.model.stages.map((s) => s.name)).toEqual(['步骤 1', '步骤 2', '步骤 3'])
  })

  it('addParallelInLayer: 复制上游依赖并自动汇合到下游，形成并行列', () => {
    const base = makeModel(
      [{ id: 'clone-1' }, { id: 'test-1' }, { id: 'build-1' }],
      [
        { source: 'clone-1', target: 'test-1' },
        { source: 'test-1', target: 'build-1' },
      ],
    )
    const { model, createdId } = addParallelInLayer(base, 1, { type: 'shell', presetKey: 'lint' })
    expect(createdId).toBe('lint-1')
    const layers = computeTopologicalLayers(model.nodes, model.edgePairs)
    expect(layers.map((col) => col.map((n) => n.id))).toEqual([
      ['clone-1'],
      ['test-1', 'lint-1'],
      ['build-1'],
    ])
    expect(model.edgePairs).toContainEqual({ source: 'clone-1', target: 'lint-1' })
    expect(model.edgePairs).toContainEqual({ source: 'lint-1', target: 'build-1' })
  })

  it('removeNodeBridgingDeps: 删除中间节点自动桥接上下游，不产生断链或重复边', () => {
    const base = makeModel(
      [{ id: 'clone-1' }, { id: 'test-1' }, { id: 'build-1' }],
      [
        { source: 'clone-1', target: 'test-1' },
        { source: 'test-1', target: 'build-1' },
      ],
    )
    const next = removeNodeBridgingDeps(base, 'test-1')
    expect(next.nodes.map((n) => n.id)).toEqual(['clone-1', 'build-1'])
    expect(next.edgePairs).toEqual([{ source: 'clone-1', target: 'build-1' }])
    expect(next.stages.map((s) => s.name)).toEqual(['步骤 1', '步骤 2'])
  })

  it('syncModelToTopologicalStages: 为各拓扑列生成连续的 步骤 1..N', () => {
    const base = makeModel(
      [{ id: 'a' }, { id: 'b' }, { id: 'c' }],
      [
        { source: 'a', target: 'b' },
        { source: 'a', target: 'c' },
      ],
    )
    const synced = syncModelToTopologicalStages(base)
    expect(synced.stages.map((s) => s.name)).toEqual(['步骤 1', '步骤 2'])
    const byId = new Map(synced.nodes.map((n) => [n.id, n.stageId]))
    expect(byId.get('a')).toBe('stage-step-1')
    expect(byId.get('b')).toBe('stage-step-2')
    expect(byId.get('c')).toBe('stage-step-2')
  })
})
