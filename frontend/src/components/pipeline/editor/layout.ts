import dagre from 'dagre'
import type { Edge, Node } from '@xyflow/react'
import { NODE_HEIGHT, NODE_WIDTH } from '../dagMeta'

/**
 * dagre 自动排版：按依赖边（source=上游）自上而下分层，
 * 解决手拖节点杂乱问题。返回新节点数组（原对象不变），坐标取整对齐像素。
 */
export function autoLayout<T extends Node>(nodes: T[], edges: Edge[]): T[] {
  if (nodes.length === 0) return nodes
  const g = new dagre.graphlib.Graph()
  g.setDefaultEdgeLabel(() => ({}))
  // nodesep 同层并行节点水平间距（A/B 并排不堆叠），ranksep 层间垂直间距
  g.setGraph({ rankdir: 'TB', nodesep: 80, ranksep: 88, marginx: 24, marginy: 24 })
  for (const node of nodes) {
    g.setNode(node.id, { width: NODE_WIDTH, height: NODE_HEIGHT })
  }
  for (const edge of edges) {
    // 孤立边（指向已删除节点）不参与布局
    if (g.hasNode(edge.source) && g.hasNode(edge.target)) {
      g.setEdge(edge.source, edge.target)
    }
  }
  dagre.layout(g)
  return nodes.map((node) => {
    const pos = g.node(node.id)
    return {
      ...node,
      position: {
        x: Math.round(pos.x - NODE_WIDTH / 2),
        y: Math.round(pos.y - NODE_HEIGHT / 2),
      },
    }
  })
}
