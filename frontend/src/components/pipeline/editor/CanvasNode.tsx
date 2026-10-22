import type { CSSProperties } from 'react'
import { Handle, Position } from '@xyflow/react'
import { Typography } from 'antd'
import { NODE_TYPE_META, NODE_HEIGHT, NODE_WIDTH } from '../dagMeta'
import type { DagNodeData } from './types'

const handleStyle = (color: string): CSSProperties => ({
  width: 12,
  height: 12,
  background: color,
  border: '2px solid #fff',
  boxShadow: '0 1px 4px rgba(0,0,0,0.3)',
  zIndex: 10,
})

/**
 * 编辑器自定义节点：圆角卡片 + 类型图标 + 名称/类型标签。
 * 上方 target 手柄接依赖，下方 source 手柄连后继（依赖方向自上而下）。
 */
export default function CanvasNode({ data, selected }: { data: DagNodeData; selected?: boolean }) {
  const meta = NODE_TYPE_META[data.nodeType]
  const Icon = meta.icon
  return (
    <div
      data-testid="dag-editor-node"
      style={{
        position: 'relative',
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        borderRadius: 12,
        border: `1.5px solid ${selected ? meta.color : 'rgba(0,0,0,0.10)'}`,
        boxShadow: selected
          ? `0 0 0 3px ${meta.color}22`
          : '0 3px 16px rgba(0,0,0,0.06)',
        background: 'rgba(255,255,255,0.86)',
        backdropFilter: 'blur(6px)',
        display: 'flex',
        alignItems: 'center',
        gap: 10,
        padding: '0 12px',
        cursor: 'grab',
      }}
    >
      <span
        style={{
          width: 34,
          height: 34,
          borderRadius: 9,
          background: `${meta.color}14`,
          color: meta.color,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          fontSize: 17,
          flexShrink: 0,
        }}
      >
        <Icon />
      </span>
      <div style={{ minWidth: 0 }}>
        <Typography.Text strong ellipsis style={{ display: 'block', fontSize: 13 }}>
          {data.nodeName}
        </Typography.Text>
        <Typography.Text type="secondary" style={{ fontSize: 11 }}>
          {meta.label}
        </Typography.Text>
      </div>
      <Handle type="target" position={Position.Top} className="dag-handle" style={handleStyle(meta.color)} />
      <Handle type="source" position={Position.Bottom} className="dag-handle" style={handleStyle(meta.color)} />
    </div>
  )
}
