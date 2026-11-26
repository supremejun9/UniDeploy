import { useEffect, useMemo, useState } from 'react'
import { Tooltip } from 'antd'
import { ClockCircleOutlined } from '@ant-design/icons'
import dayjs from 'dayjs'
import { NODE_STATUS_STYLE } from '../dagMeta'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'

/** 节点时间条按阶段分组，每个节点独占一行。 */
export interface TimelineRow {
  stageName: string
  bars: TimelineBar[]
}

export interface TimelineBar {
  nodeRunId: string
  nodeName: string
  status: PipelineNodeRunStatus
  /** 相对时间线起点的百分比（0-100） */
  leftPct: number
  /** 百分比宽度；最短 1% 保证可见 */
  widthPct: number
  startMs: number
  endMs: number
}

export interface Timeline {
  minMs: number
  maxMs: number
  /** 均分 4 段的刻度时刻（毫秒），渲染为 HH:mm:ss */
  ticksMs: number[]
  rows: TimelineRow[]
}

export interface TimelineStage {
  name: string
  nodeRunIds: string[]
}

const parseMs = (iso: string | null): number | null => {
  if (!iso) return null
  const ms = dayjs(iso).valueOf()
  return Number.isFinite(ms) ? ms : null
}

const isActive = (node: PipelineRunNodeView) => node.status === 'running' || node.status === 'pending'

// SSE 可能先于终态时间戳到达；终态节点暂缺完成时间时不能继续累加耗时。
function endTime(node: PipelineRunNodeView, startMs: number, nowMs: number) {
  return Math.max(startMs, parseMs(node.finished_at) ?? (node.duration_seconds != null
    ? startMs + node.duration_seconds * 1000 : isActive(node) ? nowMs : startMs))
}

// eslint-disable-next-line react-refresh/only-export-components
export function computeTimeline(
  views: PipelineRunNodeView[],
  stages: TimelineStage[],
  nowMs: number,
): Timeline | null {
  const byId = new Map(views.map((v) => [v.id, v]))
  let minMs = Infinity
  let maxMs = -Infinity
  for (const v of views) {
    const startMs = parseMs(v.started_at)
    if (startMs === null) continue
    minMs = Math.min(minMs, startMs)
    maxMs = Math.max(maxMs, endTime(v, startMs, nowMs))
  }
  if (!Number.isFinite(minMs)) return null
  const rows: TimelineRow[] = stages.map((stage) => {
    const bars: TimelineBar[] = []
    for (const runId of stage.nodeRunIds) {
      const v = byId.get(runId)
      if (!v) continue
      const startMs = parseMs(v.started_at)
      if (startMs === null) continue
      bars.push({
        nodeRunId: v.id,
        nodeName: v.node_name,
        status: v.status,
        startMs,
        endMs: endTime(v, startMs, nowMs),
        leftPct: 0,
        widthPct: 0,
      })
    }
    return { stageName: stage.name, bars }
  })
  const span = Math.max(maxMs - minMs, 1000)
  for (const row of rows) {
    for (const bar of row.bars) {
      bar.leftPct = ((bar.startMs - minMs) / span) * 100
      bar.widthPct = Math.max(((bar.endMs - bar.startMs) / span) * 100, 1)
    }
  }
  const ticksMs = [0, 1, 2, 3, 4].map((i) => minMs + (span * i) / 4)
  return { minMs, maxMs, ticksMs, rows }
}

function formatElapsed(ms: number, precise = false) {
  const secs = Math.max(0, precise ? Math.round(ms / 10) / 100 : Math.round(ms / 1000))
  if (secs < 60) return `${secs}s`
  return `${Math.floor(secs / 60)}m${Math.floor(secs % 60)}s`
}

export default function RunTimeline({
  views,
  stages,
  selectedId,
  onSelectNodeRunId,
}: {
  views: PipelineRunNodeView[]
  stages: TimelineStage[]
  selectedId: string | null
  onSelectNodeRunId: (nodeRunId: string) => void
}) {
  const [nowTick, setNowTick] = useState(() => Date.now())
  const hasActiveBar = views.some((v) => parseMs(v.started_at) !== null && parseMs(v.finished_at) === null && isActive(v))
  useEffect(() => {
    if (!hasActiveBar) return
    const timer = setInterval(() => setNowTick(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [hasActiveBar])
  const timeline = useMemo(() => computeTimeline(views, stages, nowTick), [views, stages, nowTick])
  if (!timeline || timeline.rows.every((row) => row.bars.length === 0)) return null
  const preciseTicks = timeline.maxMs - timeline.minMs < 4000
  return (
    <section className="ud-dag-timeline" data-testid="run-timeline" aria-label="执行时间线">
      <header>
        <h3><ClockCircleOutlined aria-hidden="true" /> 执行时间线</h3>
        <small>仅显示已开始的节点</small>
      </header>
      <div className="ud-dag-timeline-axis ud-mono" aria-hidden="true">
        <div>
          {timeline.ticksMs.map((ms) => <span key={ms}>{formatElapsed(ms - timeline.minMs, preciseTicks)}</span>)}
        </div>
      </div>
      <div className="ud-dag-timeline-rows">
        {timeline.rows.flatMap((row) => row.bars.map((bar) => {
          const status = NODE_STATUS_STYLE[bar.status] ?? NODE_STATUS_STYLE.pending
          const label = `${bar.nodeName} · ${row.stageName} · ${status.text} · ${formatElapsed(bar.endMs - bar.startMs)}`
          return (
            <Tooltip key={bar.nodeRunId} title={label}>
              <button
                type="button"
                className="ud-dag-timeline-row"
                data-testid={`timeline-bar-${bar.nodeRunId}`}
                data-status={bar.status}
                aria-label={label}
                aria-pressed={selectedId === bar.nodeRunId}
                onClick={() => onSelectNodeRunId(bar.nodeRunId)}
              >
                <span className="ud-dag-truncate">{bar.nodeName}</span>
                <span className="ud-dag-timeline-track" aria-hidden="true">
                  <i style={{ left: `min(${bar.leftPct}%, 100% - 4px)`, width: `max(${bar.widthPct}%, 4px)` }} />
                </span>
              </button>
            </Tooltip>
          )
        }))}
      </div>
    </section>
  )
}
