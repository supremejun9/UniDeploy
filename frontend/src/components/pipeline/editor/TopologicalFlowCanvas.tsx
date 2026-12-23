import { Fragment, useMemo, useRef } from 'react'
import {
  AppstoreOutlined,
  CheckCircleFilled,
  DeleteOutlined,
  ExclamationCircleFilled,
  PlusOutlined,
} from '@ant-design/icons'
import { Button, Dropdown, Tooltip } from 'antd'
import type { MenuProps } from 'antd'
import { PALETTE_GROUPS, metaOfNode, nodeSummary } from '../dagMeta'
import { computeTopologicalLayers, type TopologicalNodeSpec } from './topologicalFlow'
import type { StagedFlowApi } from './useStagedFlow'

interface TopologicalFlowCanvasProps {
  flow: StagedFlowApi
  isMobile: boolean
  graphVisible: boolean
  railCollapsed: boolean
  setRailCollapsed: (v: boolean) => void
  sshDeployEnabled: boolean
  issuesByNode: Map<string, string[]>
  onCanvasKeyDown: (e: React.KeyboardEvent) => void
  onOpenTemplates: () => void
  revealProperties: () => void
}

/** 构造节点选择下拉菜单（按基础/构建/部署三组呈现，遵循 ssh_deploy 特性开关） */
function buildNodePickerMenu(
  sshDeployEnabled: boolean,
  onPick: (spec: TopologicalNodeSpec) => void,
): MenuProps {
  const items: NonNullable<MenuProps['items']> = PALETTE_GROUPS.map((group) => ({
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
          onClick: () =>
            onPick({
              type: item.type,
              presetKey: item.key,
            }),
        }
      }),
  }))
  return { items }
}

/**
 * 方案 A：无显式「阶段」· 固定位置自动拓扑横排画布
 * - 按 depends_on 自动计算拓扑列，串行天然从左到右铺开，并行自动在同一列上下对齐
 * - 永远 100% 清晰可读字号，不再出现单列竖排缩成 45% 的怪异视觉
 * - 节点间「+」一键插入串行步骤，每列底部「+ 并行任务」一键加并行分支，删节点自动桥接依赖
 */
export default function TopologicalFlowCanvas({
  flow,
  isMobile,
  graphVisible,
  railCollapsed,
  setRailCollapsed,
  sshDeployEnabled,
  issuesByNode,
  onCanvasKeyDown,
  onOpenTemplates,
  revealProperties,
}: TopologicalFlowCanvasProps) {
  const { nodes, edgePairs } = flow.model
  const layers = useMemo(() => computeTopologicalLayers(nodes, edgePairs), [nodes, edgePairs])
  const viewportRef = useRef<HTMLDivElement>(null)

  const scrollCanvasToEnd = () => {
    requestAnimationFrame(() => {
      const el = viewportRef.current
      if (el) el.scrollTo({ left: el.scrollWidth, behavior: 'smooth' })
    })
  }

  const upstreamMap = useMemo(() => {
    const map = new Map<string, string[]>()
    for (const edge of edgePairs) {
      const list = map.get(edge.target) ?? []
      list.push(edge.source)
      map.set(edge.target, list)
    }
    return map
  }, [edgePairs])

  const handleSelect = (id: string) => {
    flow.select(id)
    if (isMobile) revealProperties()
  }

  return (
    <section className="ud-dag-center" aria-label="编辑依赖画布" hidden={!graphVisible}>
      <div className="ud-dag-panel-head">
        <div className="ud-dag-canvas-title">
          <b>流水线拓扑</b>
          <span className="ud-dag-pill">自动横排 · 左 → 右</span>
        </div>
        <div className="ud-dag-canvas-title">
          <span>
            {layers.length} 步 · {nodes.length} 节点 · {edgePairs.length} 条依赖
          </span>
          {!isMobile && railCollapsed && (
            <button
              type="button"
              className="ud-dag-pill ud-dag-pill-button"
              onClick={() => setRailCollapsed(false)}
            >
              显示大纲
            </button>
          )}
        </div>
      </div>

      <div
        ref={viewportRef}
        data-testid="dag-canvas"
        className="ud-topo-viewport"
        tabIndex={0}
        aria-label="编排画布，点击节点编辑参数，按问号查看快捷键"
        onKeyDown={onCanvasKeyDown}
        onClick={(e) => {
          if (e.target === e.currentTarget) flow.select(null)
        }}
      >
        {layers.length === 0 ? (
          <div className="ud-topo-empty" data-testid="canvas-empty-guide">
            <div className="ud-topo-empty-title">当前流水线还没有节点</div>
            <div className="ud-topo-empty-sub">
              直接套用开箱即用的场景模板，或先添加第一个节点开始编排
            </div>
            <div className="ud-topo-empty-actions">
              <Button type="primary" icon={<AppstoreOutlined />} onClick={onOpenTemplates}>
                从模板开始
              </Button>
              <Dropdown
                trigger={['click']}
                menu={buildNodePickerMenu(sshDeployEnabled, (spec) => {
                  const id = flow.insertSerialAfterLayer(-1, spec)
                  if (id) handleSelect(id)
                })}
              >
                <Button icon={<PlusOutlined />} data-testid="topo-add-first">
                  添加第一个节点
                </Button>
              </Dropdown>
            </div>
          </div>
        ) : (
          <div className="ud-topo-track">
            {layers.map((col, colIdx) => {
              const isParallel = col.length > 1
              const isLast = colIdx === layers.length - 1

              return (
                <Fragment key={`col-${colIdx}`}>
                  <div className="ud-topo-col" data-testid={`topo-col-${colIdx}`}>
                    <div className="ud-topo-col-head">
                      <span className="ud-topo-step-badge">
                        {String(colIdx + 1).padStart(2, '0')}
                      </span>
                      {isParallel ? (
                        <span className="ud-topo-parallel-pill">并行 ×{col.length}</span>
                      ) : (
                        <span className="ud-topo-step-label">
                          {metaOfNode(col[0].nodeType, col[0].config).label.split(' ')[0]}
                        </span>
                      )}
                    </div>

                    <div className="ud-topo-col-cards">
                      {col.map((node) => {
                        const meta = metaOfNode(node.nodeType, node.config)
                        const Icon = meta.icon
                        const summary = nodeSummary(node.nodeType, node.config)
                        const selected = flow.selectedId === node.id
                        const issues = issuesByNode.get(node.id)
                        const hasIssue = !!issues && issues.length > 0
                        const accent = hasIssue ? '#F59E0B' : meta.color
                        const deps = upstreamMap.get(node.id) ?? []

                        return (
                          <div
                            key={node.id}
                            role="button"
                            tabIndex={0}
                            data-testid="dag-editor-node"
                            data-node-id={node.id}
                            aria-pressed={selected}
                            className={[
                              'ud-topo-card',
                              selected ? 'is-selected' : '',
                              hasIssue ? 'has-issue' : '',
                            ]
                              .filter(Boolean)
                              .join(' ')}
                            style={{
                              boxShadow: selected
                                ? `inset 3.5px 0 0 ${accent}, 0 0 0 3px color-mix(in srgb, var(--ud-primary) 16%, transparent), 0 8px 20px color-mix(in srgb, var(--ud-primary) 10%, transparent)`
                                : hasIssue
                                  ? `inset 3.5px 0 0 ${accent}, 0 0 0 2px rgba(245, 158, 11, 0.14)`
                                  : `inset 3.5px 0 0 ${accent}, 0 1px 4px rgba(15, 23, 42, 0.05)`,
                            }}
                            onClick={(e) => {
                              e.stopPropagation()
                              handleSelect(node.id)
                            }}
                            onKeyDown={(e) => {
                              if (e.key === 'Enter' || e.key === ' ') {
                                e.preventDefault()
                                handleSelect(node.id)
                              } else if (e.key === 'Delete' || e.key === 'Backspace') {
                                e.preventDefault()
                                flow.removeNodeBridging(node.id)
                              }
                            }}
                          >
                            <div className="ud-topo-card-head">
                              <span
                                className="ud-topo-card-icon"
                                style={{
                                  background: `color-mix(in srgb, ${meta.color} 14%, transparent)`,
                                  color: meta.color,
                                  border: `1px solid color-mix(in srgb, ${meta.color} 26%, transparent)`,
                                }}
                              >
                                <Icon aria-hidden="true" />
                              </span>
                              <div className="ud-topo-card-copy">
                                <strong title={node.id}>{node.id}</strong>
                                <small title={meta.label}>{meta.label}</small>
                              </div>
                              <Tooltip title="删除节点（自动连接上下游）">
                                <button
                                  type="button"
                                  className="ud-topo-card-del"
                                  aria-label={`删除节点 ${node.id}`}
                                  onClick={(e) => {
                                    e.stopPropagation()
                                    flow.removeNodeBridging(node.id)
                                  }}
                                >
                                  <DeleteOutlined aria-hidden="true" />
                                </button>
                              </Tooltip>
                            </div>

                            <div className="ud-topo-card-body">
                              <div className="ud-topo-card-summary" title={summary}>
                                {summary ?? '点击配置节点参数'}
                              </div>
                              {deps.length > 1 && (
                                <div className="ud-topo-card-deps" title={deps.join(' / ')}>
                                  汇聚：{deps.join(' + ')}
                                </div>
                              )}
                            </div>

                            <div className="ud-topo-card-foot">
                              {hasIssue ? (
                                <Tooltip title={issues.join('；')}>
                                  <span className="ud-topo-foot-warn">
                                    <ExclamationCircleFilled /> 待完善 {issues.length} 项
                                  </span>
                                </Tooltip>
                              ) : (
                                <span className="ud-topo-foot-ok">
                                  <CheckCircleFilled /> 已就绪
                                </span>
                              )}
                              {node.timeoutSeconds ? (
                                <span className="ud-topo-foot-meta">
                                  {node.timeoutSeconds >= 60
                                    ? `${Math.round(node.timeoutSeconds / 60)}m`
                                    : `${node.timeoutSeconds}s`}
                                </span>
                              ) : null}
                            </div>
                          </div>
                        )
                      })}
                    </div>

                    <Dropdown
                      trigger={['click']}
                      menu={buildNodePickerMenu(sshDeployEnabled, (spec) => {
                        const id = flow.addParallelInLayer(colIdx, spec)
                        if (id) handleSelect(id)
                      })}
                    >
                      <button
                        type="button"
                        className="ud-topo-add-parallel"
                        data-testid={`topo-add-parallel-${colIdx}`}
                        title="在当前步骤添加并行执行的任务"
                      >
                        <PlusOutlined aria-hidden="true" /> 并行任务
                      </button>
                    </Dropdown>
                  </div>

                  <div className="ud-topo-conn">
                    <span className="ud-topo-conn-line" aria-hidden="true" />
                    <Dropdown
                      trigger={['click']}
                      menu={buildNodePickerMenu(sshDeployEnabled, (spec) => {
                        const id = flow.insertSerialAfterLayer(colIdx, spec)
                        if (id) handleSelect(id)
                      })}
                    >
                      <Tooltip title={isLast ? '追加下一步串行节点' : '在此处插入串行节点'}>
                        <button
                          type="button"
                          className="ud-topo-conn-plus"
                          data-testid={`topo-insert-after-${colIdx}`}
                          aria-label={isLast ? '追加下一步节点' : `在第 ${colIdx + 1} 步后插入节点`}
                        >
                          <PlusOutlined aria-hidden="true" />
                        </button>
                      </Tooltip>
                    </Dropdown>
                    {!isLast && <span className="ud-topo-conn-arrow" aria-hidden="true" />}
                  </div>
                </Fragment>
              )
            })}
          </div>
        )}
      </div>

      <div className="ud-dag-canvas-footer">
        <div className="ud-dag-legend-pill">
          固定位置自动横排 · 点卡片间「+」插串行步骤 · 点下方「+ 并行任务」加分支 · 删节点自动桥接
        </div>
        <div className="ud-dag-footer-actions">
          {layers.length > 0 && (
            <Dropdown
              trigger={['click']}
              menu={buildNodePickerMenu(sshDeployEnabled, (spec) => {
                const id = flow.insertSerialAfterLayer(layers.length - 1, spec)
                if (id) {
                  handleSelect(id)
                  scrollCanvasToEnd()
                }
              })}
            >
              <button
                type="button"
                className="ud-topo-footer-add"
                data-testid="topo-footer-add-next"
              >
                <PlusOutlined aria-hidden="true" /> 追加下一步节点
              </button>
            </Dropdown>
          )}
          <span className="ud-dag-pill">100% 清晰视图</span>
        </div>
      </div>
    </section>
  )
}
