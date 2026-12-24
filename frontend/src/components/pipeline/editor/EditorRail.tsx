import { PlusOutlined } from '@ant-design/icons'
import DagOutline from '../DagOutline'
import { NodePickerPopover } from './nodePickerMenu'
import { useStagedFlow } from './useStagedFlow'

type StagedFlow = ReturnType<typeof useStagedFlow>
type OutlineGroups = Parameters<typeof DagOutline>[0]['groups']

interface EditorRailProps {
  flow: StagedFlow
  outlineGroups: OutlineGroups
  keyword: string
  setKeyword: (v: string) => void
  selectFromRail: (id: string) => void
  railCollapsed: boolean
  setRailCollapsed: (action: boolean | ((v: boolean) => boolean)) => void
  isMobile: boolean
  graphVisible: boolean
  sshDeployEnabled: boolean
  lastLayerIndex: number
}

export default function EditorRail({
  flow,
  outlineGroups,
  keyword,
  setKeyword,
  selectFromRail,
  railCollapsed,
  setRailCollapsed,
  isMobile,
  graphVisible,
  sshDeployEnabled,
  lastLayerIndex,
}: EditorRailProps) {
  const handlePickTail = (spec: Parameters<typeof flow.insertSerialAfterLayer>[1]) => {
    const id = flow.insertSerialAfterLayer(lastLayerIndex, spec)
    if (id) selectFromRail(id)
  }

  return (
    <aside className="ud-dag-rail" aria-label="节点导航" hidden={isMobile && graphVisible}>
      <div className="ud-dag-panel-head">
        <h2>执行大纲</h2>
        <div className="ud-dag-panel-actions">
          {!isMobile && (
            <button type="button" className="ud-dag-panel-link" onClick={() => setRailCollapsed((v) => !v)}>
              {railCollapsed ? '展开' : '收起'}
            </button>
          )}
        </div>
      </div>
      <DagOutline
        groups={outlineGroups}
        selectedId={flow.selectedId}
        keyword={keyword}
        onSearch={setKeyword}
        onSelect={selectFromRail}
        emptyText="点击下方「追加节点」或在画布中从模板开始。"
        variant="editor"
      />
      <NodePickerPopover sshDeployEnabled={sshDeployEnabled} title="追加下一步串行节点" onPick={handlePickTail}>
        <button type="button" className="ud-dag-add-stage" data-testid="add-node-tail">
          <PlusOutlined aria-hidden="true" /> 追加下一步节点
        </button>
      </NodePickerPopover>
    </aside>
  )
}
