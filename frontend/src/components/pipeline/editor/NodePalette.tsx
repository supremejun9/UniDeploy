import { Card, Collapse, Tag, Typography } from 'antd'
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
      style={{
        border: `1px dashed ${item.color}44`,
        borderRadius: 10,
        padding: '9px 12px',
        display: 'flex',
        alignItems: 'center',
        gap: 8,
        cursor: 'grab',
        background: 'rgba(255,255,255,0.7)',
      }}
    >
      <span
        style={{
          width: 26,
          height: 26,
          borderRadius: 7,
          background: `${item.color}14`,
          color: item.color,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          fontSize: 14,
          flexShrink: 0,
        }}
      >
        <Icon />
      </span>
      <div style={{ minWidth: 0, flex: 1 }}>
        <Typography.Text strong style={{ fontSize: 12, display: 'block' }}>
          {item.label}
        </Typography.Text>
        <Tag style={{ fontSize: 10, lineHeight: '16px', marginTop: 2, color: item.color, borderColor: `${item.color}55` }}>
          {item.prefix}
        </Tag>
      </div>
    </div>
  )
}

/** 左侧节点库：按「基础任务 / 构建与测试 / 部署」三类折叠面板组织，拖拽到泳道列添加节点 */
export default function NodePalette() {
  return (
    <Card
      size="small"
      title="节点库"
      styles={{ body: { padding: '4px 8px 8px' } }}
      style={{ width: 200, flexShrink: 0 }}
    >
      <Collapse
        ghost
        size="small"
        defaultActiveKey={PALETTE_GROUPS.map((g) => g.key)}
        items={PALETTE_GROUPS.map((group) => ({
          key: group.key,
          label: (
            <Typography.Text strong style={{ fontSize: 12 }}>
              {group.title}
              <Tag style={{ marginLeft: 6, fontSize: 10, lineHeight: '16px' }}>{group.items.length}</Tag>
            </Typography.Text>
          ),
          children: (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
              {group.items.map((item) => (
                <PaletteCard key={item.key} item={item} />
              ))}
            </div>
          ),
        }))}
      />
      <Typography.Text type="secondary" style={{ fontSize: 11, padding: '0 4px', display: 'block' }}>
        拖拽到目标阶段列添加节点；连线方向即依赖方向（上游阶段 → 下游阶段）
      </Typography.Text>
    </Card>
  )
}
