import type { ReactNode } from 'react'
import { Tooltip } from 'antd'

/**
 * 无权限写操作的禁用态容器：悬浮提示缺少的权限。
 * antd 的 disabled 按钮不触发鼠标事件，Tooltip 需以 span 承接 hover。
 */
export default function DisabledWithReason({ reason, children }: { reason: string; children: ReactNode }) {
  return (
    <Tooltip title={reason}>
      <span style={{ cursor: 'not-allowed', display: 'inline-flex' }}>{children}</span>
    </Tooltip>
  )
}
