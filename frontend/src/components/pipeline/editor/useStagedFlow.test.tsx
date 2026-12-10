import { describe, expect, it } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import type { NodeChange } from '@xyflow/react'
import { useStagedFlow } from './useStagedFlow'
import { COL_WIDTH, STAGE_COL_GAP, STAGE_PAD_X, loadStageModel, localYOfRow } from './stageModel'
import type { EditorFlowNode } from './types'
import type { PipelineNodeDef } from '../../../types/pipeline'

function def(partial: Partial<PipelineNodeDef>): PipelineNodeDef {
  return {
    id: 'node-id',
    pipeline_id: 'pipe-1',
    node_name: 'shell-1',
    node_type: 'shell',
    config: {},
    depends_on: [],
    timeout_seconds: null,
    position_x: 0,
    position_y: 0,
    created_at: '',
    updated_at: '',
    ...partial,
  }
}

/** 两列模型：a-1(源) → c-1(部署)，手工补中间空「构建」列供搬移 */
function loadTwoColumns() {
  const model = loadStageModel([
    def({ node_name: 'a-1', config: { stage_name: '源' }, position_x: 0 }),
    def({ node_name: 'c-1', config: { stage_name: '部署' }, position_x: 600, depends_on: ['a-1'] }),
  ])
  model.stages.splice(1, 0, { id: 'stage-build', name: '构建' })
  return model
}

/** 三列模型：源/构建/部署，仅一条边 b-1(构建) → c-1(部署) */
function loadThreeColumns() {
  return loadStageModel([
    def({ node_name: 'a-1', config: { stage_name: '源' }, position_x: 0 }),
    def({ node_name: 'b-1', config: { stage_name: '构建' }, position_x: 300 }),
    def({ node_name: 'c-1', config: { stage_name: '部署' }, position_x: 600, depends_on: ['b-1'] }),
  ])
}

describe('useStagedFlow 泳道状态中枢', () => {
  it('commitNodeDrop：跨列合法返回 move 并落列，同列返回 snap，列外返回 escape', () => {
    const { result } = renderHook(() => useStagedFlow())
    act(() => result.current.load(loadTwoColumns()))
    const stageOf = (name: string) => result.current.model.stages.find((s) => s.name === name)!.id
    // a-1 从「源」列拖到「构建」列（松手局部 x = 一整列跨度）：a-1→c-1 仍自左向右，合法 move
    act(() => {
      expect(result.current.commitNodeDrop({ id: 'a-1', parentId: stageOf('源'), position: { x: COL_WIDTH + STAGE_COL_GAP, y: 0 } })).toBe('move')
    })
    expect(result.current.model.nodes.find((n) => n.id === 'a-1')!.stageId).toBe(stageOf('构建'))
    // 原地松手（parentId 即命中列）→ snap
    act(() => {
      expect(result.current.commitNodeDrop({ id: 'a-1', parentId: stageOf('构建'), position: { x: 20, y: 0 } })).toBe('snap')
    })
    // 无 parentId（列外）→ escape
    act(() => {
      expect(result.current.commitNodeDrop({ id: 'c-1', parentId: null, position: { x: 0, y: 0 } })).toBe('escape')
    })
  })

  it('commitNodeDrop：搬移后与既有连线方向冲突返回 blocked，模型回滚', () => {
    const { result } = renderHook(() => useStagedFlow())
    act(() => result.current.load(loadThreeColumns()))
    const before = result.current.model
    const stageOf = (name: string) => result.current.model.stages.find((s) => s.name === name)!.id
    // c-1（有入边 b-1→c-1）从「部署」拖回「源」列 → 跨阶段边变右到左，违例拒绝
    act(() => {
      expect(result.current.commitNodeDrop({ id: 'c-1', parentId: stageOf('源'), position: { x: 20, y: 0 } })).toBe('blocked')
    })
    expect(result.current.model).toEqual(before)
    expect(result.current.model.nodes.find((n) => n.id === 'c-1')!.stageId).toBe(stageOf('部署'))
  })

  it('assignToStage：换列违例拒绝（返回 false 且模型不变），合法返回 true', () => {
    const { result } = renderHook(() => useStagedFlow())
    act(() => result.current.load(loadThreeColumns()))
    const before = result.current.model
    const stageSource = result.current.model.stages.find((s) => s.name === '源')!.id
    const stageBuild = result.current.model.stages.find((s) => s.name === '构建')!.id
    // c-1 换到「源」列 → b-1(构建)→c-1(源) 变右到左，违例
    act(() => {
      expect(result.current.assignToStage('c-1', stageSource)).toBe(false)
    })
    expect(result.current.model).toEqual(before)
    // a-1 无任何边，换列合法
    act(() => {
      expect(result.current.assignToStage('a-1', stageBuild)).toBe(true)
    })
    expect(result.current.model.nodes.find((n) => n.id === 'a-1')!.stageId).toBe(stageBuild)
  })

  it('renameNode：同步 edgePairs 两端引用；非法名/重名拒绝；选中态跟随', () => {
    const { result } = renderHook(() => useStagedFlow())
    act(() => result.current.load(loadThreeColumns()))
    act(() => {
      expect(result.current.renameNode('b-1', 'build.step-1')).toBe(true)
    })
    expect(result.current.model.nodes.map((n) => n.id)).toContain('build.step-1')
    expect(result.current.model.edgePairs).toEqual([{ source: 'build.step-1', target: 'c-1' }])
    // 重名拒绝
    act(() => {
      expect(result.current.renameNode('build.step-1', 'a-1')).toBe(false)
    })
    // 非法字符拒绝
    act(() => {
      expect(result.current.renameNode('build.step-1', 'bad name!')).toBe(false)
    })
    // 选中态跟随改名
    act(() => result.current.select('c-1'))
    act(() => {
      expect(result.current.renameNode('c-1', 'deploy-1')).toBe(true)
    })
    expect(result.current.selectedId).toBe('deploy-1')
  })

  it('undo/redo：快照栈回退与恢复，redo 侧新操作清空，栈深 50 封顶', () => {
    const { result } = renderHook(() => useStagedFlow())
    act(() => result.current.load(loadThreeColumns()))
    expect(result.current.canUndo).toBe(false)
    // 连续 55 次添加阶段：最早 5 个快照被挤出栈（栈深 50）
    for (let i = 0; i < 55; i += 1) {
      act(() => {
        result.current.addStage()
      })
    }
    expect(result.current.model.stages).toHaveLength(58)
    for (let i = 0; i < 50; i += 1) {
      act(() => {
        result.current.undo()
      })
    }
    expect(result.current.canUndo).toBe(false)
    // 回到第 5 次添加后的状态：3 + 5 = 8 列
    expect(result.current.model.stages).toHaveLength(8)
    // redo 一路恢复到 58 列
    let redoCount = 0
    while (result.current.canRedo) {
      act(() => {
        result.current.redo()
      })
      redoCount += 1
      expect(redoCount).toBeLessThanOrEqual(50)
    }
    expect(redoCount).toBe(50)
    expect(result.current.model.stages).toHaveLength(58)
    // 新操作清空 redo 侧
    act(() => {
      result.current.undo()
    })
    act(() => {
      result.current.addStage()
    })
    expect(result.current.canRedo).toBe(false)
  })

  it('dirty：模型变更置位，load/clearDirty 清除', () => {
    const { result } = renderHook(() => useStagedFlow())
    act(() => result.current.load(loadThreeColumns()))
    expect(result.current.dirty).toBe(false)
    act(() => {
      result.current.addStage()
    })
    expect(result.current.dirty).toBe(true)
    act(() => {
      result.current.clearDirty()
    })
    expect(result.current.dirty).toBe(false)
    act(() => {
      result.current.addStage()
    })
    act(() => {
      result.current.load(loadThreeColumns())
    })
    expect(result.current.dirty).toBe(false)
  })

  it('串行下游/并行兄弟：完整深拷贝源节点 config（含用户已改字段）', () => {
    const { result } = renderHook(() => useStagedFlow())
    act(() =>
      result.current.load(
        loadStageModel([
          def({
            node_name: 'shell-1',
            config: { stage_name: '源', image: 'alpine:3.20', script: 'echo hi', preset: 'unit-test' },
          }),
        ]),
      ),
    )
    act(() => {
      result.current.addSerialDownstream('shell-1')
    })
    act(() => {
      result.current.addParallelSibling('shell-1')
    })
    const nodes = result.current.model.nodes
    expect(nodes).toHaveLength(3)
    for (const n of nodes) {
      expect(n.config).toMatchObject({ image: 'alpine:3.20', script: 'echo hi', preset: 'unit-test' })
    }
    // 深拷贝：互不共享引用
    expect(nodes[1].config).not.toBe(nodes[0].config)
    expect(nodes[2].config).not.toBe(nodes[0].config)
    // 串行下游连线建立；并行兄弟复制入边（shell-1 无入边，不新增）
    expect(result.current.model.edgePairs).toEqual([{ source: 'shell-1', target: nodes[1].id }])
  })

  it('拖动中仅被拖节点引用变化，其余节点与 data 引用保持；同位重复 set 不触发重算', () => {
    const { result } = renderHook(() => useStagedFlow())
    act(() => result.current.load(loadTwoColumns()))
    const before = result.current.flowNodes
    act(() => {
      result.current.onNodesChange([{ type: 'position', id: 'a-1', position: { x: 99, y: 88 } } as NodeChange<EditorFlowNode>])
    })
    const after = result.current.flowNodes
    // 被拖节点：新引用 + 新位置，data 引用保持
    const dragged = after.find((n) => n.id === 'a-1')!
    expect(dragged.position).toEqual({ x: 99, y: 88 })
    expect(dragged).not.toBe(before.find((n) => n.id === 'a-1'))
    expect(dragged.data).toBe(before.find((n) => n.id === 'a-1')!.data)
    // 其余业务节点与 stage 列节点：数组元素引用相等（React Flow 内部可跳过重渲染）
    const other = after.find((n) => n.id === 'c-1')!
    expect(other).toBe(before.find((n) => n.id === 'c-1'))
    expect(other.data).toBe(before.find((n) => n.id === 'c-1')!.data)
    const stageId = result.current.model.stages[0].id
    expect(after.find((n) => n.id === stageId)).toBe(before.find((n) => n.id === stageId))
    // 同位置重复 set：applyDrag 无变化返回原数组引用 → setFlowNodes 同引用跳过
    act(() => {
      result.current.onNodesChange([{ type: 'position', id: 'a-1', position: { x: 99, y: 88 } } as NodeChange<EditorFlowNode>])
    })
    expect(result.current.flowNodes).toBe(after)
  })

  it('endDrag 后画布坐标回归模型派生值：snap 归一化、move 跨列与 blocked 弹回', () => {
    const { result } = renderHook(() => useStagedFlow())
    const shell = result.current
    act(() => result.current.load(loadTwoColumns()))
    const stageOf = (name: string) => result.current.model.stages.find((s) => s.name === name)!.id
    // snap：a-1 原地松手 → 模型行序不变，画布坐标归一化为布局派生值（覆盖位置丢弃）
    act(() => {
      result.current.onNodesChange([{ type: 'position', id: 'a-1', position: { x: 99, y: 88 } } as NodeChange<EditorFlowNode>])
      expect(
        result.current.commitNodeDrop({ id: 'a-1', parentId: stageOf('源'), position: { x: 20, y: 0 } }),
      ).toBe('snap')
      result.current.endDrag()
    })
    expect(result.current.flowNodes.find((n) => n.id === 'a-1')!.position).toEqual({
      x: STAGE_PAD_X,
      y: localYOfRow(0),
    })
    // move：a-1 拖到「构建」列松手 → 模型归列，画布坐标为新列派生位置
    act(() => {
      result.current.onNodesChange([
        { type: 'position', id: 'a-1', position: { x: COL_WIDTH + STAGE_COL_GAP, y: 10 } } as NodeChange<EditorFlowNode>,
      ])
      expect(
        result.current.commitNodeDrop({
          id: 'a-1',
          parentId: stageOf('源'),
          position: { x: COL_WIDTH + STAGE_COL_GAP, y: 10 },
        }),
      ).toBe('move')
      result.current.endDrag()
    })
    const moved = result.current.flowNodes.find((n) => n.id === 'a-1')!
    expect(moved.position).toEqual({ x: STAGE_PAD_X, y: localYOfRow(0) })
    expect(moved.type === 'dagNode' && moved.parentId).toBe(stageOf('构建'))
    // blocked：c-1 拖回「源」列方向冲突被拒（模型不动）→ endDrag 清覆盖后画布弹回部署列原位
    act(() => {
      result.current.onNodesChange([
        { type: 'position', id: 'c-1', position: { x: -(COL_WIDTH + STAGE_COL_GAP), y: 0 } } as NodeChange<EditorFlowNode>,
      ])
      expect(
        result.current.commitNodeDrop({
          id: 'c-1',
          parentId: stageOf('构建'),
          position: { x: -(COL_WIDTH + STAGE_COL_GAP), y: 0 },
        }),
      ).toBe('blocked')
      result.current.endDrag()
    })
    expect(result.current.flowNodes.find((n) => n.id === 'c-1')!.position).toEqual({
      x: STAGE_PAD_X,
      y: localYOfRow(0),
    })
    // 稳定壳：多次模型变更后返回对象引用不变 → context value 恒定，不随渲染广播
    expect(result.current).toBe(shell)
  })
})
