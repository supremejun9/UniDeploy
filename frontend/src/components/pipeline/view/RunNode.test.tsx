import { Profiler } from 'react'
import { describe, expect, it } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { MarkerType, Position, ReactFlowProvider } from '@xyflow/react'
import RunNode, { type RunNodeData } from './RunNode'
import { toFlowModels } from './PipelineRunView'
import { STAGE_PAD_X, localYOfRow } from '../editor/stageModel'
import type { RunStageFlowNode } from './PipelineRunView'
import type { PipelineRunNodeView } from '../../../types/pipeline'

function renderNode(status: RunNodeData['status']) {
  return render(
    <ReactFlowProvider>
      <RunNode data={{ nodeName: 'build-1', nodeType: 'buildkit', status }} />
    </ReactFlowProvider>,
  )
}

describe('RunNode 状态样式', () => {
  it.each(['pending', 'running', 'success', 'failed', 'skipped', 'aborted'] as const)(
    '%s 状态渲染对应 data-status 与状态文案',
    (status) => {
      renderNode(status)
      const el = screen.getByTestId('dag-run-node')
      expect(el).toHaveAttribute('data-status', status)
      expect(el.textContent).toContain(status)
    },
  )

  it('running 节点带旋转加载图标，success 不带', () => {
    const { container: running } = renderNode('running')
    expect(running.querySelector('.anticon-spin')).toBeInTheDocument()
    const { container: success } = renderNode('success')
    expect(success.querySelector('.anticon-spin')).not.toBeInTheDocument()
  })

  it('skipped 节点边框为虚线', () => {
    const { container } = renderNode('skipped')
    const el = container.querySelector('[data-testid="dag-run-node"]') as HTMLElement
    expect(el.style.borderStyle).toContain('dashed')
  })

  it('failed 节点边框为实线红色系', () => {
    const { container } = renderNode('failed')
    const el = container.querySelector('[data-testid="dag-run-node"]') as HTMLElement
    expect(el.style.borderStyle).toContain('solid')
    expect(el.style.borderColor).toContain('220, 38, 38')
  })

  it('点击节点触发回调（打开日志抽屉入口）', () => {
    let clicked = false
    const { container } = render(
      <ReactFlowProvider>
        <div
          onClick={() => {
            clicked = true
          }}
        >
          <RunNode data={{ nodeName: 'build-1', nodeType: 'shell', status: 'running' }} />
        </div>
      </ReactFlowProvider>,
    )
    fireEvent.click(container.querySelector('[data-testid="dag-run-node"]') as HTMLElement)
    expect(clicked).toBe(true)
    expect(Position.Left).toBeDefined()
    expect(Position.Right).toBeDefined()
  })

  it('节点卡片含顶部状态条，成功为绿色', () => {
    const { container } = renderNode('success')
    const bar = container.querySelector('[data-testid="run-node-status-bar"]') as HTMLElement
    expect(bar).not.toBeNull()
    expect(bar.style.background).toContain('22, 163, 74')
  })

  it('config_snapshot 有内容时卡片显示执行摘要（buildkit Target 标签）', () => {
    const { container } = render(
      <ReactFlowProvider>
        <RunNode
          data={{
            nodeName: 'build-1',
            nodeType: 'buildkit',
            status: 'success',
            config: { image_tag: 'harbor/app:v2' },
          }}
        />
      </ReactFlowProvider>,
    )
    expect(container.textContent).toContain('Target: harbor/app:v2')
  })

  it('相同 props 重渲染跳过（memo），selected 变化仍渲染', () => {
    const data: RunNodeData = { nodeName: 'build-1', nodeType: 'buildkit', status: 'running' }
    let renders = 0
    const onRender = () => {
      renders += 1
    }
    // Profiler 子树元素引用不变 → 父级重渲染时整棵子树 bailout；仅 selected 变化时重建
    let subtree = (
      <Profiler id="run-node" onRender={onRender}>
        <RunNode data={data} />
      </Profiler>
    )
    const ui = () => <ReactFlowProvider>{subtree}</ReactFlowProvider>
    const { rerender } = render(ui())
    renders = 0 // 排除挂载初始 commit
    rerender(ui()) // 子树元素引用相同 → memo 拦截，无 commit
    expect(renders).toBe(0)
    subtree = (
      <Profiler id="run-node" onRender={onRender}>
        <RunNode data={data} selected />
      </Profiler>
    )
    rerender(ui())
    // selected 变化 → 重渲染恢复（并发渲染可能多次 commit，onRender 随 commit 计数）
    expect(renders).toBeGreaterThan(0)
  })
})

function view(partial: Partial<PipelineRunNodeView>): PipelineRunNodeView {
  return {
    id: 'rn-1',
    run_id: 'run-1',
    node_id: 'n-1',
    node_name: 'build-1',
    node_type: 'buildkit',
    config_snapshot: {},
    status: 'running',
    external_ref: 'job-1',
    started_at: null,
    finished_at: null,
    duration_seconds: null,
    outputs: {},
    depends_on: [],
    position_x: 10,
    position_y: 20,
    ...partial,
  }
}

describe('toFlowModels（运行视图泳道数据转换）', () => {
  it('旧数据无 stage_name：单列「默认阶段」，业务节点挂 parentId 且按行槽等距排布', () => {
    const { nodes, edges } = toFlowModels([
      view({ id: 'rn-build', node_name: 'build-1' }),
      view({ id: 'rn-deploy', node_name: 'deploy-1', node_type: 'argocd_deploy', depends_on: ['build-1'] }),
    ])
    // 列 group 在前，业务节点其后
    expect(nodes[0].type).toBe('stage')
    const stage = nodes[0] as RunStageFlowNode
    expect(stage.data.name).toBe('默认阶段')
    expect(stage.data.childCount).toBe(2)
    expect(stage.position.x).toBe(0)

    const runNodes = nodes.filter((n) => n.type === 'runNode')
    expect(runNodes.map((n) => n.id)).toEqual(['rn-build', 'rn-deploy'])
    expect(runNodes.every((n) => n.parentId === stage.id)).toBe(true)
    expect(runNodes[0].position).toEqual({ x: STAGE_PAD_X, y: localYOfRow(0) })
    expect(runNodes[1].position).toEqual({ x: STAGE_PAD_X, y: localYOfRow(1) })
    expect(runNodes.every((n) => n.draggable === false)).toBe(true)

    // 边按 node_run_id 关联并携带下游状态（中点圆点 SSE 变色数据源）
    expect(edges).toEqual([
      {
        id: 'rn-build->rn-deploy',
        source: 'rn-build',
        target: 'rn-deploy',
        type: 'statusEdge',
        style: { strokeWidth: 1.8, stroke: '#CBD5E1' },
        markerEnd: { type: MarkerType.ArrowClosed, width: 16, height: 16, color: '#94A3B8' },
        data: { targetStatus: 'running' },
      },
    ])
  })

  it('config_snapshot 带 stage_name 时按泳道分列，列序按 position_x', () => {
    const { nodes } = toFlowModels([
      view({ id: 'rn-b', node_name: 'build-1', config_snapshot: { stage_name: '构建' }, position_x: 300 }),
      view({ id: 'rn-s', node_name: 'src-1', node_type: 'shell', config_snapshot: { stage_name: '源' }, position_x: 10 }),
    ])
    const stages = nodes.filter((n) => n.type === 'stage') as RunStageFlowNode[]
    expect(stages.map((s) => s.data.name)).toEqual(['源', '构建'])
    const byId = Object.fromEntries(nodes.map((n) => [n.id, n]))
    const src = byId['rn-s']
    const build = byId['rn-b']
    expect(src.parentId).not.toBe(build.parentId)
  })

  it('幽灵依赖（定义已归档/更名）跳过边而非崩溃', () => {
    const { edges } = toFlowModels([view({ node_name: 'deploy-1', depends_on: ['ghost'] })])
    expect(edges).toEqual([])
  })
})
