import {
  Background,
  BackgroundVariant,
  MiniMap,
  Panel,
  ReactFlow,
} from '@xyflow/react'
import { BulbOutlined, CloseOutlined, PlusOutlined, QuestionOutlined } from '@ant-design/icons'
import { Button } from 'antd'
import EmptyState from '../../EmptyState'
import { useStagedFlow, NodeIssuesContext, SSHDeployFeatureContext } from './useStagedFlow'
import { StagedFlowProvider } from './StagedFlowProvider'
import CanvasNode from './CanvasNode'
import SameStageEdge from './SameStageEdge'
import StageNode from './StageNode'
import DagCanvasTools from '../DagCanvasTools'
import { metaOfNode } from '../dagMeta'
import { DAG_MIN_ZOOM } from '../useDagViewport'
import { hexToRgba, slate } from '../../../theme/tokens'
import { useThemeStore } from '../../../stores/themeStore'
import { usePlatformFeatures } from '../../../api/features'
import type { DagFlowNode } from './types'

const nodeTypes = { dagNode: CanvasNode, stage: StageNode }
const edgeTypes = { sameStage: SameStageEdge }

/** MiniMap 显示阈值：节点数超过才渲染缩略导航，小画布不占右上空间 */
const MINIMAP_MIN_NODES = 8

type StagedFlow = ReturnType<typeof useStagedFlow>
type PlatformFeatures = ReturnType<typeof usePlatformFeatures>

interface EditorCanvasProps {
  flow: StagedFlow
  stageCount: number
  nodeCount: number
  isMobile: boolean
  graphVisible: boolean
  railCollapsed: boolean
  setRailCollapsed: (v: boolean) => void
  features: PlatformFeatures
  helpOpen: boolean
  setHelpOpen: (v: boolean) => void
  setShortcutsOpen: (v: boolean) => void
  onCanvasKeyDown: (e: React.KeyboardEvent) => void
  onCanvasDoubleClick: (e: React.MouseEvent) => void
  onConnect: NonNullable<ReactFlowProps['onConnect']>
  onConnectEnd: NonNullable<ReactFlowProps['onConnectEnd']>
  onDrop: NonNullable<ReactFlowProps['onDrop']>
  onNodeDragStop: NonNullable<ReactFlowProps['onNodeDragStop']>
  fitGraph: () => void
  revealProperties: () => void
  issuesByNode?: Map<string, string[]>
}

type ReactFlowProps = Parameters<typeof ReactFlow>[0]

export default function EditorCanvas({
  flow,
  stageCount,
  nodeCount,
  isMobile,
  graphVisible,
  railCollapsed,
  setRailCollapsed,
  features,
  helpOpen,
  setHelpOpen,
  setShortcutsOpen,
  onCanvasKeyDown,
  onCanvasDoubleClick,
  onConnect,
  onConnectEnd,
  onDrop,
  onNodeDragStop,
  fitGraph,
  revealProperties,
  issuesByNode,
}: EditorCanvasProps) {
  const resolvedMode = useThemeStore((s) => s.resolvedMode)
  const isDark = resolvedMode === 'dark'
  return (
    <section className="ud-dag-center" aria-label="编辑依赖画布" hidden={!graphVisible}>
      <div className="ud-dag-panel-head">
        <div className="ud-dag-canvas-title">
          <b>依赖画布</b>
          <span className="ud-dag-pill">左 → 右</span>
        </div>
        <div className="ud-dag-canvas-title">
          <span>{flow.model.edgePairs.length} 条依赖</span>
          {!isMobile && railCollapsed && (
            <button type="button" className="ud-dag-pill ud-dag-pill-button" onClick={() => setRailCollapsed(false)}>
              显示大纲
            </button>
          )}
          <button
            type="button"
            className="ud-dag-pill ud-dag-pill-button"
            data-testid="auto-layout"
            disabled={!nodeCount}
            title="按依赖深度整理各阶段列内节点顺序"
            onClick={() => {
              flow.reorderRowsByDeps()
              if (graphVisible) fitGraph()
            }}
          >
            自动布局
          </button>
        </div>
      </div>
      <div
        data-testid="dag-canvas"
        className="ud-dag-viewport ud-dag-editor-viewport"
        tabIndex={0}
        aria-label="编排画布，按问号查看快捷键"
        onKeyDown={onCanvasKeyDown}
        onDoubleClick={onCanvasDoubleClick}
      >
      <SSHDeployFeatureContext.Provider value={features.ssh_deploy_enabled}>
      <NodeIssuesContext.Provider value={issuesByNode ?? new Map()}>
      <StagedFlowProvider value={flow}>
        <div style={{ position: 'relative', height: '100%' }}>
          {stageCount === 0 && (
            <div
              data-testid="canvas-empty-guide"
              style={{
                position: 'absolute',
                inset: 0,
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                pointerEvents: 'none',
                zIndex: 5,
              }}
            >
              <EmptyState description="先添加阶段，再从节点库点击或拖入第一个节点。" kind="dag" />
            </div>
          )}
          <ReactFlow
            nodes={flow.flowNodes}
            edges={flow.flowEdges}
            onNodesChange={flow.onNodesChange}
            onEdgesChange={flow.onEdgesChange}
            onDelete={flow.onDelete}
            onConnect={onConnect}
            onConnectEnd={onConnectEnd}
            onDrop={onDrop}
            onDragOver={(e) => {
              e.preventDefault()
              e.dataTransfer.dropEffect = 'move'
            }}
            onNodeClick={(_, node) => {
              flow.select(node.type === 'dagNode' ? node.id : null)
              if (isMobile && node.type === 'dagNode') revealProperties()
            }}
            multiSelectionKeyCode={null}
            selectionKeyCode={null}
            onNodeDragStop={onNodeDragStop}
            onPaneClick={() => flow.select(null)}
            nodeTypes={nodeTypes}
            edgeTypes={edgeTypes}
            minZoom={DAG_MIN_ZOOM}
            connectionRadius={48}
            // 禁用内置双击缩放，双击空白行为统一由 setCenter 接管
            zoomOnDoubleClick={false}
            deleteKeyCode={['Backspace', 'Delete']}
            defaultEdgeOptions={{ type: 'smoothstep' }}
          >
            <Background variant={BackgroundVariant.Dots} gap={16} size={1} color="var(--ud-border-strong)" />
            {!isMobile && nodeCount > MINIMAP_MIN_NODES && (
              <MiniMap
                position="top-right"
                pannable
                zoomable
                bgColor={isDark ? hexToRgba(slate[900], 0.88) : hexToRgba(slate[100], 0.85)}
                maskColor={isDark ? hexToRgba(slate[700], 0.55) : hexToRgba(slate[200], 0.55)}
                nodeColor={(n) =>
                  n.type === 'dagNode'
                    ? metaOfNode((n.data as DagFlowNode['data']).nodeType, (n.data as DagFlowNode['data']).config)
                        .color
                    : isDark
                      ? slate[700]
                      : slate[200]
                }
                nodeStrokeWidth={2}
              />
            )}
            <Panel position="bottom-left">
              <button
                type="button"
                className="ud-dag-canvas-quickstage"
                onClick={() => {
                  flow.addStage()
                  window.requestAnimationFrame(() => fitGraph())
                }}
                title="在画布右侧追加一个新阶段"
              >
                <PlusOutlined /> 新增阶段
              </button>
            </Panel>
            <Panel position="bottom-right">
              {helpOpen ? (
                <div className="ud-canvas-help" data-testid="canvas-help">
                  <div className="ud-canvas-help-head">
                    <span><BulbOutlined /> 连线与操作</span>
                    <Button
                      type="text"
                      size="small"
                      icon={<CloseOutlined />}
                      data-testid="canvas-help-close"
                      onClick={() => setHelpOpen(false)}
                    />
                  </div>
                  <p>从节点右侧圆点拖到目标节点左侧圆点连线（仅限自左向右）；选中连线按 Delete 断开；双击空白处将视口居中到该点。</p>
                  <Button
                    type="link"
                    size="small"
                    data-testid="open-shortcuts"
                    onClick={() => setShortcutsOpen(true)}
                    style={{ padding: 0, height: 'auto' }}
                  >
                    查看全部快捷键（?）
                  </Button>
                </div>
              ) : (
                <button
                  type="button"
                  className="ud-canvas-help-fab"
                  data-testid="canvas-help-toggle"
                  title="连线与操作提示"
                  onClick={() => setHelpOpen(true)}
                >
                  <QuestionOutlined />
                </button>
              )}
            </Panel>
          </ReactFlow>
        </div>
      </StagedFlowProvider>
      </NodeIssuesContext.Provider>
      </SSHDeployFeatureContext.Provider>
      </div>
      <div className="ud-dag-canvas-footer">
        <div className="ud-dag-legend-pill">同阶段可串行/并行 · 跨阶段连线表示阶段顺序</div>
        <DagCanvasTools disabled={!stageCount} onFit={fitGraph} />
      </div>
    </section>
  )
}
