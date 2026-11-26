import { AimOutlined, MinusOutlined, PlusOutlined } from '@ant-design/icons'
import { Button } from 'antd'
import { useReactFlow, useViewport } from '@xyflow/react'

export default function DagCanvasTools({ disabled, onFit }: { disabled?: boolean; onFit: () => void }) {
  const { zoomIn, zoomOut } = useReactFlow()
  const { zoom } = useViewport()
  return (
    <div className="ud-dag-zoom" role="group" aria-label="画布缩放">
      <Button type="text" aria-label="缩小画布" title="缩小画布" icon={<MinusOutlined />} disabled={disabled} onClick={() => void zoomOut()} />
      <span aria-label="画布缩放比例" className="ud-mono">{Math.round(zoom * 100)}%</span>
      <Button type="text" aria-label="放大画布" title="放大画布" icon={<PlusOutlined />} disabled={disabled} onClick={() => void zoomIn()} />
      <Button type="text" aria-label="适应画布" title="适应画布" icon={<AimOutlined />} disabled={disabled} onClick={onFit} />
    </div>
  )
}
