import { Fragment } from 'react'
import { LoadingOutlined } from '@ant-design/icons'
import { metaOfNode, NODE_STATUS_STYLE } from '../dagMeta'
import type { PipelineRunNodeView } from '../../../types/pipeline'

export interface RunLane {
  name: string
  nodes: PipelineRunNodeView[]
}

interface RunLaneCanvasProps {
  lanes: RunLane[]
  selectedId: string | null
  onSelect: (id: string) => void
}

/** 运行页只读画布：宽阶段列 + 横向节点卡 + 列内纵向虚线，贴合预览方案 */
export default function RunLaneCanvas({ lanes, selectedId, onSelect }: RunLaneCanvasProps) {
  return (
    <div className="ud-run-canvas" data-testid="dag-run-canvas">
      <div className="ud-run-lanes">
        {lanes.map((lane, laneIndex) => {
          const failed = lane.nodes.filter((n) => n.status === 'failed').length
          return (
            <Fragment key={lane.name}>
              {laneIndex > 0 && <div className="ud-run-stage-conn" aria-hidden="true" />}
              <section className="ud-run-lane" aria-label={`阶段 ${lane.name}`}>
                <div className="ud-run-lane-head">
                  <b data-testid={`stage-title-${lane.name}`}>{lane.name}</b>
                  <span>
                    {lane.nodes.length} 任务{failed ? ` · ${failed} 失败` : ''}
                  </span>
                </div>
                <div className="ud-run-flow">
                  {lane.nodes.map((node, index) => {
                    const status = NODE_STATUS_STYLE[node.status] ?? NODE_STATUS_STYLE.pending
                    const meta = metaOfNode(node.node_type, node.config_snapshot)
                    const letter = (node.node_name.trim()[0] ?? '?').toUpperCase()
                    const selected = node.id === selectedId
                    return (
                      <Fragment key={node.id}>
                        {index > 0 && <div className="ud-run-conn" aria-hidden="true" />}
                        <button
                          type="button"
                          data-testid="dag-run-node"
                          data-status={node.status}
                          aria-pressed={selected}
                          className={[
                            'ud-run-lane-node',
                            node.status === 'failed' ? 'is-failed' : '',
                            node.status === 'skipped' ? 'is-skipped' : '',
                            selected ? 'is-selected' : '',
                          ].filter(Boolean).join(' ')}
                          onClick={() => onSelect(node.id)}
                        >
                          <span
                            className="ud-run-lane-badge"
                            style={{ background: `color-mix(in srgb, ${meta.color} 14%, transparent)`, color: meta.color }}
                          >
                            {status.spinning ? <LoadingOutlined spin /> : letter}
                          </span>
                          <span className="ud-run-lane-copy">
                            <strong title={node.node_name}>{node.node_name}</strong>
                            <small title={meta.label}>{meta.label}</small>
                          </span>
                          <span
                            className="ud-dag-status ud-run-node-badge"
                            data-testid="run-node-status"
                            data-status={node.status}
                          >
                            {status.text}
                          </span>
                        </button>
                      </Fragment>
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
