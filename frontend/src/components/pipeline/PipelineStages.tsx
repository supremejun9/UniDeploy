import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Alert, Button, Empty, Space, Spin, Tag, Typography } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { getPipelineRunStages, getPipelineStageLog } from '../../api/pipelines'
import { extractErrorMessage } from '../../api/client'
import { colors } from '../../theme/tokens'
import LogViewer from '../LogViewer'

const statuses: Record<string, { text: string; color: string; background: string }> = {
  SUCCESS: { text: '成功', color: 'success', background: 'color-mix(in srgb, var(--ud-success) 10%, var(--ud-glass-bg))' },
  FAILED: { text: '失败', color: 'error', background: 'color-mix(in srgb, var(--ud-error) 10%, var(--ud-glass-bg))' },
  FAILURE: { text: '失败', color: 'error', background: 'color-mix(in srgb, var(--ud-error) 10%, var(--ud-glass-bg))' },
  IN_PROGRESS: { text: '执行中', color: 'processing', background: 'color-mix(in srgb, var(--ud-running) 10%, var(--ud-glass-bg))' },
  RUNNING: { text: '执行中', color: 'processing', background: 'color-mix(in srgb, var(--ud-running) 10%, var(--ud-glass-bg))' },
  PAUSED_PENDING_INPUT: { text: '等待人工确认', color: 'warning', background: 'color-mix(in srgb, var(--ud-warning) 10%, var(--ud-glass-bg))' },
  UNSTABLE: { text: '不稳定', color: 'warning', background: 'color-mix(in srgb, var(--ud-warning) 10%, var(--ud-glass-bg))' },
  ABORTED: { text: '已中止', color: 'default', background: 'color-mix(in srgb, var(--ud-neutral) 10%, var(--ud-glass-bg))' },
  NOT_EXECUTED: { text: '未执行', color: 'default', background: 'color-mix(in srgb, var(--ud-neutral) 10%, var(--ud-glass-bg))' },
  SKIPPED: { text: '已跳过', color: 'default', background: 'color-mix(in srgb, var(--ud-neutral) 10%, var(--ud-glass-bg))' },
}

export default function PipelineStages({ runId, active, hasBuild }: {
  runId: string; active: boolean; hasBuild: boolean
}) {
  const [selectedId, setSelectedId] = useState<string>()
  const stages = useQuery({
    queryKey: ['pipeline-stages', runId],
    queryFn: () => getPipelineRunStages(runId),
    enabled: hasBuild,
    refetchInterval: active ? 3000 : false,
    retry: false,
  })
  const selected = stages.data?.find((stage) => stage.id === selectedId)
  const logs = useQuery({
    queryKey: ['pipeline-stage-log', runId, selectedId],
    queryFn: () => getPipelineStageLog(runId, selectedId!),
    enabled: !!selected,
    refetchInterval: active ? 3000 : false,
    retry: false,
  })
  const refreshStages = stages.refetch
  const refreshLogs = logs.refetch
  useEffect(() => {
    if (!active && hasBuild) {
      void refreshStages()
      if (selectedId) void refreshLogs()
    }
  }, [active, hasBuild, selectedId, refreshStages, refreshLogs])
  if (!hasBuild) return <Alert showIcon type="info" message={active ? '构建正在排队，分配构建号后显示阶段' : '未创建 Jenkins 构建，请查看下方失败诊断'} />
  return (
    <Space direction="vertical" size="middle" style={{ width: '100%', marginBottom: 16 }}>
      <Space>
        <Typography.Title level={5} style={{ margin: 0 }}>流水线阶段</Typography.Title>
        <Button size="small" icon={<ReloadOutlined />} onClick={() => {
          void stages.refetch()
          if (selected) void logs.refetch()
        }}>刷新阶段</Button>
        {active && <Typography.Text type="secondary">每 3 秒刷新</Typography.Text>}
      </Space>
      {stages.isError && <Alert type="warning" showIcon message={extractErrorMessage(stages.error)} />}
      {stages.isLoading && <Spin />}
      {!stages.isLoading && !stages.isError && !stages.data?.length && (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="Jenkins 尚未返回阶段；可先查看完整构建日志" />
      )}
      <div style={{ display: 'flex', gap: 8, overflowX: 'auto', paddingBottom: 8 }}>
        {stages.data?.map((stage) => {
          const meta = statuses[stage.status] ?? { text: stage.status || '未知', color: 'default', background: 'rgba(148, 163, 184, 0.08)' }
          return (
            <button key={stage.id} type="button" aria-pressed={selectedId === stage.id}
              onClick={() => setSelectedId(stage.id)}
              style={{ minWidth: 150, maxWidth: 220, flexShrink: 0, cursor: 'pointer', borderRadius: 6,
                padding: 16, background: meta.background, color: 'var(--ud-text-primary)',
                border: selectedId === stage.id ? `2px solid ${colors.primary}` : '2px solid rgba(148, 163, 184, 0.5)' }}>
              <strong style={{ display: 'block', marginBottom: 12, overflowWrap: 'anywhere' }}>{stage.name}</strong>
              <Tag color={meta.color}>{meta.text}</Tag>
              <div style={{ marginTop: 8 }}>{(stage.durationMillis / 1000).toFixed(1)} 秒</div>
            </button>
          )
        })}
      </div>
      {selected ? (
        <>
          <Typography.Text strong>阶段日志 · {selected.name}</Typography.Text>
          {logs.isLoading && <Spin />}
          {logs.isError && <Alert showIcon type="error" message={extractErrorMessage(logs.error)} />}
          {logs.data?.hasMore && <Alert showIcon type="info" message="阶段接口返回了部分日志，执行中会持续刷新；完整内容请查看完整构建日志" />}
          <LogViewer lines={logs.data?.text ? logs.data.text.split('\n') : []} height={320} />
        </>
      ) : !!stages.data?.length && <Typography.Text type="secondary">点击阶段查看该阶段的执行日志</Typography.Text>}
    </Space>
  )
}
