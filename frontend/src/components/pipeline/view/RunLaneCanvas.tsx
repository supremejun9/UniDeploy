import { Fragment, useEffect, useState } from 'react'
import {
  CheckCircleFilled,
  ClockCircleOutlined,
  CloseCircleFilled,
  ExclamationCircleFilled,
  FileTextOutlined,
  LoadingOutlined,
  MinusCircleOutlined,
  PauseCircleOutlined,
} from '@ant-design/icons'
import { Tooltip } from 'antd'
import { metaOfNode, NODE_STATUS_STYLE, nodeSummary } from '../dagMeta'
import { translateSonarQualityGate } from '../../ui/statusMeta'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'

export interface RunLane {
  name: string
  nodes: PipelineRunNodeView[]
}

interface RunLaneCanvasProps {
  lanes: RunLane[]
  selectedId: string | null
  /** node_run_id → 上游节点名列表，用于在多路汇聚卡片上展示「汇聚：a + b」 */
  upstreamNamesById?: Map<string, string[]>
  onSelect: (id: string) => void
  onOpenLog?: (id: string) => void
}

function formatNodeDuration(seconds: number | null | undefined): string | null {
  if (seconds == null || seconds < 0) return null
  if (seconds < 60) return `${seconds}s`
  const m = Math.floor(seconds / 60)
  const s = seconds % 60
  return s > 0 ? `${m}m ${s}s` : `${m}m`
}

function LiveDuration({ node }: { node: PipelineRunNodeView }) {
  const [now, setNow] = useState(() => Date.now())
  const isRunning = node.status === 'running' && !!node.started_at
  useEffect(() => {
    if (!isRunning) return
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [isRunning])

  if (isRunning && node.started_at) {
    const startMs = new Date(node.started_at).getTime()
    const elapsed = Number.isFinite(startMs) ? Math.max(0, Math.floor((now - startMs) / 1000)) : 0
    return (
      <span className="ud-run-node-dur is-running">
        <ClockCircleOutlined aria-hidden="true" /> {formatNodeDuration(elapsed)}
      </span>
    )
  }
  const formatted = formatNodeDuration(node.duration_seconds)
  if (!formatted) return null
  return (
    <span className="ud-run-node-dur">
      <ClockCircleOutlined aria-hidden="true" /> {formatted}
    </span>
  )
}

function deriveColStatus(nodes: PipelineRunNodeView[]): PipelineNodeRunStatus {
  if (nodes.some((n) => n.status === 'failed')) return 'failed'
  if (nodes.some((n) => n.status === 'running')) return 'running'
  if (nodes.some((n) => n.status === 'warning') && nodes.every((n) => n.status === 'success' || n.status === 'warning' || n.status === 'skipped')) {
    return 'warning'
  }
  if (nodes.length > 0 && nodes.every((n) => n.status === 'success')) return 'success'
  if (nodes.some((n) => n.status === 'aborted')) return 'aborted'
  if (nodes.length > 0 && nodes.every((n) => n.status === 'skipped')) return 'skipped'
  return 'pending'
}

/** 提取卡片中部一行摘要：优先展示真实运行产出（Commit/镜像/扫描结果/审批人/部署ID），回退到节点配置摘要 */
function runCardSummary(node: PipelineRunNodeView): string {
  const outputs = node.outputs ?? {}
  if (node.status === 'skipped' && typeof outputs.__skip_reason === 'string' && outputs.__skip_reason) {
    return outputs.__skip_reason
  }
  if (typeof outputs.IMAGE_REF === 'string' && outputs.IMAGE_REF) return outputs.IMAGE_REF
  if (typeof outputs.CODEQL_ISSUE_COUNT === 'string' && outputs.CODEQL_ISSUE_COUNT !== '') {
    const cnt = Number(outputs.CODEQL_ISSUE_COUNT)
    return cnt > 0 ? `检出 ${cnt} 项安全风险 · SARIF 已归档` : 'CodeQL 0 漏洞 · SARIF 已归档'
  }
  if (typeof outputs.SONAR_QUALITY_GATE === 'string' && outputs.SONAR_QUALITY_GATE) {
    return `质量门禁: ${translateSonarQualityGate(outputs.SONAR_QUALITY_GATE)}`
  }
  if (typeof outputs.MURPHYSEC_STATUS === 'string' && outputs.MURPHYSEC_STATUS) {
    const murphyStatusLabels: Record<string, string> = {
      ok: '依赖组件扫描通过',
      warning: '组件扫描发现风险告警',
      unconfigured: '墨菲安全未配置（已跳过）',
    }
    return murphyStatusLabels[outputs.MURPHYSEC_STATUS] ?? `组件扫描: ${outputs.MURPHYSEC_STATUS}`
  }
  if (typeof outputs.COMPILED_WORKSPACE_REF === 'string' && outputs.COMPILED_WORKSPACE_REF) {
    return outputs.CODEQL_ENABLED === 'true' ? '编译完成 · CodeQL 已采集' : 'Maven 编译完成'
  }
  if (typeof outputs.GIT_COMMIT === 'string' && outputs.GIT_COMMIT) {
    const ref = typeof node.config_snapshot?.git_ref === 'string' && node.config_snapshot.git_ref
      ? `${node.config_snapshot.git_ref} · `
      : ''
    return `${ref}commit ${outputs.GIT_COMMIT.slice(0, 8)}`
  }
  if (typeof outputs.APPROVED_BY === 'string' && outputs.APPROVED_BY) {
    return `已通过 · ${outputs.APPROVED_BY}`
  }
  if (typeof outputs.DEPLOYMENT_ID === 'string' && outputs.DEPLOYMENT_ID) {
    const app = typeof node.config_snapshot?.app_name === 'string' ? node.config_snapshot.app_name : ''
    const env = typeof node.config_snapshot?.env_name === 'string' ? node.config_snapshot.env_name : ''
    if (app || env) return `${app}${app && env ? ' / ' : ''}${env}`
    return `部署记录 ${outputs.DEPLOYMENT_ID.slice(0, 8)}`
  }
  const cfgSummary = nodeSummary(node.node_type, node.config_snapshot)
  if (cfgSummary) return cfgSummary
  if (node.status === 'running') return '正在执行任务…'
  if (node.status === 'pending') return '等待上游节点完成'
  if (node.status === 'skipped') return '上游未通过，已跳过'
  if (node.status === 'aborted') return '运行已中止'
  return '执行完成'
}

function StatusCornerIcon({ status }: { status: PipelineNodeRunStatus }) {
  if (status === 'success') return <CheckCircleFilled aria-hidden="true" />
  if (status === 'warning') return <ExclamationCircleFilled aria-hidden="true" />
  if (status === 'failed') return <CloseCircleFilled aria-hidden="true" />
  if (status === 'running') return <LoadingOutlined spin aria-hidden="true" />
  if (status === 'skipped' || status === 'aborted') return <MinusCircleOutlined aria-hidden="true" />
  return <PauseCircleOutlined aria-hidden="true" />
}

/**
 * 方案 A 统一运行只读画布：
 * - 去掉冗余厚重的阶段大白框，与方案 A 编排画布 1:1 视觉同源（轻列头 + 左 → 右自动拓扑横排）
 * - 状态着色连接箭头（成功绿实线 / 运行中蓝流动虚线 / 失败红虚线 / 未到达灰线）
 * - 富状态节点卡：类型图标 + 实时状态圆点 + 产出/配置摘要 + 失败行内错误预览 + 实时耗时 + 1 键直达底部日志
 */
export default function RunLaneCanvas({
  lanes,
  selectedId,
  upstreamNamesById,
  onSelect,
  onOpenLog,
}: RunLaneCanvasProps) {
  return (
    <div className="ud-topo-viewport ud-run-topo-viewport" data-testid="dag-run-canvas">
      <div className="ud-topo-track ud-run-topo-track">
        {lanes.map((lane, colIdx) => {
          const isParallel = lane.nodes.length > 1
          const prevStatus = colIdx > 0 ? deriveColStatus(lanes[colIdx - 1].nodes) : null
          const singleMeta = !isParallel && lane.nodes[0]
            ? metaOfNode(lane.nodes[0].node_type, lane.nodes[0].config_snapshot)
            : null

          return (
            <Fragment key={`run-col-${colIdx}-${lane.name}`}>
              {colIdx > 0 && prevStatus && (
                <div
                  className="ud-run-topo-conn"
                  data-status={prevStatus}
                  aria-hidden="true"
                >
                  <span className="ud-run-topo-conn-line" />
                  <span className="ud-run-topo-conn-arrow" />
                </div>
              )}

              <section
                className="ud-topo-col ud-run-topo-col"
                data-testid={`topo-run-col-${colIdx}`}
                aria-label={`步骤 ${colIdx + 1} ${lane.name}`}
              >
                <div className="ud-topo-col-head">
                  <span className="ud-topo-step-badge">
                    {String(colIdx + 1).padStart(2, '0')}
                  </span>
                  {isParallel ? (
                    <span
                      className="ud-topo-parallel-pill"
                      data-testid={`stage-title-${lane.name}`}
                    >
                      并行 ×{lane.nodes.length}
                    </span>
                  ) : (
                    <span
                      className="ud-topo-step-label"
                      data-testid={`stage-title-${lane.name}`}
                    >
                      {singleMeta ? singleMeta.label.split(' ')[0] : lane.name}
                    </span>
                  )}
                </div>

                <div className="ud-topo-col-cards">
                  {lane.nodes.map((node) => {
                    const statusStyle = NODE_STATUS_STYLE[node.status] ?? NODE_STATUS_STYLE.pending
                    const meta = metaOfNode(node.node_type, node.config_snapshot)
                    const Icon = meta.icon
                    const selected = node.id === selectedId
                    const failMsg = node.status === 'failed' ? node.failure_detail?.summary : null
                    const summary = runCardSummary(node)
                    const deps = upstreamNamesById?.get(node.id) ?? []

                    return (
                      <div
                        key={node.id}
                        role="button"
                        tabIndex={0}
                        data-testid="dag-run-node"
                        data-node-id={node.node_name}
                        data-status={node.status}
                        aria-pressed={selected}
                        className={[
                          'ud-topo-card',
                          'ud-run-topo-card',
                          `is-${node.status}`,
                          selected ? 'is-selected' : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                        style={{
                          boxShadow: selected
                            ? `inset 3.5px 0 0 ${statusStyle.color}, 0 0 0 3px color-mix(in srgb, var(--ud-primary) 16%, transparent), 0 8px 20px color-mix(in srgb, var(--ud-primary) 10%, transparent)`
                            : node.status === 'failed'
                              ? `inset 3.5px 0 0 ${statusStyle.color}, 0 0 0 2px color-mix(in srgb, var(--ud-error) 14%, transparent)`
                              : `inset 3.5px 0 0 ${statusStyle.color}, var(--ud-shadow-card)`,
                        }}
                        onClick={() => onSelect(node.id)}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            onSelect(node.id)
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
                            <strong title={node.node_name}>{node.node_name}</strong>
                            <small title={meta.label}>{meta.label}</small>
                          </div>
                          <Tooltip title={statusStyle.text}>
                            <span
                              className={`ud-run-status-dot is-${node.status}`}
                              style={{
                                background: `color-mix(in srgb, ${statusStyle.color} 16%, transparent)`,
                                color: statusStyle.color,
                              }}
                            >
                              <StatusCornerIcon status={node.status} />
                            </span>
                          </Tooltip>
                        </div>

                        <div className="ud-topo-card-body">
                          {failMsg ? (
                            <Tooltip title={failMsg}>
                              <div className="ud-run-card-err" title={failMsg}>
                                ✕ {failMsg}
                              </div>
                            </Tooltip>
                          ) : (
                            <div className="ud-topo-card-summary" title={summary}>
                              {summary}
                            </div>
                          )}
                          {deps.length > 1 && (
                            <div className="ud-topo-card-deps" title={deps.join(' / ')}>
                              汇聚：{deps.join(' + ')}
                            </div>
                          )}
                        </div>

                        <div className="ud-topo-card-foot ud-run-card-foot">
                          <div className="ud-run-card-foot-left">
                            <span
                              className="ud-run-card-status-text"
                              data-testid="run-node-status"
                              data-status={node.status}
                              style={{ color: statusStyle.color }}
                            >
                              {statusStyle.text}
                            </span>
                            <LiveDuration node={node} />
                          </div>
                          {onOpenLog && node.status !== 'skipped' && (
                            <button
                              type="button"
                              className="ud-run-node-logbtn"
                              aria-label={`查看 ${node.node_name} 日志`}
                              onClick={(e) => {
                                e.stopPropagation()
                                onSelect(node.id)
                                onOpenLog(node.id)
                              }}
                            >
                              <FileTextOutlined aria-hidden="true" /> 日志
                            </button>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>
              </section>
            </Fragment>
          )
        })}
      </div>
    </div>
  )
}
