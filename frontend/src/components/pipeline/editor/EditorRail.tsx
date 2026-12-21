import { PlusOutlined } from '@ant-design/icons'
import DagOutline from '../DagOutline'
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
  focusViewport: (id: string) => void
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
  focusViewport,
}: EditorRailProps) {
  return (
    <aside className="ud-dag-rail" aria-label="节点导航" hidden={isMobile && graphVisible}>
      <div className="ud-dag-panel-head">
        <h2>编排大纲</h2>
        <div className="ud-dag-panel-actions">
          {!isMobile && (
            <button type="button" className="ud-dag-panel-link" onClick={() => setRailCollapsed((v) => !v)}>
              {railCollapsed ? '展开' : '可折叠'}
            </button>
          )}
        </div>
      </div>
      <DagOutline groups={outlineGroups} selectedId={flow.selectedId} keyword={keyword} onSearch={setKeyword}
        onSelect={selectFromRail} emptyText="添加阶段后，点击阶段右上角「添加节点」。" variant="editor" />
      <button
        type="button"
        className="ud-dag-add-stage"
        data-testid="add-stage"
        onClick={() => {
          const id = flow.addStage()
          // 新阶段追加在最右侧，等节点挂载后平移视口，避免「点了没反应」
          window.setTimeout(() => focusViewport(id), 60)
        }}
      >
        <PlusOutlined aria-hidden="true" /> 添加阶段
      </button>
    </aside>
  )
}
