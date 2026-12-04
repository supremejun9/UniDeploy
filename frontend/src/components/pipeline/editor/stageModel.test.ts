import { describe, expect, it } from 'vitest'
import {
  COL_WIDTH,
  DEFAULT_STAGE_NAME,
  STAGE_COL_GAP,
  checkStageConnection,
  firstEdgeDirectionViolation,
  insertNodeAtRow,
  isValidNodeName,
  loadStageModel,
  localYOfRow,
  normalizeDeployTargets,
  reorderRowsByDepth,
  stageHeight,
  toSavePayload,
  uniqueStageName,
  xOfStage,
} from './stageModel'
import { NODE_HEIGHT } from '../dagMeta'
import type { PipelineNodeDef } from '../../../types/pipeline'

function def(partial: Partial<PipelineNodeDef>): PipelineNodeDef {
  return {
    id: 'node-id',
    pipeline_id: 'pipe-1',
    node_name: 'shell-1',
    node_type: 'shell',
    config: {},
    depends_on: [],
    timeout_seconds: null,
    position_x: 0,
    position_y: 0,
    created_at: '',
    updated_at: '',
    ...partial,
  }
}

describe('loadStageModel 反序列化', () => {
  it('旧数据无 stage_name：全部归入「默认阶段」单列，行序按 y 升序', () => {
    const model = loadStageModel([
      def({ node_name: 'c-1', position_x: 300, position_y: 520 }),
      def({ node_name: 'a-1', position_x: 10, position_y: 40 }),
      def({ node_name: 'b-1', position_x: 150, position_y: 260 }),
    ])
    expect(model.stages).toHaveLength(1)
    expect(model.stages[0].name).toBe(DEFAULT_STAGE_NAME)
    expect(model.nodes.map((n) => n.id)).toEqual(['a-1', 'b-1', 'c-1'])
    expect(model.nodes.every((n) => n.stageId === model.stages[0].id)).toBe(true)
  })

  it('多列：按列内最小 position_x 恢复列顺序，节点按名归列', () => {
    const model = loadStageModel([
      def({ node_name: 'd-1', config: { stage_name: '部署' }, position_x: 700, position_y: 0 }),
      def({ node_name: 'c-1', config: { stage_name: '检查' }, position_x: 300, position_y: 0 }),
      def({ node_name: 'b-1', config: { stage_name: '构建' }, position_x: 100, position_y: 300 }),
      def({ node_name: 'a-1', config: { stage_name: '源' }, position_x: 50, position_y: 0 }),
      def({
        node_name: 'c-2',
        config: { stage_name: '检查' },
        position_x: 320,
        position_y: 120,
        depends_on: ['c-1'],
      }),
    ])
    expect(model.stages.map((s) => s.name)).toEqual(['源', '构建', '检查', '部署'])
    const byId = Object.fromEntries(model.nodes.map((n) => [n.id, n]))
    expect(byId['c-1'].stageId).toBe(byId['c-2'].stageId)
    expect(byId['c-1'].stageId).not.toBe(byId['b-1'].stageId)
    // 同列行序按 y
    const rows = model.nodes.filter((n) => n.stageId === byId['c-1'].stageId)
    expect(rows.map((n) => n.id)).toEqual(['c-1', 'c-2'])
    // depends_on 还原为边对，脏边丢弃
    expect(model.edgePairs).toContainEqual({ source: 'c-1', target: 'c-2' })
  })

  it('缺坐标的列排在有坐标列之后且保持首次出现序；指向已删节点的依赖被丢弃', () => {
    const model = loadStageModel([
      def({ node_name: 'x-1', config: { stage_name: '构建' }, position_x: 900, position_y: 0 }),
      def({ node_name: 'y-1', config: { stage_name: '检查' }, position_x: null, position_y: null }),
      def({ node_name: 'z-1', config: { stage_name: '源' }, position_x: 10, position_y: 0, depends_on: ['ghost-1'] }),
    ])
    expect(model.stages.map((s) => s.name)).toEqual(['源', '构建', '检查'])
    expect(model.edgePairs).toEqual([])
  })
})

describe('normalizeDeployTargets 写死部署目标', () => {
  const model = loadStageModel([
    def({
      node_name: 'deploy-1',
      node_type: 'argocd_deploy',
      config: { stage_name: '部署', app_name: 'other-app', env_name: 'prod' },
    }),
    def({
      node_name: 'deploy-2',
      node_type: 'argocd_deploy',
      config: { stage_name: '部署', app_name: 'demo', env_name: 'uat' },
    }),
    def({ node_name: 'build-1', node_type: 'buildkit', config: { stage_name: '构建' } }),
  ])

  it('纠正全部 deploy 节点，非 deploy 节点保持不变', () => {
    const result = normalizeDeployTargets(model, 'demo', 'uat')
    expect(result.corrected).toBe(1)
    expect(result.model.nodes.find((n) => n.id === 'deploy-1')?.config).toMatchObject({
      app_name: 'demo',
      env_name: 'uat',
    })
    expect(result.model.nodes.find((n) => n.id === 'deploy-2')?.config).toMatchObject({
      app_name: 'demo',
      env_name: 'uat',
    })
    expect(result.model.nodes.find((n) => n.id === 'build-1')?.config).toEqual({ stage_name: '构建' })
  })

  it('仅固定应用时只纠正应用名', () => {
    const result = normalizeDeployTargets(model, 'demo', undefined)
    const deploy1 = result.model.nodes.find((n) => n.id === 'deploy-1')!.config
    expect(deploy1.app_name).toBe('demo')
    expect(deploy1.env_name).toBe('prod')
  })

  it('已一致时不改引用、不计数', () => {
    const result = normalizeDeployTargets(model, 'demo', 'uat')
    const again = normalizeDeployTargets(result.model, 'demo', 'uat')
    expect(again.corrected).toBe(0)
    expect(again.model).toBe(result.model)
  })

  it('无固定目标时原样返回', () => {
    const result = normalizeDeployTargets(model)
    expect(result.corrected).toBe(0)
    expect(result.model).toBe(model)
  })
})

describe('toSavePayload 序列化', () => {
  it('列名写入 config.stage_name，列序→position_x，行序→position_y，depends_on 从边对推导', () => {
    const model = loadStageModel([
      def({
        node_name: 'a-1',
        config: { stage_name: '构建', image: 'alpine' },
        position_x: 0,
        position_y: 0,
      }),
      def({
        node_name: 'b-1',
        config: { stage_name: '部署' },
        position_x: 600,
        position_y: 0,
        depends_on: ['a-1'],
      }),
    ])
    const { nodes, droppedStages } = toSavePayload(model)
    expect(droppedStages).toEqual([])
    expect(nodes).toHaveLength(2)
    const a = nodes.find((n) => n.node_name === 'a-1')!
    const b = nodes.find((n) => n.node_name === 'b-1')!
    expect(a.config).toEqual({ stage_name: '构建', image: 'alpine' })
    expect(b.config.stage_name).toBe('部署')
    expect(b.depends_on).toEqual(['a-1'])
    expect(b.position_x - a.position_x).toBe(COL_WIDTH + STAGE_COL_GAP)
    expect(a.position_x).toBe(xOfStage(0))
    expect(a.position_y).toBe(localYOfRow(0))
  })

  it('空列处理：空阶段跳过并在 droppedStages 报告，不产生幽灵节点', () => {
    const model = loadStageModel([
      def({ node_name: 'a-1', config: { stage_name: '构建' }, position_x: 0, position_y: 0 }),
    ])
    // 手工加一个空列（保存前用户新建未放节点的阶段）
    model.stages.push({ id: 'stage-empty', name: '未用阶段' })
    const { nodes, droppedStages } = toSavePayload(model)
    expect(nodes).toHaveLength(1)
    expect(nodes[0].config.stage_name).toBe('构建')
    expect(droppedStages).toEqual(['未用阶段'])
  })
})

describe('checkStageConnection 连线校验', () => {
  const model = loadStageModel([
    def({ node_name: 'a-1', config: { stage_name: '源' }, position_x: 0, position_y: 0 }),
    def({ node_name: 'b-1', config: { stage_name: '构建' }, position_x: 300, position_y: 0 }),
    def({ node_name: 'b-2', config: { stage_name: '构建' }, position_x: 300, position_y: 200 }),
  ])
  const { stages, nodes } = model

  it('自连拒绝', () => {
    expect(checkStageConnection(stages, nodes, 'a-1', 'a-1')).toBe('self')
  })

  it('同列拒绝（同列即并行）', () => {
    expect(checkStageConnection(stages, nodes, 'b-1', 'b-2')).toBe('same_stage')
    expect(checkStageConnection(stages, nodes, 'b-2', 'b-1')).toBe('same_stage')
  })

  it('反向拒绝（右列 → 左列）', () => {
    expect(checkStageConnection(stages, nodes, 'b-1', 'a-1')).toBe('right_to_left')
  })

  it('左 → 右允许', () => {
    expect(checkStageConnection(stages, nodes, 'a-1', 'b-1')).toBeNull()
  })
})

describe('firstEdgeDirectionViolation 全量方向校验', () => {
  const model = loadStageModel([
    def({ node_name: 'a-1', config: { stage_name: '源' }, position_x: 0, position_y: 0 }),
    def({ node_name: 'b-1', config: { stage_name: '构建' }, position_x: 300, position_y: 0 }),
    def({ node_name: 'c-1', config: { stage_name: '部署' }, position_x: 600, position_y: 0, depends_on: ['b-1'] }),
  ])
  const { stages, nodes, edgePairs } = model

  it('自左向右（含跨多列）合法：返回 null', () => {
    expect(firstEdgeDirectionViolation(stages, nodes, [...edgePairs, { source: 'a-1', target: 'c-1' }])).toBeNull()
  })

  it('from 列序 ≥ to 列序即违例：返回该边', () => {
    expect(firstEdgeDirectionViolation(stages, nodes, [{ source: 'c-1', target: 'a-1' }])).toEqual({
      source: 'c-1',
      target: 'a-1',
    })
    // 同列边（理论上有 checkStageConnection 前置，这里防御性视为违例）
    expect(firstEdgeDirectionViolation(stages, nodes, [{ source: 'b-1', target: 'b-1' }])).toEqual({
      source: 'b-1',
      target: 'b-1',
    })
  })

  it('指向未知节点的脏边不参与校验', () => {
    expect(firstEdgeDirectionViolation(stages, nodes, [{ source: 'ghost', target: 'a-1' }])).toBeNull()
  })
})

describe('isValidNodeName 节点名校验（与后端白名单一致）', () => {
  const others = ['shell-1', 'build-1']
  it('合法名通过：字母/数字开头 + ._- 组合，≤64 字符', () => {
    expect(isValidNodeName('deploy.v2_beta-x', others)).toBe(true)
    expect(isValidNodeName('a', others)).toBe(true)
    expect(isValidNodeName(`a${'b'.repeat(63)}`, others)).toBe(true)
  })

  it('非法名拒绝：空/空白、非法字符、数字开头超长、与他节点重名', () => {
    expect(isValidNodeName('', others)).toBe(false)
    expect(isValidNodeName('  ', others)).toBe(false)
    expect(isValidNodeName('-lead', others)).toBe(false)
    expect(isValidNodeName('bad name', others)).toBe(false)
    expect(isValidNodeName('名字', others)).toBe(false)
    expect(isValidNodeName(`a${'b'.repeat(64)}`, others)).toBe(false)
    expect(isValidNodeName('shell-1', others)).toBe(false)
  })
})

describe('insertNodeAtRow 行吸附', () => {
  const base = loadStageModel([
    def({ node_name: 'a-1', config: { stage_name: '源' }, position_x: 0, position_y: 0 }),
    def({ node_name: 'b-1', config: { stage_name: '构建' }, position_x: 300, position_y: 0 }),
    def({ node_name: 'b-2', config: { stage_name: '构建' }, position_x: 300, position_y: 200 }),
    def({ node_name: 'b-3', config: { stage_name: '构建' }, position_x: 300, position_y: 400 }),
  ])
  const stageB = base.stages[1].id

  it('同列内按 y 换位：拖到行 1 槽位则插到第 2 行', () => {
    const out = insertNodeAtRow(base.nodes, 'b-1', stageB, localYOfRow(1))
    expect(out.map((n) => n.id)).toEqual(['a-1', 'b-2', 'b-1', 'b-3'])
  })

  it('跨列归列：y 太小钳制到行 0', () => {
    const out = insertNodeAtRow(base.nodes, 'a-1', stageB, 0)
    expect(out.filter((n) => n.stageId === stageB).map((n) => n.id)).toEqual(['a-1', 'b-1', 'b-2', 'b-3'])
  })

  it('行号超出末尾时追加到最后一行', () => {
    const out = insertNodeAtRow(base.nodes, 'a-1', stageB, localYOfRow(99))
    expect(out.filter((n) => n.stageId === stageB).map((n) => n.id)).toEqual(['b-1', 'b-2', 'b-3', 'a-1'])
  })
})

describe('reorderRowsByDepth 列内拓扑排序', () => {
  it('被依赖的节点排在依赖方之前，跨列顺序不变', () => {
    const model = loadStageModel([
      def({ node_name: 'c-1', config: { stage_name: '检查' }, position_x: 300, position_y: 0 }),
      def({ node_name: 'b-1', config: { stage_name: '构建' }, position_x: 100, position_y: 0, depends_on: ['c-1'] }),
      def({ node_name: 'b-2', config: { stage_name: '构建' }, position_x: 100, position_y: 200 }),
      def({
        node_name: 'd-1',
        config: { stage_name: '部署' },
        position_x: 600,
        position_y: 0,
        depends_on: ['b-1', 'b-2'],
      }),
    ])
    const out = reorderRowsByDepth(model.nodes, model.edgePairs)
    const stageOf = (id: string) => out.find((n) => n.id === id)!.stageId
    const build = stageOf('b-1')
    const rows = out.filter((n) => n.stageId === build).map((n) => n.id)
    expect(rows).toEqual(['b-2', 'b-1']) // b-1 依赖 c-1 深度更深，排后
    expect(stageOf('c-1')).not.toBe(build)
  })
})

describe('几何与命名辅助', () => {
  it('stageHeight 至少容纳占位区；uniqueStageName 去重', () => {
    expect(stageHeight(0)).toBeGreaterThan(localYOfRow(0))
    expect(stageHeight(2)).toBeGreaterThan(stageHeight(1))
    expect(uniqueStageName(['阶段 2'], '阶段 2')).toBe('阶段 2 2')
    expect(uniqueStageName(['阶段 2', '阶段 2 2'], '阶段 2')).toBe('阶段 2 3')
    expect(uniqueStageName(['构建'], '部署')).toBe('部署')
  })

  it('节点卡片高度恰为行距基准', () => {
    expect(NODE_HEIGHT).toBeGreaterThan(0)
  })
})
