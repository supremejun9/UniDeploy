import { PlusOutlined } from '@ant-design/icons'
import { Dropdown } from 'antd'
import type { MenuProps } from 'antd'
import DagOutline from '../DagOutline'
import { PALETTE_GROUPS } from '../dagMeta'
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
  const menu: MenuProps = {
    items: PALETTE_GROUPS.map((group) => ({
      type: 'group' as const,
      key: group.key,
      label: group.title,
      children: group.items
        .filter((item) => sshDeployEnabled || item.type !== 'ssh_deploy')
        .map((item) => {
          const Icon = item.icon
          return {
            key: item.key,
            label: (
              <span className="ud-topo-pick-item">
                <span
                  className="ud-topo-pick-icon"
                  style={{
                    background: `color-mix(in srgb, ${item.color} 15%, transparent)`,
                    color: item.color,
                  }}
                >
                  <Icon aria-hidden="true" />
                </span>
                <span className="ud-topo-pick-text">
                  <strong>{item.label}</strong>
                  <small>{item.desc}</small>
                </span>
              </span>
            ),
            onClick: () => {
              const id = flow.insertSerialAfterLayer(lastLayerIndex, {
                type: item.type,
                presetKey: item.key,
              })
              if (id) selectFromRail(id)
            },
          }
        }),
    })),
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
      <Dropdown menu={menu} trigger={['click']}>
        <button type="button" className="ud-dag-add-stage" data-testid="add-node-tail">
          <PlusOutlined aria-hidden="true" /> 追加下一步节点
        </button>
      </Dropdown>
    </aside>
  )
}
