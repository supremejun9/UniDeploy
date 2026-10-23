import { describe, expect, it } from 'vitest'
import { NODE_STATUS_STYLE, NODE_TYPE_META, makeDagEdge, nextNodeName, nodeSummary } from './dagMeta'
import type { PipelineNodeRunStatus, PipelineNodeType } from '../../types/pipeline'

describe('nextNodeName', () => {
  it('按类型前缀递增编号', () => {
    expect(nextNodeName([], 'shell')).toBe('shell-1')
    expect(nextNodeName(['shell-1', 'buildkit-1'], 'shell')).toBe('shell-2')
    expect(nextNodeName(['shell-3', 'shell-7'], 'shell')).toBe('shell-8')
  })

  it('argocd_deploy 使用 deploy 前缀且不与 shell 计数混淆', () => {
    expect(nextNodeName(['shell-1', 'shell-2'], 'argocd_deploy')).toBe('deploy-1')
    expect(nextNodeName(['deploy-4'], 'argocd_deploy')).toBe('deploy-5')
  })

  it('非匹配命名的节点不影响编号', () => {
    expect(nextNodeName(['build', 'shell-x', 'shellfoo'], 'shell')).toBe('shell-1')
  })
})

describe('节点元数据与状态样式完备性', () => {
  it('三种节点类型都有展示元数据与默认 config', () => {
    const types: PipelineNodeType[] = ['shell', 'buildkit', 'argocd_deploy']
    for (const t of types) {
      expect(NODE_TYPE_META[t]).toBeTruthy()
      expect(NODE_TYPE_META[t].label).not.toBe('')
      expect(NODE_TYPE_META[t].defaultConfig).toBeTypeOf('object')
    }
  })

  it('全部运行状态都有视觉映射，skipped 为虚线、running 带动画', () => {
    const statuses: PipelineNodeRunStatus[] = [
      'pending',
      'running',
      'success',
      'failed',
      'skipped',
      'aborted',
    ]
    for (const s of statuses) {
      expect(NODE_STATUS_STYLE[s]).toBeTruthy()
    }
    expect(NODE_STATUS_STYLE.skipped.dashed).toBe(true)
    expect(NODE_STATUS_STYLE.running.spinning).toBe(true)
    expect(NODE_STATUS_STYLE.failed.dashed).toBe(false)
  })
})

describe('nodeSummary（节点卡片执行摘要）', () => {
  it('shell 显示脚本首个非空行，超长截断', () => {
    expect(nodeSummary('shell', { script: '\n  mvn -B package -DskipTests\n' })).toBe('mvn -B package -DskipTests')
    const long = 'a'.repeat(40)
    expect(nodeSummary('shell', { script: long })?.endsWith('…')).toBe(true)
    expect(nodeSummary('shell', { script: '' })).toBeUndefined()
  })

  it('buildkit 显示 Target 标签，argocd 显示 应用·环境', () => {
    expect(nodeSummary('buildkit', { image_tag: 'harbor/app:v1' })).toBe('Target: harbor/app:v1')
    expect(nodeSummary('argocd_deploy', { app_name: 'office-bpm', env_name: 'dev' })).toBe('office-bpm · dev')
    expect(nodeSummary('argocd_deploy', {})).toBeUndefined()
  })
})

describe('makeDagEdge（连线视觉）', () => {
  it('smoothstep + 浅灰描边 + 指向下游的箭头', () => {
    const e = makeDagEdge('a->b', 'a', 'b')
    expect(e.type).toBe('smoothstep')
    expect(e.style?.stroke).toBe('#CBD5E1')
    expect(e.markerEnd).toMatchObject({ color: '#94A3B8' })
  })
})
