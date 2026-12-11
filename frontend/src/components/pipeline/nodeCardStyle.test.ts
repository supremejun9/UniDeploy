import { describe, expect, it } from 'vitest'
import { NODE_CARD_RADIUS, dagHandleStyle, nodeCardShell, nodeIconBadge } from './nodeCardStyle'

describe('nodeCardStyle', () => {
  it('卡片外壳：默认色边 + 中性阴影，选中时类型色加粗 + 光环', () => {
    const base = nodeCardShell('#2563EB', false)
    expect(base.borderRadius).toBe(NODE_CARD_RADIUS)
    expect(base.border).toBe('1.5px solid #2563EB55')
    expect(base.boxShadow).not.toContain('#2563EB22')

    const selected = nodeCardShell('#2563EB', true)
    expect(selected.border).toBe('1.5px solid #2563EB')
    expect(selected.boxShadow).toContain('color-mix(in srgb, #2563EB 15%, transparent)')
    expect(nodeCardShell('var(--ud-primary)', true).boxShadow).toContain('var(--ud-primary) 15%')
  })

  it('卡片外壳：dashed 变体（skipped 灰虚线）', () => {
    expect(nodeCardShell('#94A3B8', false, { dashed: true }).border).toBe('1.5px dashed #94A3B899')
  })

  it('卡片外壳：mutedBorder 覆盖默认边色（编辑器默认灰边观感保持）', () => {
    expect(nodeCardShell('#2563EB', false, { mutedBorder: 'rgba(0,0,0,0.10)' }).border).toBe(
      '1.5px solid rgba(0,0,0,0.10)',
    )
  })

  it('图标徽标：30px 圆角方块，色底 14 透明档', () => {
    const badge = nodeIconBadge('#16A34A')
    expect(badge).toMatchObject({ width: 30, height: 30, borderRadius: 8, color: '#16A34A' })
    expect(badge.background).toBe('#16A34A14')
  })

  it('连线手柄：10px 空心圆点，描边随节点类型色', () => {
    expect(dagHandleStyle('#DC2626')).toMatchObject({
      width: 10,
      height: 10,
      background: 'var(--ud-glass-bg)',
      border: '2px solid #DC2626',
      zIndex: 10,
    })
  })
})
