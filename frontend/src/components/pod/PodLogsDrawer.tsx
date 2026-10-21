import { useEffect, useMemo, useState } from 'react'
import { SearchOutlined } from '@ant-design/icons'
import { Button, Drawer, Input, Select, Space, Tag, Typography } from 'antd'
import { getPodLogs } from '../../api/pods'
import { subscribeEvents } from '../../api/sse'
import { extractErrorMessage } from '../../api/client'
import LogViewer from '../LogViewer'
import type { PodSummary } from '../../types/pod'

interface PodLogsDrawerProps {
  applicationId: string
  pod: PodSummary | null
  onClose: () => void
}

/**
 * Pod 实时日志抽屉：每 2 秒轮询最近 30 秒日志窗口，自动滚动（上滚暂停），
 * 支持暂停跟随、复制全部与关键字过滤。
 */
export default function PodLogsDrawer({ applicationId, pod, onClose }: PodLogsDrawerProps) {
  const [container, setContainer] = useState<string>('')
  const [lines, setLines] = useState<string[]>([])
  const [error, setError] = useState<string>('')
  const [follow, setFollow] = useState(true)
  const [filter, setFilter] = useState('')
  const [fetchedAt, setFetchedAt] = useState<string>('')

  useEffect(() => {
    if (pod) {
      setContainer(pod.containers[0]?.name ?? '')
      setLines([])
      setError('')
      setFilter('')
      setFollow(true)
    }
  }, [pod])

  useEffect(() => {
    if (!pod) return
    let stopped = false

    const fetchLogs = async () => {
      try {
        const result = await getPodLogs(applicationId, pod.namespace, pod.name, {
          container: container || undefined,
          environment: pod.environment,
          since: 30,
        })
        if (stopped) return
        setError('')
        setFetchedAt(result.fetched_at)
        const newLines = result.log.length > 0 ? result.log.replace(/\n$/, '').split('\n') : []
        setLines(newLines)
      } catch (err) {
        if (!stopped) setError(extractErrorMessage(err))
      }
    }

    void fetchLogs()
    // 兜底 60s 拉取；本应用的部署事件经 SSE 触发立即刷新（无关应用事件不重拉日志）
    const timer = window.setInterval(fetchLogs, 60000)
    const unsubscribe = subscribeEvents((evt) => {
      if (stopped) return
      if (evt.application_id && evt.application_id !== applicationId) return
      void fetchLogs()
    })
    return () => {
      stopped = true
      window.clearInterval(timer)
      unsubscribe()
    }
  }, [pod, container, applicationId])

  const displayLines = useMemo(() => {
    if (!filter.trim()) return lines
    const keyword = filter.trim().toLowerCase()
    return lines.filter((line) => line.toLowerCase().includes(keyword))
  }, [lines, filter])

  const containerOptions = pod?.containers.map((c) => ({ value: c.name, label: c.name })) ?? []

  return (
    <Drawer
      className="ud-pod-log-drawer"
      title={
        <Space size="small" wrap>
          <Typography.Text strong>日志</Typography.Text>
          <Typography.Text code>{pod?.name}</Typography.Text>
          {pod && <Tag color="geekblue">{pod.environment}</Tag>}
          {pod?.reason && <Tag color="orange">{pod.reason}</Tag>}
        </Space>
      }
      placement="right"
      width={860}
      open={!!pod}
      onClose={onClose}
      destroyOnClose
    >
      {pod && (
        <Space direction="vertical" size="small" style={{ width: '100%' }}>
          <Space wrap>
            {containerOptions.length > 1 && (
              <Select
                size="small"
                style={{ width: 200 }}
                value={container}
                onChange={setContainer}
                options={containerOptions}
                placeholder="选择容器"
              />
            )}
            <Input
              size="small"
              allowClear
              prefix={<SearchOutlined />}
              placeholder="过滤关键字"
              style={{ width: 220 }}
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {follow ? '自动滚动中' : '已暂停自动滚动'}
            </Typography.Text>
          </Space>
          {error && <Typography.Text type="danger">{error}</Typography.Text>}
          <LogViewer
            lines={displayLines}
            height="calc(100vh - 190px)"
            emptyText={error ? '日志加载失败' : '暂无日志输出…'}
            follow={follow}
            extra={
              <Button
                size="small"
                type={follow ? 'default' : 'primary'}
                onClick={() => setFollow((v) => !v)}
              >
                {follow ? '暂停滚动' : '恢复滚动'}
              </Button>
            }
          />
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            每 2 秒刷新最近 30 秒日志
            {fetchedAt ? `，最近更新 ${new Date(fetchedAt).toLocaleTimeString()}` : ''}
            {`，共 ${displayLines.length} 行`}
          </Typography.Text>
        </Space>
      )}
    </Drawer>
  )
}
