import { BaseEdge, EdgeLabelRenderer, getSmoothStepPath, type Edge, type EdgeProps } from '@xyflow/react'
import { NODE_STATUS_STYLE } from '../dagMeta'
import { alpha, colors, slate } from '../../../theme/tokens'

export interface DagStatusEdgeData extends Record<string, unknown> {
  /** 下游节点状态：决定中点圆点颜色（success 绿 / failed 红 / running 蓝…） */
  targetStatus?: string
}

export type DagStatusEdge = Edge<DagStatusEdgeData, 'statusEdge'>

/** 运行视图专用边：smoothstep 连线 + 中点状态圆点（运行态一眼可读；只读画布不可删边） */
export default function DagStatusEdge(props: EdgeProps<DagStatusEdge>) {
  const { id, sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition, data, selected } = props
  const [path, labelX, labelY] = getSmoothStepPath({
    sourceX, sourceY, targetX, targetY,
    sourcePosition, targetPosition,
    borderRadius: 14,
  })
  const status = (data?.targetStatus ?? 'pending') as keyof typeof NODE_STATUS_STYLE
  const color = NODE_STATUS_STYLE[status]?.color ?? NODE_STATUS_STYLE.pending.color
  return (
    <>
      <BaseEdge
        id={id}
        path={path}
        style={{
          stroke: selected ? colors.primary : slate[300],
          strokeWidth: selected ? 2.4 : 1.8,
        }}
      />
      <EdgeLabelRenderer>
        <span
          data-testid="dag-edge-dot"
          data-status={status}
          style={{
            position: 'absolute',
            transform: `translate(-50%, -50%) translate(${labelX}px, ${labelY}px)`,
            width: 8,
            height: 8,
            borderRadius: '50%',
            background: color,
            border: `1.5px solid ${alpha.container}`,
            boxShadow: '0 0 3px rgba(0,0,0,0.2)',
            pointerEvents: 'none',
            transition: 'background 200ms ease',
          }}
        />
      </EdgeLabelRenderer>
    </>
  )
}
