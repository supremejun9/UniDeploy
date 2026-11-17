import { memo, useState } from 'react'
import type { NodeProps } from '@xyflow/react'
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import { Button, Dropdown, Input, Tooltip } from 'antd'
import { COL_WIDTH, STAGE_HEADER_H } from './stageModel'
import { NODE_TYPE_META } from '../dagMeta'
import { colors, slate } from '../../../theme/tokens'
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

  // 只读（运行视图）：无实体容器，点阵网格穿透，仅悬浮标题胶囊
  if (!interactive) {
    return (
      <div
        data-testid={`stage-col-${data.name}`}
        style={{ width: COL_WIDTH, height: data.height, position: 'relative' }}
      >
        <div
          className="nodrag"
          style={{
            height: STAGE_HEADER_H,
            display: 'flex',
            alignItems: 'center',
            gap: 6,
            padding: '0 14px',
          }}
        >
          <span
            data-testid={`stage-title-${data.name}`}
            style={{
              display: 'inline-flex',
              alignItems: 'baseline',
              gap: 6,
              padding: '4px 12px',
              borderRadius: 999,
              background: 'var(--ud-chip-bg)',
              backdropFilter: 'blur(6px)',
              border: '1px solid var(--ud-chip-border)',
              maxWidth: '100%',
              overflow: 'hidden',
            }}
          >
            <span
              style={{
                fontWeight: 700,
                fontSize: 12,
                color: 'var(--ud-text-primary)',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {data.name}
            </span>
            <span style={{ fontSize: 10, color: 'var(--ud-text-tertiary)', flexShrink: 0 }}>{data.childCount} 任务</span>
          </span>
        </div>
      </div>
    )
  }

  return (
    <div
      data-testid={`stage-col-${data.name}`}
      style={{
        width: COL_WIDTH,
        height: data.height,
        borderRadius: 16,
        border: '1px solid var(--ud-chip-border)',
        background: 'var(--ud-node-bg)',
        display: 'flex',
        flexDirection: 'column',
        boxShadow: '0 1px 2px rgba(15,23,42,0.05)',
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
          borderBottom: '1px solid var(--ud-border-soft)',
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
                fontWeight: 700,
                fontSize: 12,
                color: 'var(--ud-text-primary)',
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
        <span style={{ fontSize: 10, color: slate[400], flexShrink: 0 }}>{data.childCount} 任务</span>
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
              className="ud-stage-add"
              style={{
                height: 36,
                borderRadius: 10,
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                gap: 4,
                fontSize: 12,
                cursor: 'pointer',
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
