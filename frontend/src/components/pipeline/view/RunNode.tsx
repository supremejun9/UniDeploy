import type { CSSProperties } from 'react'
import { Handle, Position } from '@xyflow/react'
import { LoadingOutlined } from '@ant-design/icons'
import { Tag, Typography } from 'antd'
import { NODE_STATUS_STYLE, NODE_TYPE_META, NODE_HEIGHT, NODE_WIDTH } from '../dagMeta'
import type { PipelineNodeRunStatus, PipelineNodeType } from '../../../types/pipeline'

export interface RunNodeData extends Record<string, unknown> {
  nodeName: string
  nodeType: PipelineNodeType
  status: PipelineNodeRunStatus
  durationSeconds?: number | null
}

const handleStyle = (color: string): CSSProperties => ({
  width: 12,
  height: 12,
  background: color,
  border: '2px solid #fff',
  boxShadow: '0 1px 4px rgba(0,0,0,0.3)',
  zIndex: 10,
})

/** 运行视图自定义节点：状态驱动配色（pending 灰 / running 蓝+转圈 / success 绿 /
 * failed 红 / skipped 灰虚线 / aborted 橙） */
export default function RunNode({ data, selected }: { data: RunNodeData; selected?: boolean }) {
  const status = NODE_STATUS_STYLE[data.status] ?? NODE_STATUS_STYLE.pending
  const meta = NODE_TYPE_META[data.nodeType]
  const Icon = meta.icon
  return (
    <div
      data-testid="dag-run-node"
      data-status={data.status}
      style={{
        position: 'relative',
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        borderRadius: 12,
        border: status.dashed
          ? `1.5px dashed ${status.color}99`
          : `1.5px solid ${selected ? status.color : `${status.color}55`}`,
        boxShadow: selected ? `0 0 0 3px ${status.color}22` : '0 3px 16px rgba(0,0,0,0.05)',
        background: data.status === 'running' ? `${status.color}0D` : 'rgba(255,255,255,0.88)',
        backdropFilter: 'blur(6px)',
        display: 'flex',
        alignItems: 'center',
        gap: 10,
        padding: '0 12px',
        cursor: 'pointer',
        transition: 'border-color 150ms ease, background 150ms ease',
      }}
    >
      <span
        style={{
          width: 32,
          height: 32,
          borderRadius: 9,
          background: `${status.color}14`,
          color: status.color,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          fontSize: 16,
          flexShrink: 0,
        }}
      >
        {status.spinning ? <LoadingOutlined spin /> : <Icon />}
      </span>
      <div style={{ minWidth: 0, flex: 1 }}>
        <Typography.Text strong ellipsis style={{ display: 'block', fontSize: 13 }}>
          {data.nodeName}
        </Typography.Text>
        <Typography.Text type="secondary" style={{ fontSize: 11 }}>
          {status.text}
          {typeof data.durationSeconds === 'number' && data.durationSeconds > 0
            ? ` · ${data.durationSeconds}s`
            : ''}
        </Typography.Text>
      </div>
      <Tag
        style={{
          marginInlineEnd: 0,
          fontSize: 10,
          lineHeight: '16px',
          color: status.color,
          borderColor: `${status.color}55`,
          background: 'transparent',
        }}
        bordered
      >
        {data.status}
      </Tag>
      <Handle type="target" position={Position.Top} style={handleStyle(status.color)} />
      <Handle type="source" position={Position.Bottom} style={handleStyle(status.color)} />
    </div>
  )
}
