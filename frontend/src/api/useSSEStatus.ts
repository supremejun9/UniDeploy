import { useEffect, useState } from 'react'
import { getSSEConnectionStatus, subscribeSSEStatus, type SSEConnectionStatus } from './sse'

/** SSE 连接状态的 React 消费口：运行视图据此渲染「断线重连中」横幅（P1-1） */
export function useSSEStatus(): SSEConnectionStatus {
  const [status, setStatus] = useState<SSEConnectionStatus>(getSSEConnectionStatus)
  useEffect(() => subscribeSSEStatus(setStatus), [])
  return status
}
