import { BaseEdge, getStraightPath, useInternalNode, type EdgeProps } from '@xyflow/react'
import { NODE_HEIGHT, NODE_WIDTH } from '../dagMeta'

/**
 * 同阶段依赖边：上下游卡片在同一列上下相邻，直接连接「上卡底部中心 → 下卡顶部中心」。
 * 不走左右手柄的 smoothstep，避免在极窄竖向间距下绕出大回环。
 */
export default function SameStageEdge({ id, source, target, markerEnd, style }: EdgeProps) {
  const sourceNode = useInternalNode(source)
  const targetNode = useInternalNode(target)
  if (!sourceNode || !targetNode) return null

  const sourceWidth = sourceNode.measured.width ?? NODE_WIDTH
  const sourceHeight = sourceNode.measured.height ?? NODE_HEIGHT
  const targetWidth = targetNode.measured.width ?? NODE_WIDTH

  const [path] = getStraightPath({
    sourceX: sourceNode.internals.positionAbsolute.x + sourceWidth / 2,
    sourceY: sourceNode.internals.positionAbsolute.y + sourceHeight,
    targetX: targetNode.internals.positionAbsolute.x + targetWidth / 2,
    targetY: targetNode.internals.positionAbsolute.y,
  })

  return <BaseEdge id={id} path={path} markerEnd={markerEnd} style={style} />
}
