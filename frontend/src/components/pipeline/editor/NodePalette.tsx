import { PALETTE_GROUPS } from '../dagMeta'
import type { PaletteItem } from '../dagMeta'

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

/** 左侧节点库：按「基础任务 / 构建与测试 / 部署」平铺分组，拖拽到画布阶段列添加节点 */
export default function NodePalette() {
  return (
    <aside className="ud-palette" data-testid="node-palette">
      <div className="ud-palette-head">
        <span>节点库</span>
        <span className="ud-palette-head-hint">拖拽添加</span>
      </div>
      {PALETTE_GROUPS.map((group) => (
        <section key={group.key}>
          <div className="ud-palette-group">{group.title}</div>
          <div className="ud-palette-list">
            {group.items.map((item) => (
              <PaletteCard key={item.key} item={item} />
            ))}
          </div>
        </section>
      ))}
    </aside>
  )
}
