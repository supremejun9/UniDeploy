import { describe, expect, it } from 'vitest'
import { autoLayout } from './layout'
import type { DagFlowNode } from './types'

function node(id: string, x: number, y: number): DagFlowNode {
  return {
    id,
    type: 'dagNode',
    position: { x, y },
    data: { nodeName: id, nodeType: 'shell', config: {} },
  }
}

describe('autoLayout（dagre 自动排版，LR 横向）', () => {
  it('按依赖方向自左向右分层：上游节点 x 小于下游', () => {
    const nodes = [node('deploy-1', 0, 0), node('build-1', 0, 0), node('lint-1', 300, 500)]
    const edges = [
      { id: 'build-1->deploy-1', source: 'build-1', target: 'deploy-1' },
    ]
    const laid = autoLayout(nodes, edges)
    const byId = new Map(laid.map((n) => [n.id, n]))
    expect(byId.get('build-1')!.position.x).toBeLessThan(byId.get('deploy-1')!.position.x)
    // 无依赖的 lint-1 与 build-1 同为根层（同 x 列）
    expect(byId.get('lint-1')!.position.x).toBe(byId.get('build-1')!.position.x)
  })

  it('并行节点同层垂直并排：A、B 都连 C 时两者同 x 且垂直间隔不小于节点高度', () => {
    const nodes = [node('a-1', 0, 0), node('b-1', 40, 40), node('c-1', 0, 0)]
    const edges = [
      { id: 'a-1->c-1', source: 'a-1', target: 'c-1' },
      { id: 'b-1->c-1', source: 'b-1', target: 'c-1' },
    ]
    const laid = autoLayout(nodes, edges)
    const byId = new Map(laid.map((n) => [n.id, n]))
    expect(byId.get('a-1')!.position.x).toBe(byId.get('b-1')!.position.x)
    expect(byId.get('a-1')!.position.x).toBeLessThan(byId.get('c-1')!.position.x)
    // 节点高 64，nodesep 40 → 两并行节点 y 差至少 64（中心差 = 高 + nodesep）
    const dy = Math.abs(byId.get('b-1')!.position.y - byId.get('a-1')!.position.y)
    expect(dy).toBeGreaterThanOrEqual(64)
  })

  it('坐标取整且原数组不被修改', () => {
    const nodes = [node('a', 1.5, 2.5)]
    const laid = autoLayout(nodes, [])
    expect(Number.isInteger(laid[0].position.x)).toBe(true)
    expect(Number.isInteger(laid[0].position.y)).toBe(true)
    expect(nodes[0].position.x).toBe(1.5)
  })

  it('空画布与孤立边不崩溃', () => {
    expect(autoLayout([], [])).toEqual([])
    const nodes = [node('a', 0, 0)]
    const edges = [{ id: 'ghost->a', source: 'ghost', target: 'a' }]
    expect(autoLayout(nodes, edges)).toHaveLength(1)
  })
})
