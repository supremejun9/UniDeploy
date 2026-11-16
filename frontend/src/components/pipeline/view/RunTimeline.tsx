import { useEffect, useMemo, useState } from 'react'
import { Tooltip } from 'antd'
import dayjs from 'dayjs'
import { NODE_STATUS_STYLE } from '../dagMeta'
import type { PipelineNodeRunStatus, PipelineRunNodeView } from '../../../types/pipeline'
import { hexToRgba, slate } from '../../../theme/tokens'

/** 甘特条时间线行：阶段列一行，行内为该列节点的横条几何 */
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

/**
 * 甘特时间线计算：x 轴 = [最早 started_at, 最晚 finished_at|nowMs]；
 * running 节点的右端延伸到 nowMs；未开始的节点不出条；
 * 全部未开始返回 null（调用方隐藏甘特）。
 */
// eslint-disable-next-line react-refresh/only-export-components
export function computeTimeline(
  views: PipelineRunNodeView[],
  stages: TimelineStage[],
  nowMs: number,
): Timeline | null {
  const byId = new Map(views.map((v) => [v.id, v]))
  const starts: number[] = []
  const ends: number[] = []
  // 时间轴范围取自全部已开始节点（含未列入 stages 的），行结构则按 stages 聚合
  for (const v of views) {
    const startMs = parseMs(v.started_at)
    if (startMs === null) continue
    const endMs = parseMs(v.finished_at) ?? nowMs
    starts.push(startMs)
    ends.push(Math.max(endMs, startMs))
  }
  const rows: TimelineRow[] = stages.map((stage) => {
    const bars: TimelineBar[] = []
    for (const runId of stage.nodeRunIds) {
      const v = byId.get(runId)
      if (!v) continue
      const startMs = parseMs(v.started_at)
      if (startMs === null) continue
      const finishedMs = parseMs(v.finished_at)
      const endMs = finishedMs ?? nowMs
      bars.push({
        nodeRunId: v.id,
        nodeName: v.node_name,
        status: v.status,
        startMs,
        endMs,
        leftPct: 0,
        widthPct: 0,
      })
    }
    return { stageName: stage.name, bars }
  })
  if (starts.length === 0) return null
  const minMs = Math.min(...starts)
  // maxMs 为真实最晚时刻；span 兜底 1s 防除零——瞬间完成时末刻度（ticksMs[4]）会外扩到 minMs+1000，早于该时刻的条不受影响
  const maxMs = Math.max(...ends, minMs)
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

const fmt = (ms: number) => dayjs(ms).format('HH:mm:ss')

const durationText = (bar: TimelineBar) => {
  const secs = Math.max(0, Math.round((bar.endMs - bar.startMs) / 1000))
  return secs >= 60 ? `${Math.floor(secs / 60)}m${secs % 60}s` : `${secs}s`
}

/**
 * 甘特时间轴条：进度条底 + 4 刻度；hover 显示节点/状态/耗时；点击与画布一致打开日志抽屉。
 * 每秒 nowMs 由内部 ticker 提供（仅存在未结束条时启动）：
 * 只有 running 条右端延伸消费 nowMs，终态行几何不随秒变化，顶层无需为时间线整秒重渲染。
 */
export default function RunTimeline({
  views,
  stages,
  onSelectNodeRunId,
}: {
  views: PipelineRunNodeView[]
  stages: TimelineStage[]
  onSelectNodeRunId: (nodeRunId: string) => void
}) {
  const [nowTick, setNowTick] = useState(() => Date.now())
  const hasActiveBar = views.some((v) => parseMs(v.started_at) !== null && parseMs(v.finished_at) === null)
  useEffect(() => {
    if (!hasActiveBar) return
    const timer = setInterval(() => setNowTick(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [hasActiveBar])
  const timeline = useMemo(() => computeTimeline(views, stages, nowTick), [views, stages, nowTick])
  if (!timeline) return null
  return (
    <div data-testid="run-timeline" style={{ padding: '8px 12px 4px', borderBottom: '1px dashed rgba(100,116,139,0.25)' }}>
      <div style={{ position: 'relative', height: 14 }}>
        {timeline.ticksMs.map((ms, i) => (
          <span
            key={i}
            style={{
              position: 'absolute',
              left: `${(i / 4) * 100}%`,
              fontSize: 10,
              lineHeight: '12px',
              color: slate[400],
              transform: i === 0 ? undefined : i === 4 ? 'translateX(-100%)' : 'translateX(-50%)',
            }}
          >
            {fmt(ms)}
          </span>
        ))}
      </div>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 4, marginTop: 4 }}>
        {timeline.rows.map((row, rowIdx) => (
          // 行按 stage 顺序整组重算，index key 安全（stage 无稳定 id，同名阶段已由模型层去重）
          <div key={rowIdx} style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <span style={{ width: 72, flexShrink: 0, fontSize: 11, color: slate[500], textAlign: 'right', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
              {row.stageName}
            </span>
            <div style={{ position: 'relative', flex: 1, height: 12, background: hexToRgba(slate[100], 0.9), borderRadius: 6 }}>
              {row.bars.map((bar) => {
                const st = NODE_STATUS_STYLE[bar.status] ?? NODE_STATUS_STYLE.pending
                return (
                  <Tooltip key={bar.nodeRunId} title={`${bar.nodeName} · ${st.text} · ${durationText(bar)}`}>
                    <div
                      data-testid={`timeline-bar-${bar.nodeRunId}`}
                      onClick={() => onSelectNodeRunId(bar.nodeRunId)}
                      style={{
                        position: 'absolute',
                        left: `${bar.leftPct}%`,
                        width: `${bar.widthPct}%`,
                        top: 2,
                        height: 8,
                        borderRadius: 4,
                        background: st.color,
                        opacity: bar.status === 'pending' ? 0.4 : 0.85,
                        cursor: 'pointer',
                        minWidth: 4,
                      }}
                    />
                  </Tooltip>
                )
              })}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}
