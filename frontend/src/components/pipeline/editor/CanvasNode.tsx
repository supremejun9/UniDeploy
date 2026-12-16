import { memo } from 'react'
import { Handle, Position } from '@xyflow/react'
import { NODE_HEIGHT, NODE_WIDTH, metaOfNode, nodeSummary } from '../dagMeta'
import { dagHandleStyle, nodeCardShell } from '../nodeCardStyle'
import type { DagNodeData } from './types'

/** 已配置参数数：排除阶段快照与空值，用于卡片底部「N 参数」 */
function configuredCount(config: Record<string, unknown>): number {
  return Object.entries(config).filter(
    ([key, value]) => key !== 'stage_name' && value !== '' && value !== null && value !== undefined,
  ).length
}

/**
 * 编辑器自定义节点：横向紧凑卡片（字母徽标 + 名称/类型 + 摘要 + 已配置参数）。
 * 节点坐标全部由 stageModel 派生，卡片本身只负责展示与左/右手柄连线。
 * memo：配合画布层引用保持，拖动其它节点时不触发全量重渲染。
 */
function CanvasNode({ data, selected }: { data: DagNodeData; selected?: boolean }) {
  const meta = metaOfNode(data.nodeType, data.config)
  const summary = nodeSummary(data.nodeType, data.config)
  const letter = (data.nodeName.trim()[0] ?? '?').toUpperCase()
  const count = configuredCount(data.config)
  const timeout = data.timeoutSeconds
    ? data.timeoutSeconds >= 60
      ? `${Math.round(data.timeoutSeconds / 60)}m`
      : `${data.timeoutSeconds}s`
    : null

  return (
    <div
      data-testid="dag-editor-node"
      className={selected ? 'dag-node ud-dag-card is-selected' : 'dag-node ud-dag-card'}
      style={{
        position: 'relative',
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        ...nodeCardShell('var(--ud-primary)', selected ?? false, { mutedBorder: 'var(--ud-border)' }),
        borderWidth: 1,
        boxShadow: selected
          ? '0 0 0 3px color-mix(in srgb, var(--ud-primary) 12%, transparent), 0 8px 20px color-mix(in srgb, var(--ud-primary) 10%, transparent)'
          : '0 1px 3px rgba(15, 23, 42, 0.06)',
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'flex-start',
        padding: '10px 12px 9px',
        cursor: 'grab',
      }}
    >
      <div className="ud-dag-card-head">
        <span className="ud-dag-node-badge" style={{ background: `${meta.color}14`, color: meta.color }}>
          {letter}
        </span>
        <div className="ud-dag-card-copy">
          <strong title={data.nodeName}>{data.nodeName}</strong>
          <small title={meta.label}>{meta.label}</small>
        </div>
      </div>
      <div className="ud-dag-card-body">
        <div className="ud-dag-card-meta" title={summary}>{summary ?? '—'}</div>
        <div className="ud-dag-card-deps" title={data.dependsOn?.join(' / ')}>
          {data.dependsOn?.length ? `上游：${data.dependsOn.join(' / ')}` : '起始节点'}
        </div>
      </div>
      <div className="ud-dag-card-foot">
        <span><i aria-hidden="true" /> {timeout ? `超时 ${timeout} · ` : ''}已配置 {count} 参数</span>
      </div>
      {/* 连线手柄：左右可见圆点，拖动右侧圆点到下游节点左侧圆点建立依赖 */}
      <Handle
        type="target" position={Position.Left} className="dag-handle"
        title="接收上游连线"
        style={{ ...dagHandleStyle(meta.color), left: -5 }}
      />
      <Handle
        type="source" position={Position.Right} className="dag-handle"
        title="拖到下游节点左侧圆点连线"
        style={{ ...dagHandleStyle(meta.color), right: -5 }}
      />
    </div>
  )
}

export default memo(CanvasNode)
