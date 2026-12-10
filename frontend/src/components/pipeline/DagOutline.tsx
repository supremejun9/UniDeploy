import { useEffect, useRef } from 'react'
import { Input } from 'antd'
import { SearchOutlined } from '@ant-design/icons'
import { metaOfNode, NODE_STATUS_STYLE } from './dagMeta'
import type { PipelineNodeRunStatus, PipelineNodeType } from '../../types/pipeline'

export interface DagOutlineGroup {
  id: string
  name: string
  items: Array<{
    id: string
    name: string
    type: PipelineNodeType
    config?: Record<string, unknown>
    status?: PipelineNodeRunStatus
  }>
}

/** 大纲右侧短类型（与预览一致：构建 / 克隆 / 部署） */
const SHORT_TYPE: Partial<Record<PipelineNodeType, string>> = {
  buildkit: '构建',
  git_clone: '克隆',
  argocd_deploy: '部署',
  ssh_deploy: '部署',
  shell: '脚本',
  notify: '通知',
  approval: '审批',
}

/**
 * 编排大纲 / 任务大纲：阶段分组卡片 + 节点行（字母徽标 + 名称 + 右侧短类型或状态）。
 * 编辑态展示节点类型，运行态展示执行状态；选中行高亮。
 */
export default function DagOutline({
  groups,
  selectedId,
  keyword,
  onSearch,
  onSelect,
  failedOnly = false,
  emptyText = '暂无节点',
  variant = 'editor',
}: {
  groups: DagOutlineGroup[]
  selectedId: string | null
  keyword: string
  onSearch: (value: string) => void
  onSelect: (id: string) => void
  failedOnly?: boolean
  emptyText?: string
  variant?: 'editor' | 'run'
}) {
  const listRef = useRef<HTMLDivElement>(null)
  const term = keyword.trim().toLowerCase()
  const visibleGroups = groups.flatMap((group, index) => {
    const items = group.items.flatMap((item) => {
      if (failedOnly && item.status !== 'failed') return []
      const meta = metaOfNode(item.type, item.config)
      const searchable = `${item.name} ${item.type} ${meta.label} ${group.name}`.toLowerCase()
      return searchable.includes(term) ? [{ ...item, meta }] : []
    })
    return items.length || (!term && !failedOnly) ? [{ ...group, index, items }] : []
  })

  const selectedVisible = visibleGroups.some((g) => g.items.some((i) => i.id === selectedId))
  useEffect(() => {
    if (!selectedVisible) return
    const list = listRef.current
    const active = list?.querySelector('[aria-pressed="true"]')
    if (!list || !active) return
    const panel = list.getBoundingClientRect()
    const row = active.getBoundingClientRect()
    if (row.top < panel.top) list.scrollTop += row.top - panel.top
    if (row.bottom > panel.bottom) list.scrollTop += row.bottom - panel.bottom
  }, [selectedId, term, failedOnly, selectedVisible])

  return (
    <>
      <div className="ud-dag-rail-search">
        <Input
          type="search"
          aria-label="搜索已有节点"
          placeholder={variant === 'run' ? '搜索节点' : '搜索阶段或节点'}
          prefix={<SearchOutlined aria-hidden="true" />}
          allowClear
          value={keyword}
          onChange={(event) => onSearch(event.target.value)}
        />
      </div>
      <div className="ud-dag-outline" ref={listRef}>
        {visibleGroups.length === 0 && (
          <div className="ud-dag-empty" role="status">
            {term ? '没有匹配的节点' : failedOnly ? '没有失败节点' : emptyText}
          </div>
        )}
        {visibleGroups.map(({ id, name, items }) => (
          <section className="ud-dag-stage-group" key={id} aria-label={name}>
            <h3 className="ud-dag-stage-group-head">
              <b className="ud-dag-truncate" title={name}>{name}</b>
              <span className="ud-dag-stage-group-count">
                {items.length} {variant === 'run' ? '任务' : '节点'}
              </span>
            </h3>
            {items.length === 0 && <div className="ud-dag-group-empty">尚未添加节点</div>}
            {items.map(({ id: nodeId, name: nodeName, meta, status }) => {
              const letter = (nodeName.trim()[0] ?? '?').toUpperCase()
              return (
                <button
                  type="button"
                  key={nodeId}
                  className="ud-dag-outline-item"
                  data-testid={`dag-outline-${nodeId}`}
                  data-status={status}
                  aria-pressed={selectedId === nodeId}
                  onClick={() => onSelect(nodeId)}
                  title={nodeName}
                >
                  <span className="ud-dag-node-badge" style={{ background: `${meta.color}14`, color: meta.color }} aria-hidden="true">
                    {letter}
                  </span>
                  <span className="ud-dag-outline-copy">
                    <span className="ud-dag-outline-name ud-dag-truncate">{nodeName}</span>
                    {variant === 'run' && (
                      <small className="ud-dag-outline-sub ud-dag-truncate">{meta.label}</small>
                    )}
                  </span>
                  {variant === 'run' && status ? (
                    <span className="ud-dag-outline-status" data-status={status}>
                      {NODE_STATUS_STYLE[status]?.text ?? status}
                    </span>
                  ) : (
                    <span className="ud-dag-outline-type">{SHORT_TYPE[meta.type] ?? meta.label}</span>
                  )}
                </button>
              )
            })}
          </section>
        ))}
      </div>
    </>
  )
}
