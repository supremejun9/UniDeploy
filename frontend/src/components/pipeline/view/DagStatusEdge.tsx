import { BaseEdge, EdgeLabelRenderer, getSmoothStepPath, type Edge, type EdgeProps } from '@xyflow/react'
import { NODE_STATUS_STYLE } from '../dagMeta'

export interface DagStatusEdgeData extends Record<string, unknown> {
  /** 下游节点状态：决定中点圆点颜色（success 绿 / failed 红 / running 蓝…） */
  targetStatus?: string
  emphasis?: 'related' | 'muted'
}

export type DagStatusEdge = Edge<DagStatusEdgeData, 'statusEdge'>

/** 运行视图专用边：smoothstep 连线 + 中点状态圆点（运行态一眼可读；只读画布不可删边） */
export default function DagStatusEdge(props: EdgeProps<DagStatusEdge>) {
  const { id, sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition, data, selected, markerEnd } = props
  const [path, labelX, labelY] = getSmoothStepPath({
    sourceX, sourceY, targetX, targetY,
    sourcePosition, targetPosition,
    borderRadius: 14,
  })
  const status = (data?.targetStatus ?? 'pending') as keyof typeof NODE_STATUS_STYLE
  const color = NODE_STATUS_STYLE[status]?.color ?? NODE_STATUS_STYLE.pending.color
  const highlighted = selected || data?.emphasis === 'related'
  const dimmed = !selected && data?.emphasis === 'muted'
  return (
    <>
      <BaseEdge
        id={id}
        path={path}
        markerEnd={markerEnd}
        style={{
          stroke: highlighted ? 'var(--ud-primary)' : 'var(--ud-border-strong)',
          strokeWidth: highlighted ? 2.8 : 1.8,
          opacity: dimmed ? 0.42 : 1,
        }}
      />
      <EdgeLabelRenderer>
        <span
          data-testid="dag-edge-dot"
          data-status={status}
          data-emphasis={data?.emphasis}
          style={{
            position: 'absolute',
            transform: `translate(-50%, -50%) translate(${labelX}px, ${labelY}px)`,
            width: 8,
            height: 8,
            borderRadius: '50%',
            background: color,
            border: '1.5px solid var(--ud-glass-bg)',
            opacity: dimmed ? 0.42 : 1,
            boxShadow: '0 0 3px rgba(0,0,0,0.2)',
            pointerEvents: 'none',
            transition: 'background 200ms ease',
          }}
        />
      </EdgeLabelRenderer>
    </>
  )
}
