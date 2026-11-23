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

export default function DagOutline({
  groups,
  selectedId,
  keyword,
  onSearch,
  onSelect,
  failedOnly = false,
  emptyText = '暂无节点',
}: {
  groups: DagOutlineGroup[]
  selectedId: string | null
  keyword: string
  onSearch: (value: string) => void
  onSelect: (id: string) => void
  failedOnly?: boolean
  emptyText?: string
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
          placeholder="搜索已有节点"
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
        {visibleGroups.map(({ id, name, index, items }) => (
          <section className="ud-dag-group" key={id} aria-label={name}>
            <h3 className="ud-dag-group-head">
              <span className="ud-dag-stage-index" aria-hidden="true">{String(index + 1).padStart(2, '0')}</span>
              <span className="ud-dag-truncate" title={name}>{name}</span>
              <span className="ud-dag-group-count">{items.length}</span>
            </h3>
            {items.length === 0 && <div className="ud-dag-group-empty">尚未添加节点</div>}
            {items.map(({ id: nodeId, name: nodeName, meta, status }) => {
              const Icon = meta.icon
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
                  <span className="ud-palette-icon" style={{ color: meta.color, background: `${meta.color}1A` }} aria-hidden="true">
                    <Icon />
                  </span>
                  <span className="ud-dag-outline-copy">
                    <strong className="ud-dag-truncate">{nodeName}</strong>
                    <small className="ud-dag-truncate">{meta.label}</small>
                  </span>
                  {status && <span className="ud-dag-status" data-status={status}>{NODE_STATUS_STYLE[status]?.text ?? status}</span>}
                </button>
              )
            })}
          </section>
        ))}
      </div>
    </>
  )
}
