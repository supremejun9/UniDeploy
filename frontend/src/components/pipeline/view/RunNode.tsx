import type { CSSProperties } from 'react'
import { Handle, Position } from '@xyflow/react'
import { LoadingOutlined } from '@ant-design/icons'
import { Tag, Typography } from 'antd'
import { NODE_STATUS_STYLE, NODE_HEIGHT, NODE_WIDTH, metaOfNode, nodeSummary } from '../dagMeta'
import type { PipelineNodeRunStatus, PipelineNodeType } from '../../../types/pipeline'

export interface RunNodeData extends Record<string, unknown> {
  nodeName: string
  nodeType: PipelineNodeType
  status: PipelineNodeRunStatus
  durationSeconds?: number | null
  /** 定义快照：节点卡片摘要从中提取 */
  config?: Record<string, unknown>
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
 * failed 红 / skipped 灰虚线 / aborted 橙）；顶部状态条 + 执行摘要 */
export default function RunNode({ data, selected }: { data: RunNodeData; selected?: boolean }) {
  const status = NODE_STATUS_STYLE[data.status] ?? NODE_STATUS_STYLE.pending
  const meta = metaOfNode(data.nodeType, data.config)
  const Icon = meta.icon
  const summary = data.config ? nodeSummary(data.nodeType, data.config) : undefined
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
        background: data.status === 'running' ? `${status.color}0D` : 'rgba(255,255,255,0.94)',
        backdropFilter: 'blur(6px)',
        display: 'flex',
        alignItems: 'center',
        gap: 10,
        padding: '0 12px',
        cursor: 'pointer',
        transition: 'border-color 150ms ease, background 150ms ease',
        overflow: 'hidden',
      }}
    >
      {/* 顶部状态条：一眼识别该节点当前状态色 */}
      <span
        data-testid="run-node-status-bar"
        style={{
          position: 'absolute',
          top: 0,
          left: 0,
          right: 0,
          height: 4,
          background: status.color,
          opacity: data.status === 'pending' ? 0.35 : 0.9,
        }}
      />
      <span
        style={{
          width: 30,
          height: 30,
          borderRadius: 8,
          background: `${status.color}14`,
          color: status.color,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          fontSize: 15,
          flexShrink: 0,
        }}
      >
        {status.spinning ? <LoadingOutlined spin /> : <Icon />}
      </span>
      <div style={{ minWidth: 0, flex: 1 }}>
        <Typography.Text strong ellipsis style={{ display: 'block', fontSize: 13, lineHeight: '18px' }}>
          {data.nodeName}
        </Typography.Text>
        <Typography.Text type="secondary" ellipsis style={{ display: 'block', fontSize: 11, lineHeight: '15px' }}>
          {summary ?? (
            <>
              {status.text}
              {typeof data.durationSeconds === 'number' && data.durationSeconds > 0
                ? ` · ${data.durationSeconds}s`
                : ''}
            </>
          )}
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
      <Handle type="target" position={Position.Left} style={handleStyle(status.color)} />
      <Handle type="source" position={Position.Right} style={handleStyle(status.color)} />
    </div>
  )
}
