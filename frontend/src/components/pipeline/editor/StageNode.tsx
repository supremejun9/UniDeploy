import { memo, useState } from 'react'
import type { NodeProps } from '@xyflow/react'
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import { Button, Dropdown, Input, Tooltip } from 'antd'
import { STAGE_HEADER_H } from './stageModel'
import { NODE_TYPE_META } from '../dagMeta'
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

  if (!interactive) {
    return (
      <div className="ud-dag-lane ud-dag-lane-readonly" data-testid={`stage-col-${data.name}`} style={{ height: data.height }}>
        <div className="ud-dag-lane-head" style={{ height: STAGE_HEADER_H }}>
          <span className="ud-dag-truncate" title={data.name} data-testid={`stage-title-${data.name}`}>{data.name}</span>
          <small>{data.childCount} 任务</small>
        </div>
      </div>
    )
  }

  return (
    <div
      data-testid={`stage-col-${data.name}`}
      className="ud-dag-lane ud-dag-lane-editable"
      style={{ height: data.height }}
    >
      <div className="ud-dag-lane-head nodrag nowheel" style={{ height: STAGE_HEADER_H }}>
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
        <small>{data.childCount} 节点</small>
        {interactive && (
          <Tooltip title={data.childCount > 0 ? '请先移走或删除列内节点' : '删除该空阶段'}>
            <Button
              type="text"
              size="small"
              data-testid={`stage-delete-${data.name}`}
              disabled={data.childCount > 0}
              icon={<DeleteOutlined style={{ fontSize: 12 }} />}
              onClick={() => ctx?.removeStage(id)}
              danger
              aria-label={`删除阶段 ${data.name}`}
            />
          </Tooltip>
        )}
      </div>

      {/* 行槽区域：业务节点由 React Flow 叠放，这里只留弹性空隙 */}

      {/* 底部占位框：点击选类型向该列添加节点，也是拖入落点；只读视图隐藏 */}
      {interactive && (
        <div className="nodrag" style={{ marginTop: 'auto', padding: '0 12px 12px' }}>
          <Dropdown menu={menu} trigger={['click']}>
            <button type="button" data-testid={`stage-add-${data.name}`} className="ud-stage-add">
              <PlusOutlined aria-hidden="true" />
              添加节点
            </button>
          </Dropdown>
        </div>
      )}
    </div>
  )
}

export default memo(StageNode)
