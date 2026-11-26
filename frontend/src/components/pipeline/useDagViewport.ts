import { useCallback, useEffect, useState } from 'react'
import { getViewportForBounds, useReactFlow, useStoreApi } from '@xyflow/react'

export const DAG_MIN_ZOOM = 0.12
const MAX_FIT_ZOOM = 1.05
const MIN_READABLE_ZOOM = 0.68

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
        const viewport = getViewportForBounds(bounds, width, height, DAG_MIN_ZOOM, MAX_FIT_ZOOM, node ? 0.38 : 0.14)
        const preferReadable = target.kind === 'initial' && viewport.zoom < MIN_READABLE_ZOOM
        const duration = node && !window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 220 : 0
        unsubscribe()
        void setViewport(preferReadable ? {
          x: 22 - bounds.x * MIN_READABLE_ZOOM,
          y: 24 - bounds.y * MIN_READABLE_ZOOM,
          zoom: MIN_READABLE_ZOOM,
        } : viewport, { duration })
        setTarget(null)
      })
    }
    const unsubscribe = store.subscribe(schedule)
    schedule()
    return () => {
      unsubscribe()
      if (frame !== null) cancelAnimationFrame(frame)
    }
  }, [target, visible, store, getNodesBounds, setViewport])

  return { focusNode, fitGraph }
}
