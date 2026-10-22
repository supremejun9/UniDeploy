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

describe('autoLayout（dagre 自动排版）', () => {
  it('按依赖方向自上而下分层：上游节点 y 小于下游', () => {
    const nodes = [node('deploy-1', 0, 0), node('build-1', 0, 0), node('lint-1', 500, 300)]
    const edges = [
      { id: 'build-1->deploy-1', source: 'build-1', target: 'deploy-1' },
    ]
    const laid = autoLayout(nodes, edges)
    const byId = new Map(laid.map((n) => [n.id, n]))
    expect(byId.get('build-1')!.position.y).toBeLessThan(byId.get('deploy-1')!.position.y)
    // 无依赖的 lint-1 与 build-1 同为根层
    expect(byId.get('lint-1')!.position.y).toBe(byId.get('build-1')!.position.y)
  })

  it('并行节点同层并排：A、B 都连 C 时两者同 y 且水平间隔不小于 nodesep', () => {
    const nodes = [node('a-1', 0, 0), node('b-1', 40, 40), node('c-1', 0, 0)]
    const edges = [
      { id: 'a-1->c-1', source: 'a-1', target: 'c-1' },
      { id: 'b-1->c-1', source: 'b-1', target: 'c-1' },
    ]
    const laid = autoLayout(nodes, edges)
    const byId = new Map(laid.map((n) => [n.id, n]))
    expect(byId.get('a-1')!.position.y).toBe(byId.get('b-1')!.position.y)
    expect(byId.get('a-1')!.position.y).toBeLessThan(byId.get('c-1')!.position.y)
    // 节点宽 216，nodesep 80 → 两并行节点 x 差至少 216（中心差 = 宽 + nodesep）
    const dx = Math.abs(byId.get('b-1')!.position.x - byId.get('a-1')!.position.x)
    expect(dx).toBeGreaterThanOrEqual(216)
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
