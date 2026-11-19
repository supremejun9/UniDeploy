import { useMemo, useState } from 'react'
import { Collapse, Input } from 'antd'
import { SearchOutlined } from '@ant-design/icons'
import { PALETTE_GROUPS } from '../dagMeta'
import type { PaletteItem } from '../dagMeta'
import { slate } from '../../../theme/tokens'

/** 节点库卡片：HTML5 拖拽源，类型与变体预设写入 dataTransfer */
function PaletteCard({ item }: { item: PaletteItem }) {
  const Icon = item.icon
  return (
    <div
      data-testid={`palette-${item.key}`}
      draggable
      onDragStart={(e) => {
        e.dataTransfer.setData('application/unideploy-node-type', item.type)
        e.dataTransfer.setData('application/unideploy-node-preset', item.key)
        e.dataTransfer.effectAllowed = 'move'
      }}
      className="ud-palette-card"
    >
      <span className="ud-palette-icon" style={{ background: `${item.color}1A`, color: item.color }}>
        <Icon />
      </span>
      <div style={{ minWidth: 0, flex: 1 }}>
        <div className="ud-palette-name">{item.label}</div>
        <div className="ud-palette-desc">{item.desc}</div>
      </div>
    </div>
  )
}

/** 左侧节点库：Collapse 折叠分组（默认全展开）+ 顶部搜索过滤；搜索时强制展开有命中的分组 */
export default function NodePalette() {
  const [keyword, setKeyword] = useState('')
  const [openKeys, setOpenKeys] = useState<string[]>(PALETTE_GROUPS.map((g) => g.key))
  const kw = keyword.trim().toLowerCase()
  const groups = useMemo(
    () =>
      PALETTE_GROUPS.map((group) => ({
        ...group,
        items: kw
          ? group.items.filter(
              (i) => i.label.toLowerCase().includes(kw) || i.desc.toLowerCase().includes(kw) || i.key.toLowerCase().includes(kw),
            )
          : group.items,
      })).filter((group) => group.items.length > 0),
    [kw],
  )
  const activeKeys = kw ? PALETTE_GROUPS.map((g) => g.key) : openKeys
  return (
    <aside className="ud-palette" data-testid="node-palette">
      <div className="ud-palette-head">
        <span>节点库</span>
        <span className="ud-palette-head-hint">拖拽添加</span>
      </div>
      <Input
        data-testid="palette-search"
        allowClear
        size="small"
        prefix={<SearchOutlined style={{ color: slate[400] }} />}
        placeholder="搜索节点"
        value={keyword}
        onChange={(e) => setKeyword(e.target.value)}
        style={{ marginBottom: 10 }}
      />
      {groups.length === 0 && <div style={{ fontSize: 12, color: slate[400], textAlign: 'center', padding: '12px 0' }}>无匹配节点</div>}
      <Collapse
        ghost
        size="small"
        className="ud-palette-collapse"
        activeKey={activeKeys}
        onChange={setOpenKeys}
        items={groups.map((group) => ({
          key: group.key,
          label: <span className="ud-palette-group">{group.title}</span>,
          children: (
            <div className="ud-palette-list">
              {group.items.map((item) => (
                <PaletteCard key={item.key} item={item} />
              ))}
            </div>
          ),
        }))}
      />
    </aside>
  )
}
