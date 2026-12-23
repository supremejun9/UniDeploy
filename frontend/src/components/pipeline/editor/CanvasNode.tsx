import { memo, useContext } from 'react'
import { Handle, Position } from '@xyflow/react'
import {
  DeleteOutlined,
  ExclamationCircleFilled,
  ForkOutlined,
  PlusOutlined,
} from '@ant-design/icons'
import { Tooltip } from 'antd'
import { NODE_HEIGHT, NODE_WIDTH, metaOfNode, nodeSummary } from '../dagMeta'
import { dagHandleStyle, nodeCardShell } from '../nodeCardStyle'
import { NodeIssuesContext, useOptionalStagedFlow } from './useStagedFlow'
import type { DagNodeData } from './types'

/** 已配置参数数：排除阶段快照与空值，用于卡片底部「N 参数」 */
function configuredCount(config: Record<string, unknown>): number {
  return Object.entries(config).filter(
    ([key, value]) => key !== 'stage_name' && value !== '' && value !== null && value !== undefined,
  ).length
}

/**
 * 编辑器自定义节点：
 * - 左侧类型色条 + 真实节点图标徽章 + 标题/类型 + 摘要/依赖块 + 参数与校验状态底栏
 * - Hover / 选中时浮现快捷操作条（+ 并行 / + 下游 / 删除），减少往返右侧栏与拖拽成本
 * - 节点存在配置缺失时卡片高亮琥珀警告并悬浮提示明细
 */
function CanvasNode({ data, selected }: { data: DagNodeData; selected?: boolean }) {
  const ctx = useOptionalStagedFlow()
  const issuesMap = useContext(NodeIssuesContext)
  const issues = issuesMap.get(data.nodeName)
  const hasIssue = !!issues && issues.length > 0

  const meta = metaOfNode(data.nodeType, data.config)
  const Icon = meta.icon
  const summary = nodeSummary(data.nodeType, data.config)
  const count = configuredCount(data.config)
  const timeout = data.timeoutSeconds
    ? data.timeoutSeconds >= 60
      ? `${Math.round(data.timeoutSeconds / 60)}m`
      : `${data.timeoutSeconds}s`
    : null

  const accentColor = hasIssue ? '#F59E0B' : meta.color

  return (
    <div
      data-testid="dag-editor-node"
      className={[
        'dag-node',
        'ud-dag-card',
        selected ? 'is-selected' : '',
        hasIssue ? 'has-issue' : '',
      ]
        .filter(Boolean)
        .join(' ')}
      style={{
        position: 'relative',
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        ...nodeCardShell('var(--ud-primary)', selected ?? false, {
          mutedBorder: hasIssue ? '#F59E0B' : 'var(--ud-border)',
        }),
        borderWidth: 1,
        boxShadow: selected
          ? `inset 3.5px 0 0 ${accentColor}, 0 0 0 3px color-mix(in srgb, var(--ud-primary) 16%, transparent), 0 10px 24px color-mix(in srgb, var(--ud-primary) 12%, transparent)`
          : hasIssue
            ? `inset 3.5px 0 0 ${accentColor}, 0 0 0 2px rgba(245, 158, 11, 0.16), 0 2px 6px rgba(15, 23, 42, 0.06)`
            : `inset 3.5px 0 0 ${accentColor}, 0 2px 6px rgba(15, 23, 42, 0.05)`,
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'flex-start',
        padding: '10px 11px 8px 11px',
        cursor: 'grab',
      }}
    >
      {ctx && (
        <div
          className="ud-dag-card-quickbar nodrag nopan"
          onClick={(e) => e.stopPropagation()}
        >
          <Tooltip title="在同阶段添加并行节点">
            <button
              type="button"
              className="ud-dag-quickbtn"
              aria-label={`为 ${data.nodeName} 添加并行节点`}
              onClick={() => ctx.addParallelSibling(data.nodeName)}
            >
              <ForkOutlined />
            </button>
          </Tooltip>
          <Tooltip title="添加串行下游节点">
            <button
              type="button"
              className="ud-dag-quickbtn"
              aria-label={`为 ${data.nodeName} 添加下游节点`}
              onClick={() => ctx.addSerialDownstream(data.nodeName)}
            >
              <PlusOutlined />
            </button>
          </Tooltip>
          <Tooltip title="删除节点">
            <button
              type="button"
              className="ud-dag-quickbtn is-danger"
              aria-label={`删除节点 ${data.nodeName}`}
              onClick={() => ctx.removeNode(data.nodeName)}
            >
              <DeleteOutlined />
            </button>
          </Tooltip>
        </div>
      )}

      <div className="ud-dag-card-head">
        <span
          className="ud-dag-node-badge"
          style={{
            background: `color-mix(in srgb, ${meta.color} 14%, transparent)`,
            color: meta.color,
            border: `1px solid color-mix(in srgb, ${meta.color} 26%, transparent)`,
          }}
        >
          <Icon aria-hidden="true" />
        </span>
        <div className="ud-dag-card-copy">
          <strong title={data.nodeName}>{data.nodeName}</strong>
          <small title={meta.label}>{meta.label}</small>
        </div>
      </div>

      <div className="ud-dag-card-body">
        <div className="ud-dag-card-meta" title={summary}>
          {summary ?? '点击配置节点参数'}
        </div>
        <div className="ud-dag-card-deps" title={data.dependsOn?.join(' / ')}>
          {data.dependsOn?.length ? `上游：${data.dependsOn.join(' / ')}` : '起始节点'}
        </div>
      </div>

      <div className="ud-dag-card-foot">
        {hasIssue ? (
          <Tooltip title={issues.join('；')}>
            <span className="ud-dag-foot-warn">
              <ExclamationCircleFilled /> 待完善 {issues.length} 项
            </span>
          </Tooltip>
        ) : (
          <span>
            <i aria-hidden="true" /> {timeout ? `超时 ${timeout} · ` : ''}已配置 {count} 参数
          </span>
        )}
      </div>

      {/* 连线手柄：左右可见圆点，拖动右侧圆点到下游节点左侧圆点建立依赖 */}
      <Handle
        type="target"
        position={Position.Left}
        className="dag-handle"
        title="接收上游连线"
        style={{ ...dagHandleStyle(meta.color), left: -6 }}
      />
      <Handle
        type="source"
        position={Position.Right}
        className="dag-handle"
        title="拖到下游节点左侧圆点连线"
        style={{ ...dagHandleStyle(meta.color), right: -6 }}
      />
    </div>
  )
}

export default memo(CanvasNode)
