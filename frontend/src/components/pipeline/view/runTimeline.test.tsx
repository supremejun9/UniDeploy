import { describe, expect, it } from 'vitest'
import { computeTimeline } from './RunTimeline'
import type { PipelineRunNodeView } from '../../../types/pipeline'

function view(partial: Partial<PipelineRunNodeView>): PipelineRunNodeView {
  return {
    id: 'rn-1',
    run_id: 'run-1',
    node_id: 'n-1',
    node_name: 'build-1',
    node_type: 'buildkit',
    config_snapshot: {},
    status: 'success',
    external_ref: '',
    started_at: null,
    finished_at: null,
    duration_seconds: null,
    outputs: {},
    depends_on: [],
    ...partial,
  }
}

const STAGES = [
  { name: '构建', nodeRunIds: ['rn-1'] },
  { name: '部署', nodeRunIds: ['rn-2'] },
]

describe('computeTimeline', () => {
  it('全部节点未开始时返回 null', () => {
    expect(computeTimeline([view({ status: 'pending' })], STAGES, 1000)).toBeNull()
  })

  it('按阶段行聚合，条几何按时间跨度换算为百分比', () => {
    // rn-1: 0s→10s；rn-2: 10s→20s（running，end=nowMs=20000）
    const views = [
      view({ id: 'rn-1', node_name: 'build-1', status: 'success', started_at: '1970-01-01T00:00:00Z', finished_at: '1970-01-01T00:00:10Z' }),
      view({ id: 'rn-2', node_name: 'deploy-1', node_type: 'argocd_deploy', status: 'running', started_at: '1970-01-01T00:00:10Z', finished_at: null }),
    ]
    const tl = computeTimeline(views, STAGES, 20000)!
    expect(tl.minMs).toBe(0)
    expect(tl.maxMs).toBe(20000)
    const row1 = tl.rows.find((r) => r.stageName === '构建')!
    expect(row1.bars).toHaveLength(1)
    expect(row1.bars[0]).toMatchObject({ nodeRunId: 'rn-1', nodeName: 'build-1', status: 'success', leftPct: 0, widthPct: 50 })
    const row2 = tl.rows.find((r) => r.stageName === '部署')!
    expect(row2.bars[0]).toMatchObject({ nodeRunId: 'rn-2', status: 'running', leftPct: 50, widthPct: 50 })
  })

  it('瞬间完成（min==max）不产生除零，条给最小宽度', () => {
    const views = [view({ id: 'rn-1', started_at: '1970-01-01T00:00:05Z', finished_at: '1970-01-01T00:00:05Z' })]
    const tl = computeTimeline(views, [{ name: '构建', nodeRunIds: ['rn-1'] }], 5000)!
    expect(tl.minMs).toBe(5000)
    expect(tl.maxMs).toBe(5000)
    expect(tl.rows[0].bars[0].widthPct).toBeGreaterThan(0)
  })

  it('终态先由 SSE 到达、暂无结束时间时，条形不随当前时间继续增长', () => {
    const views = [view({ started_at: '1970-01-01T00:00:05Z', status: 'failed' })]
    const first = computeTimeline(views, STAGES, 20000)!
    expect(first.rows[0].bars[0]).toMatchObject({ startMs: 5000, endMs: 5000 })
    expect(computeTimeline(views, STAGES, 30000)).toEqual(first)
  })

  it('跳过未知 run id 与未开始节点', () => {
    const views = [view({ id: 'rn-x', started_at: '1970-01-01T00:00:00Z' })]
    const tl = computeTimeline(views, STAGES, 9000)!
    expect(tl.rows.every((r) => r.bars.length === 0)).toBe(true)
  })
})
