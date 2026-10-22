import { Card, Tag, Typography } from 'antd'
import { NODE_TYPE_META } from '../dagMeta'
import type { PipelineNodeType } from '../../../types/pipeline'

const ORDER: PipelineNodeType[] = ['shell', 'buildkit', 'argocd_deploy']

/** 左侧节点库：三种节点卡片，HTML5 拖拽到画布生成节点（类型写入 dataTransfer） */
export default function NodePalette() {
  return (
    <Card
      size="small"
      title="节点库"
      styles={{ body: { display: 'flex', flexDirection: 'column', gap: 10 } }}
      style={{ width: 200, flexShrink: 0 }}
    >
      {ORDER.map((type) => {
        const meta = NODE_TYPE_META[type]
        const Icon = meta.icon
        return (
          <div
            key={type}
            data-testid={`palette-${type}`}
            draggable
            onDragStart={(e) => {
              e.dataTransfer.setData('application/unideploy-node-type', type)
              e.dataTransfer.effectAllowed = 'move'
            }}
            style={{
              border: '1px dashed rgba(0,0,0,0.13)',
              borderRadius: 10,
              padding: '10px 12px',
              display: 'flex',
              alignItems: 'center',
              gap: 8,
              cursor: 'grab',
              background: 'rgba(255,255,255,0.7)',
            }}
          >
            <span style={{ color: meta.color, fontSize: 16 }}>
              <Icon />
            </span>
            <div style={{ minWidth: 0 }}>
              <Typography.Text strong style={{ fontSize: 12, display: 'block' }}>
                {meta.label}
              </Typography.Text>
              <Tag style={{ fontSize: 10, lineHeight: '16px', marginTop: 2 }}>{type}</Tag>
            </div>
          </div>
        )
      })}
      <Typography.Text type="secondary" style={{ fontSize: 11 }}>
        拖拽到画布添加节点；连线方向即依赖方向（上游 → 下游）
      </Typography.Text>
    </Card>
  )
}
