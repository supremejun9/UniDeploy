import { useMemo, useState } from 'react'
import { Collapse, Input, Select } from 'antd'
import { PlusOutlined, SearchOutlined } from '@ant-design/icons'
import type { Stage } from './stageModel'
import { PALETTE_GROUPS } from '../dagMeta'
import type { PaletteItem } from '../dagMeta'

function PaletteCard({ item, onAdd, noStage, touch }: {
  item: PaletteItem
  onAdd?: (item: PaletteItem) => void
  noStage: boolean
  touch: boolean
}) {
  const Icon = item.icon
  return (
    <button
      type="button"
      data-testid={`palette-${item.key}`}
      aria-label={`添加${item.label}节点`}
      disabled={noStage}
      draggable={!noStage && !touch}
      onClick={() => onAdd?.(item)}
      onDragStart={(e) => {
        e.dataTransfer.setData('application/unideploy-node-type', item.type)
        e.dataTransfer.setData('application/unideploy-node-preset', item.key)
        e.dataTransfer.effectAllowed = 'move'
      }}
      className="ud-palette-card"
    >
      <span className="ud-palette-icon" style={{ background: `${item.color}1A`, color: item.color }} aria-hidden="true">
        <Icon />
      </span>
      <span className="ud-dag-outline-copy">
        <strong className="ud-palette-name">{item.label}</strong>
        <small className="ud-palette-desc">{item.desc}</small>
      </span>
      {onAdd && <PlusOutlined className="ud-palette-head-hint" aria-hidden="true" />}
    </button>
  )
}

/** 左侧节点库：Collapse 折叠分组（默认全展开）+ 顶部搜索过滤；搜索时强制展开有命中的分组 */
export default function NodePalette({
  stages,
  selectedStageId,
  onAdd,
  touch = false,
  sshDeployEnabled = true,
}: {
  stages?: Stage[]
  selectedStageId?: string
  onAdd?: (stageId: string, item: PaletteItem) => void
  touch?: boolean
  sshDeployEnabled?: boolean
}) {
  const [targetId, setTargetId] = useState<string>()
  const activeStage = stages?.find((stage) => stage.id === targetId || (!targetId && stage.id === selectedStageId))?.id ?? stages?.[0]?.id
  const add = activeStage && onAdd ? (item: PaletteItem) => onAdd(activeStage, item) : undefined
  const [keyword, setKeyword] = useState('')
  const [openKeys, setOpenKeys] = useState<string[]>(PALETTE_GROUPS.map((g) => g.key))
  const kw = keyword.trim().toLowerCase()
  const groups = useMemo(
    () =>
      PALETTE_GROUPS.map((group) => ({
        ...group,
        items: group.items.filter((i) => {
          if (!sshDeployEnabled && i.type === 'ssh_deploy') return false
          if (!kw) return true
          return i.label.toLowerCase().includes(kw) || i.desc.toLowerCase().includes(kw) || i.key.toLowerCase().includes(kw)
        }),
      })).filter((group) => group.items.length > 0),
    [kw, sshDeployEnabled],
  )
  const activeKeys = kw ? PALETTE_GROUPS.map((g) => g.key) : openKeys
  return (
    <div className="ud-palette" data-testid="node-palette">
      <Input
        data-testid="palette-search"
        type="search"
        aria-label="搜索节点类型"
        allowClear
        prefix={<SearchOutlined aria-hidden="true" />}
        placeholder="搜索节点类型"
        value={keyword}
        onChange={(e) => setKeyword(e.target.value)}
      />
      {stages && (
        <div className="ud-dag-palette-target">
          <label id="dag-palette-stage">添加到阶段</label>
          <Select
            aria-labelledby="dag-palette-stage"
            value={activeStage}
            onChange={setTargetId}
            disabled={stages.length === 0}
            placeholder="请先添加阶段"
            options={stages.map((stage) => ({ label: stage.name, value: stage.id }))}
          />
          <span>{touch ? '轻触卡片添加' : '点击卡片添加，或拖到画布中的目标阶段'}</span>
        </div>
      )}
      {groups.length === 0 && <div className="ud-dag-empty" role="status">无匹配节点</div>}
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
                <PaletteCard key={item.key} item={item} onAdd={add} noStage={!!stages && !activeStage} touch={touch} />
              ))}
            </div>
          ),
        }))}
      />
    </div>
  )
}
