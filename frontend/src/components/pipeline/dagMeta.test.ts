import { describe, expect, it } from 'vitest'
import { NODE_STATUS_STYLE, NODE_TYPE_META, nextNodeName } from './dagMeta'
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
