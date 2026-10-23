import type { CSSProperties } from 'react'
import { Handle, Position, useReactFlow } from '@xyflow/react'
import { PlusOutlined } from '@ant-design/icons'
import { Typography } from 'antd'
import { NODE_TYPE_META, NODE_HEIGHT, NODE_WIDTH, makeDagEdge, nodeSummary, nextNodeName } from '../dagMeta'
import type { DagNodeData } from './types'

const handleStyle = (color: string): CSSProperties => ({
  width: 12,
  height: 12,
  background: color,
  border: '2px solid #fff',
  boxShadow: '0 1px 4px rgba(0,0,0,0.3)',
  zIndex: 10,
})

/** 「+」快捷添加钮：虚线胶囊，淡显常驻，hover 强调 */
const addBtnBase: CSSProperties = {
  position: 'absolute',
  display: 'flex',
  alignItems: 'center',
  gap: 3,
  borderRadius: 999,
  border: '1.5px dashed #94A3B8',
  background: '#fff',
  color: '#64748B',
  fontSize: 11,
  lineHeight: '16px',
  cursor: 'pointer',
  userSelect: 'none',
  whiteSpace: 'nowrap',
  zIndex: 5,
}

/**
 * 编辑器自定义节点：圆角卡片 + 类型图标 + 名称/类型 + 执行摘要。
 * 左侧 target 手柄接上游，右侧 source 手柄连下游（依赖方向自左向右）。
 * 右缘「+」= 串行下游并自动连线；下缘「+并行」= 复制当前入边形成并行分支。
 */
export default function CanvasNode({ data, selected }: { data: DagNodeData; selected?: boolean }) {
  const meta = NODE_TYPE_META[data.nodeType]
  const Icon = meta.icon
  const { setNodes, setEdges, getNodes, getEdges } = useReactFlow()
  const summary = nodeSummary(data.nodeType, data.config)

  const addNode = (parallel: boolean) => {
    const nodes = getNodes()
    const name = nextNodeName(nodes.map((n) => n.id), data.nodeType)
    const origin = nodes.find((n) => n.id === data.nodeName)?.position ?? { x: 0, y: 0 }
    setNodes((nds) => [
      ...nds,
      {
        id: name,
        type: 'dagNode' as const,
        // 串行：右侧新层；并行：正下方同层
        position: parallel
          ? { x: origin.x, y: origin.y + NODE_HEIGHT + 40 }
          : { x: origin.x + NODE_WIDTH + 96, y: origin.y },
        data: {
          nodeName: name,
          nodeType: data.nodeType,
          config: { ...NODE_TYPE_META[data.nodeType].defaultConfig },
          timeoutSeconds: null,
        },
      },
    ])
    if (parallel) {
      const incoming = getEdges().filter((e) => e.target === data.nodeName)
      setEdges((eds) => [
        ...eds,
        ...incoming.map((e) => makeDagEdge(`${e.source}->${name}`, e.source, name)),
      ])
    } else {
      setEdges((eds) => [...eds, makeDagEdge(`${data.nodeName}->${name}`, data.nodeName, name)])
    }
  }

  return (
    <div
      data-testid="dag-editor-node"
      className={selected ? 'dag-node selected' : 'dag-node'}
      style={{
        position: 'relative',
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        borderRadius: 12,
        border: `1.5px solid ${selected ? meta.color : 'rgba(0,0,0,0.10)'}`,
        boxShadow: selected ? `0 0 0 3px ${meta.color}22` : '0 3px 16px rgba(0,0,0,0.06)',
        background: 'rgba(255,255,255,0.94)',
        backdropFilter: 'blur(6px)',
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'center',
        gap: 2,
        padding: '6px 12px',
        cursor: 'grab',
      }}
    >
      <div style={{ display: 'flex', alignItems: 'center', gap: 10, width: '100%' }}>
        <span
          style={{
            width: 30,
            height: 30,
            borderRadius: 8,
            background: `${meta.color}14`,
            color: meta.color,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
            fontSize: 15,
            flexShrink: 0,
          }}
        >
          <Icon />
        </span>
        <div style={{ minWidth: 0, flex: 1 }}>
          <Typography.Text strong ellipsis style={{ display: 'block', fontSize: 13, lineHeight: '18px' }}>
            {data.nodeName}
          </Typography.Text>
          <Typography.Text type="secondary" style={{ fontSize: 11, lineHeight: '15px' }}>
            {meta.label}
          </Typography.Text>
        </div>
      </div>
      {summary && (
        <Typography.Text
          type="secondary"
          ellipsis
          style={{ display: 'block', maxWidth: NODE_WIDTH - 24, fontSize: 11, lineHeight: '15px', color: '#94A3B8' }}
        >
          {summary}
        </Typography.Text>
      )}
      <Handle type="target" position={Position.Left} className="dag-handle" style={handleStyle(meta.color)} />
      <Handle type="source" position={Position.Right} className="dag-handle" style={handleStyle(meta.color)} />
      <span
        data-testid="add-serial"
        className="dag-add-btn"
        title="在右侧添加串行节点并自动连线"
        style={{
          ...addBtnBase,
          right: -40,
          top: '50%',
          transform: 'translateY(-50%)',
          width: 26,
          height: 26,
          justifyContent: 'center',
          padding: 0,
        }}
        onClick={(e) => {
          e.stopPropagation()
          addNode(false)
        }}
      >
        <PlusOutlined style={{ fontSize: 11 }} />
      </span>
      <span
        data-testid="add-parallel"
        className="dag-add-btn"
        title="在下方添加并行节点（共享当前上游）"
        style={{ ...addBtnBase, bottom: -28, left: '50%', transform: 'translateX(-50%)', padding: '1px 8px' }}
        onClick={(e) => {
          e.stopPropagation()
          addNode(true)
        }}
      >
        <PlusOutlined style={{ fontSize: 10 }} /> 并行
      </span>
    </div>
  )
}
