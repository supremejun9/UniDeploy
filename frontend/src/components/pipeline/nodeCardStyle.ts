import type { CSSProperties } from 'react'
import { alpha } from '../../theme/tokens'

/**
 * 三类节点卡片共享视觉规范（底座批收敛，避免 CanvasNode/RunNode/StageNode 三处手写漂移）。
 * 取值沿用既有观感：圆角 12、轻投影、选中 3px 光环、图标徽标 30px。
 */
export const NODE_CARD_RADIUS = 12
export const NODE_ICON_SIZE = 30

export interface NodeCardShellOptions {
  /** 虚线边（skipped 灰虚线态） */
  dashed?: boolean
  /** 默认（未选中）边色覆盖；编辑器卡片保持中性灰边时传入 */
  mutedBorder?: string
  /** 背景覆盖（运行中卡片用状态浅底色） */
  background?: string
}

export function nodeCardShell(color: string, selected: boolean, opts?: NodeCardShellOptions): CSSProperties {
  const borderColor = opts?.mutedBorder ?? `${color}55`
  const border = opts?.dashed ? `1.5px dashed ${color}99` : `1.5px solid ${selected ? color : borderColor}`
  return {
    borderRadius: NODE_CARD_RADIUS,
    border,
    boxShadow: selected ? `0 0 0 3px color-mix(in srgb, ${color} 15%, transparent)` : 'var(--ud-shadow-card)',
    background: opts?.background ?? 'var(--ud-node-bg)',
    backdropFilter: 'blur(6px)',
  }
}

export function nodeIconBadge(color: string): CSSProperties {
  return {
    width: NODE_ICON_SIZE,
    height: NODE_ICON_SIZE,
    borderRadius: 8,
    background: `${color}14`,
    color,
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'center',
    fontSize: 15,
    flexShrink: 0,
  }
}

export function dagHandleStyle(color: string): CSSProperties {
  return {
    width: 14,
    height: 14,
    background: color,
    border: `2px solid ${alpha.container}`,
    boxShadow: '0 1px 5px rgba(0, 0, 0, 0.32)',
    zIndex: 10,
  }
}
