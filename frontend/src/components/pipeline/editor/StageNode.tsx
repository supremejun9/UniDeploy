import { memo, useState } from 'react'
import type { NodeProps } from '@xyflow/react'
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import { Button, Dropdown, Input, Tag, Tooltip } from 'antd'
import { COL_WIDTH } from './stageModel'
import { NODE_TYPE_META } from '../dagMeta'
import { NODE_CARD_RADIUS } from '../nodeCardStyle'
import { colors } from '../../../theme/tokens'
import { useOptionalStagedFlow } from './useStagedFlow'
import type { StageFlowNode } from './types'

/**
 * 泳道阶段列（group 节点）：浅灰底纹虚线框 + 列头（双击重命名/删除）+ 底部「+ 添加节点」占位框。
 * 业务节点通过 parentId 叠放其上，松手后由 useStagedFlow 归一化吸附到行槽。
 * 列头/按钮区域带 nodrag，避免交互误触发整列拖动。
 * 无 StagedFlowProvider 时（运行视图复用）自动只读：隐藏重命名/删除/添加入口。
 * memo：运行视图中阶段列数据不变时跳过重渲染。
 */
function StageNode({ id, data }: NodeProps<StageFlowNode>) {
  const ctx = useOptionalStagedFlow()
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(data.name)
  const interactive = ctx !== null

  const beginEdit = () => {
    if (!interactive) return
    setDraft(data.name)
    setEditing(true)
  }
  const commitEdit = () => {
    setEditing(false)
    if (interactive && draft.trim() !== data.name) ctx?.renameStage(id, draft)
  }

  const menu = {
    items: Object.values(NODE_TYPE_META).map((meta) => ({
      key: meta.type,
      label: (
        <span>
          <span style={{ color: meta.color, marginRight: 6 }}>
            {(() => {
              const Icon = meta.icon
              return <Icon />
            })()}
          </span>
          {meta.label}
        </span>
      ),
    })),
    onClick: ({ key }: { key: string }) => ctx?.addNodeToStage(id, { type: key as never }),
  }

  return (
    <div
      data-testid={`stage-col-${data.name}`}
      style={{
        width: COL_WIDTH,
        height: data.height,
        borderRadius: NODE_CARD_RADIUS,
        border: '1.5px dashed rgba(100,116,139,0.38)',
        background: 'rgba(241,245,249,0.66)',
        display: 'flex',
        flexDirection: 'column',
        boxShadow: 'inset 0 1px 6px rgba(148,163,184,0.12)',
      }}
    >
      {/* 列头：名称 + 节点数 + 删除 */}
      <div
        className="nodrag nowheel"
        style={{
          height: 44,
          display: 'flex',
          alignItems: 'center',
          gap: 6,
          padding: '0 8px 0 14px',
          borderBottom: '1px dashed rgba(100,116,139,0.28)',
        }}
      >
        {editing ? (
          <Input
            data-testid={`stage-rename-input-${data.name}`}
            size="small"
            autoFocus
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onBlur={commitEdit}
            onPressEnter={(e) => (e.target as HTMLInputElement).blur()}
            style={{ flex: 1, minWidth: 0 }}
          />
        ) : (
          <Tooltip title="双击重命名阶段" mouseEnterDelay={0.6}>
            <span
              data-testid={`stage-title-${data.name}`}
              onDoubleClick={beginEdit}
              style={{
                flex: 1,
                minWidth: 0,
                fontWeight: 600,
                fontSize: 13,
                color: '#334155',
                cursor: 'text',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {data.name}
            </span>
          </Tooltip>
        )}
        <Tag style={{ margin: 0, fontSize: 10, lineHeight: '16px' }}>{data.childCount}</Tag>
        {interactive && (
          <Tooltip title={data.childCount > 0 ? '请先移走或删除列内节点' : '删除该空阶段'}>
            <Button
              type="text"
              size="small"
              data-testid={`stage-delete-${data.name}`}
              disabled={data.childCount > 0}
              icon={<DeleteOutlined style={{ fontSize: 12 }} />}
              onClick={() => ctx?.removeStage(id)}
              style={{ color: data.childCount > 0 ? undefined : colors.error }}
            />
          </Tooltip>
        )}
      </div>

      {/* 行槽区域：业务节点由 React Flow 叠放，这里只留弹性空隙 */}

      {/* 底部占位框：点击选类型向该列添加节点，也是拖入落点；只读视图隐藏 */}
      {interactive && (
        <div className="nodrag" style={{ marginTop: 'auto', padding: '0 12px 12px' }}>
          <Dropdown menu={menu} trigger={['click']}>
            <div
              data-testid={`stage-add-${data.name}`}
              style={{
                height: 44,
                borderRadius: 8,
                border: '1.5px dashed rgba(100,116,139,0.45)',
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                gap: 4,
                color: '#64748B',
                fontSize: 12,
                cursor: 'pointer',
                background: 'rgba(255,255,255,0.5)',
                userSelect: 'none',
              }}
            >
              <PlusOutlined style={{ fontSize: 12 }} />
              添加节点
            </div>
          </Dropdown>
        </div>
      )}
    </div>
  )
}

export default memo(StageNode)
