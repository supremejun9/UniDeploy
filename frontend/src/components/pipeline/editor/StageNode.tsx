import { memo, useContext, useState } from 'react'
import type { NodeProps } from '@xyflow/react'
import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import { Dropdown, Input } from 'antd'
import { NODE_TYPE_META } from '../dagMeta'
import { SSHDeployFeatureContext, useOptionalStagedFlow } from './useStagedFlow'
import type { StageFlowNode } from './types'

/**
 * 泳道阶段列（group 节点）：虚线圆角框 + 左上角阶段名/计数 + 右上角「添加节点」。
 * 业务节点由 React Flow 作为子节点叠放在 y = 阶段头高位置，横向排列。
 * 无 StagedFlowProvider 时（运行视图复用）自动只读：只展示阶段名与任务数。
 */
function StageNode({ id, data }: NodeProps<StageFlowNode>) {
  const ctx = useOptionalStagedFlow()
  const sshDeployEnabled = useContext(SSHDeployFeatureContext)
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
    items: Object.values(NODE_TYPE_META)
      .filter((meta) => sshDeployEnabled || meta.type !== 'ssh_deploy')
      .map((meta) => ({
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
      className="ud-dag-lane"
      style={{ height: data.height }}
    >
      <div className="ud-dag-lane-head nodrag nowheel">
        <div className="ud-dag-lane-title">
          {editing ? (
            <Input
              data-testid={`stage-rename-input-${data.name}`}
              size="small"
              autoFocus
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              onBlur={commitEdit}
              onPressEnter={(e) => (e.target as HTMLInputElement).blur()}
              style={{ width: 152, height: 22 }}
            />
          ) : (
            <span
              className="ud-dag-lane-name"
              data-testid={`stage-title-${data.name}`}
              onDoubleClick={beginEdit}
              title={interactive ? '双击重命名阶段' : data.name}
            >
              {data.name}
            </span>
          )}
          {interactive && (
            <>
              <button
                type="button"
                className="ud-dag-stage-del"
                data-testid={`stage-delete-${data.name}`}
                disabled={data.childCount > 0}
                title={data.childCount > 0 ? '请先移走或删除列内节点' : '删除该空阶段'}
                aria-label={`删除阶段 ${data.name}`}
                onClick={() => ctx?.removeStage(id)}
              >
                <DeleteOutlined aria-hidden="true" />
              </button>
              <Dropdown menu={menu} trigger={['click']}>
                <button
                  type="button"
                  data-testid={`stage-add-${data.name}`}
                  className="ud-dag-lane-add nodrag"
                  title="加入当前阶段；同阶段可用连线定义先后，不连线则并行执行"
                >
                  <PlusOutlined aria-hidden="true" /> 添加
                </button>
              </Dropdown>
            </>
          )}
        </div>
        <div className="ud-dag-lane-sub">
          {data.childCount} {interactive ? '节点 · 可串行/并行' : '任务'}
          {!interactive && data.failedCount ? ` · ${data.failedCount} 失败` : ''}
        </div>
      </div>
    </div>
  )
}

export default memo(StageNode)
