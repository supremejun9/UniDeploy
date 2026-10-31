import { useEffect, useRef, useState } from 'react'
import { Alert, Drawer, Typography } from 'antd'
import { buildNodeLogsWebSocketUrl, type NodeLogFrame } from '../../../api/pipelines'
import { fetchWsTicket } from '../../../api/pods'
import { extractErrorMessage } from '../../../api/client'
import LogViewer from '../../LogViewer'
import { NODE_STATUS_STYLE, metaOfNode } from '../dagMeta'
import ApprovalPanel from './ApprovalPanel'
import type { PipelineRunNodeView } from '../../../types/pipeline'

interface NodeLogDrawerProps {
  node: PipelineRunNodeView | null
  onClose: () => void
  /** 审批动作成功后回调（运行画布刷新节点状态） */
  onApprovalChanged?: () => void
}

const RECONNECT_DELAY_MS = 3000

/**
 * 节点日志抽屉：统一走节点 WS（后端对终态节点回放 log_snapshot，
 * 活跃节点流式跟随容器）。ws_unsupported（argocd 等无 K8s Job 类型）与
 * missing_external_ref（Job 尚未拉起）显示明确提示，后者自动延迟重连。
 */
export default function NodeLogDrawer({ node, onClose, onApprovalChanged }: NodeLogDrawerProps) {
  const [lines, setLines] = useState<string[]>([])
  const [notice, setNotice] = useState<string | null>(null)
  const [closed, setClosed] = useState(false)
  const wsRef = useRef<WebSocket | null>(null)
  const retryRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  useEffect(() => {
    if (!node) return
    let disposed = false
    setLines([])
    setNotice(null)
    setClosed(false)

    const clearRetry = () => {
      if (retryRef.current) {
        clearTimeout(retryRef.current)
        retryRef.current = null
      }
    }

    const connect = async () => {
      try {
        const ticket = await fetchWsTicket()
        if (disposed) return
        const ws = new WebSocket(buildNodeLogsWebSocketUrl(node.id, ticket))
        wsRef.current = ws
        ws.onmessage = (e) => {
          try {
            const frame = JSON.parse(e.data as string) as NodeLogFrame
            if (frame.type === 'log' && frame.content) {
              setLines((prev) => [...prev, frame.content as string])
            } else if (frame.type === 'error') {
              if (frame.reason === 'ws_unsupported') {
                setNotice('该节点类型无 K8s 日志流（部署走部署记录链路），可在部署历史查看详情')
              } else if (frame.reason === 'missing_external_ref') {
                setNotice('节点任务尚未拉起（排队/调度中），稍后自动重试…')
                clearRetry()
                retryRef.current = setTimeout(() => {
                  if (!disposed) void connect()
                }, RECONNECT_DELAY_MS)
              } else {
                setNotice(`日志流错误：${frame.reason}`)
              }
              ws.close()
            } else if (frame.type === 'done') {
              setClosed(true)
              ws.close()
            }
          } catch {
            // 单帧解析失败忽略，流继续
          }
        }
        ws.onerror = () => setNotice('日志连接异常，请稍后重试')
        ws.onclose = () => {
          if (wsRef.current === ws) wsRef.current = null
        }
      } catch (err) {
        if (!disposed) setNotice(extractErrorMessage(err))
      }
    }

    void connect()
    return () => {
      disposed = true
      clearRetry()
      wsRef.current?.close()
      wsRef.current = null
    }
  }, [node])

  const statusStyle = node ? (NODE_STATUS_STYLE[node.status] ?? NODE_STATUS_STYLE.pending) : null
  const nodeMeta = node ? metaOfNode(node.node_type, node.config_snapshot) : null

  return (
    <Drawer
      open={!!node}
      onClose={onClose}
      width={680}
      title={
        node ? (
          <Typography.Text strong>
            节点日志 · {node.node_name}
            {statusStyle && (
              <Typography.Text type="secondary" style={{ fontSize: 12, marginLeft: 8 }}>
                {statusStyle.text}
              </Typography.Text>
            )}
          </Typography.Text>
        ) : (
          ''
        )
      }
    >
      {node && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          {node.node_type === 'approval' && (
            <ApprovalPanel runId={node.run_id} nodeRunId={node.id} onChanged={onApprovalChanged} />
          )}
          {node.status === 'failed' && node.failure_detail && (
            <Alert
              type="error"
              showIcon
              data-testid="node-failure-summary"
              message={node.failure_detail.summary}
              description={
                <div style={{ fontSize: 12 }}>
                  {node.failure_detail.category ? <div>类别：{node.failure_detail.category}</div> : null}
                  {node.failure_detail.evidence ? <div>证据：{node.failure_detail.evidence}</div> : null}
                  {node.failure_detail.suggestion ? <div>建议：{node.failure_detail.suggestion}</div> : null}
                </div>
              }
            />
          )}
          {notice && <Alert type="info" showIcon message={notice} data-testid="node-log-notice" />}
          {nodeMeta && (
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {nodeMeta.label}
              {node.external_ref ? ` · ref: ${node.external_ref}` : ''}
            </Typography.Text>
          )}
          <LogViewer
            lines={lines}
            height={520}
            showLineNumbers
            emptyText={closed ? '该节点没有产生日志' : '等待日志输出…'}
            downloadName={`node-${node.node_name}.log`}
          />
        </div>
      )}
    </Drawer>
  )
}
