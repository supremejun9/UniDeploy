import { useCallback, useEffect, useState } from 'react'
import { getViewportForBounds, useReactFlow, useStoreApi } from '@xyflow/react'

export const DAG_MIN_ZOOM = 0.12
const MAX_FIT_ZOOM = 1.05
const MIN_READABLE_ZOOM = 0.68
// 整图留白：0.14 在窄屏会贴到阶段卡边缘，样式/字体晚到时偶发裁切最右列
const FIT_PADDING = 0.2

type ViewportTarget = { kind: 'initial' | 'all' } | { kind: 'node'; id: string }

export function useDagViewport(visible: boolean) {
  const { getNodesBounds, setViewport } = useReactFlow()
  const store = useStoreApi()
  const [target, setTarget] = useState<ViewportTarget | null>({ kind: 'initial' })
  const focusNode = useCallback((id: string) => setTarget({ kind: 'node', id }), [])
  const fitGraph = useCallback(() => setTarget({ kind: 'all' }), [])

  useEffect(() => {
    if (!target || !visible) return
    let frame: number | null = null
    let verifyFrame: number | null = null
    let disposed = false
    let fitSize: { w: number; h: number } | null = null
    const schedule = () => {
      if (frame !== null) return
      frame = requestAnimationFrame(() => {
        frame = null
        const { domNode, width, height, nodeLookup, panZoom } = store.getState()
        if (!panZoom || !domNode || !width || !height || domNode.offsetWidth !== width || domNode.offsetHeight !== height) return
        const node = target.kind === 'node' ? nodeLookup.get(target.id) : undefined
        const nodes = node ? [node] : Array.from(nodeLookup.values())
        // In a controlled flow, measured sizes may arrive without updating nodesInitialized.
        if (!nodes.length || nodes.some((item) => !item.measured.width || !item.measured.height)) return
        const bounds = getNodesBounds(nodes)
        const viewport = getViewportForBounds(bounds, width, height, DAG_MIN_ZOOM, MAX_FIT_ZOOM, node ? 0.38 : FIT_PADDING)
        const preferReadable = target.kind === 'initial' && viewport.zoom < MIN_READABLE_ZOOM
        const duration = node && !window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 220 : 0
        void setViewport(preferReadable ? {
          x: 22 - bounds.x * MIN_READABLE_ZOOM,
          y: 24 - bounds.y * MIN_READABLE_ZOOM,
          zoom: MIN_READABLE_ZOOM,
        } : viewport, { duration })
        if (target.kind === 'initial') {
          // 首次 fit 后容器仍可能在定稿（样式/字体晚到导致节点实测尺寸漂移）：
          // 下一帧复核，容器尺寸变了就重贴一次，稳定后才收尾
          fitSize = { w: width, h: height }
          verifyFrame = requestAnimationFrame(() => {
            verifyFrame = null
            if (disposed || !fitSize) return
            const { domNode: dn, width: w2, height: h2 } = store.getState()
            if (dn && w2 === fitSize.w && h2 === fitSize.h) {
              unsubscribe()
              setTarget(null)
            } else {
              schedule()
            }
          })
          return
        }
        unsubscribe()
        setTarget(null)
      })
    }
    const unsubscribe = store.subscribe(schedule)
    schedule()
    return () => {
      disposed = true
      unsubscribe()
      if (frame !== null) cancelAnimationFrame(frame)
      if (verifyFrame !== null) cancelAnimationFrame(verifyFrame)
    }
  }, [target, visible, store, getNodesBounds, setViewport])

  return { focusNode, fitGraph }
}
