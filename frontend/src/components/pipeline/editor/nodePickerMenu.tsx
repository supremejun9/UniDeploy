import { useMemo, useState, type ReactNode } from 'react'
import { SearchOutlined } from '@ant-design/icons'
import { Input, Popover } from 'antd'
import { PALETTE_GROUPS } from '../dagMeta'
import type { TopologicalNodeSpec } from './topologicalFlow'

interface NodePickerPopoverProps {
  sshDeployEnabled: boolean
  onPick: (spec: TopologicalNodeSpec) => void
  title?: string
  children: ReactNode
}

/**
 * 双列紧凑防溢出节点选择面板：
 * - 双列网格将单列 ~540px 高度压缩一半，配合 max-height: min(320px, 52vh) 内部滚动，
 *   彻底解决小屏或靠近顶边时菜单向上翻转冲出浏览器视口无法点选的问题；
 * - 内置关键字快速检索，节点类型继续扩展也能秒选。
 */
export function NodePickerPopover({
  sshDeployEnabled,
  onPick,
  title = '选择要添加的节点',
  children,
}: NodePickerPopoverProps) {
  const [open, setOpen] = useState(false)
  const [keyword, setKeyword] = useState('')

  const groups = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return PALETTE_GROUPS.map((group) => ({
      key: group.key,
      title: group.title,
      items: group.items.filter((item) => {
        if (!sshDeployEnabled && item.type === 'ssh_deploy') return false
        if (!q) return true
        return `${item.label} ${item.desc} ${item.type}`.toLowerCase().includes(q)
      }),
    })).filter((g) => g.items.length > 0)
  }, [sshDeployEnabled, keyword])

  const content = (
    <div className="ud-node-picker-panel" onClick={(e) => e.stopPropagation()}>
      <div className="ud-node-picker-head">
        <span>{title}</span>
        <Input
          size="small"
          allowClear
          prefix={<SearchOutlined />}
          placeholder="搜索节点类型…"
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          className="ud-node-picker-search"
        />
      </div>
      <div className="ud-node-picker-scroll">
        {groups.length === 0 ? (
          <div className="ud-node-picker-empty">未找到匹配的节点类型</div>
        ) : (
          groups.map((group) => (
            <div key={group.key} className="ud-node-picker-group">
              <div className="ud-node-picker-group-title">{group.title}</div>
              <div className="ud-node-picker-grid">
                {group.items.map((item) => {
                  const Icon = item.icon
                  return (
                    <button
                      key={item.key}
                      type="button"
                      className="ud-node-picker-card"
                      onClick={() => {
                        setOpen(false)
                        setKeyword('')
                        onPick({ type: item.type, presetKey: item.key })
                      }}
                    >
                      <span
                        className="ud-topo-pick-icon"
                        style={{
                          background: `color-mix(in srgb, ${item.color} 15%, transparent)`,
                          color: item.color,
                        }}
                      >
                        <Icon aria-hidden="true" />
                      </span>
                      <span className="ud-topo-pick-text">
                        <strong>{item.label}</strong>
                        <small>{item.desc}</small>
                      </span>
                    </button>
                  )
                })}
              </div>
            </div>
          ))
        )}
      </div>
    </div>
  )

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next)
        if (!next) setKeyword('')
      }}
      trigger="click"
      placement="bottom"
      arrow={false}
      overlayClassName="ud-node-picker-popover"
      content={content}
    >
      {children}
    </Popover>
  )
}
