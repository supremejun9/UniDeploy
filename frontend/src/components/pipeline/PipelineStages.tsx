import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Alert, Button, Space, Spin, Typography } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { getPipelineRunStages, getPipelineStageLog } from '../../api/pipelines'
import { extractErrorMessage } from '../../api/client'
import { isSSEHealthy } from '../../api/sse'
import { colors, ui } from '../../theme/tokens'
import LogViewer from '../LogViewer'
import StatusPill from '../ui/StatusPill'
import type { PillTone } from '../ui/StatusPill'
import EmptyState from '../EmptyState'

// 阶段底色与 pill 同语言：状态色 color-mix 派生，全部走 token 变量
const toneBg = (v: string) => `color-mix(in srgb, ${v} 8%, transparent)`

const statuses: Record<string, { text: string; tone: PillTone; background: string }> = {
  SUCCESS: { text: '成功', tone: 'success', background: toneBg('var(--ud-success)') },
  FAILED: { text: '失败', tone: 'error', background: toneBg('var(--ud-error)') },
  FAILURE: { text: '失败', tone: 'error', background: toneBg('var(--ud-error)') },
  IN_PROGRESS: { text: '执行中', tone: 'running', background: toneBg('var(--ud-running)') },
  RUNNING: { text: '执行中', tone: 'running', background: toneBg('var(--ud-running)') },
  PAUSED_PENDING_INPUT: { text: '等待人工确认', tone: 'warning', background: toneBg('var(--ud-warning)') },
  UNSTABLE: { text: '不稳定', tone: 'warning', background: toneBg('var(--ud-warning)') },
  ABORTED: { text: '已中止', tone: 'neutral', background: toneBg('var(--ud-neutral)') },
  NOT_EXECUTED: { text: '未执行', tone: 'neutral', background: toneBg('var(--ud-neutral)') },
  SKIPPED: { text: '已跳过', tone: 'neutral', background: toneBg('var(--ud-neutral)') },
}

export default function PipelineStages({ runId, active, hasBuild, provider }: {
  runId: string; active: boolean; hasBuild: boolean; provider?: 'jenkins' | 'native' | 'dag'
}) {
  const [selectedId, setSelectedId] = useState<string>()
  const stages = useQuery({
    queryKey: ['pipeline-stages', runId],
    queryFn: () => getPipelineRunStages(runId),
    enabled: hasBuild,
    refetchInterval: active ? (isSSEHealthy() ? 15000 : 3000) : false,
    retry: false,
  })
  const selected = stages.data?.find((stage) => stage.id === selectedId)
  const logs = useQuery({
    queryKey: ['pipeline-stage-log', runId, selectedId],
    queryFn: () => getPipelineStageLog(runId, selectedId!),
    enabled: !!selected,
    refetchInterval: active ? (isSSEHealthy() ? 15000 : 3000) : false,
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
  if (!hasBuild) {
    // 阶段视图仅 Jenkins 引擎提供：DAG/Native 即使仍在运行也没有构建号，
    // 不能再提示「排队中」，否则与实际已输出的日志矛盾（B4）
    const message = provider && provider !== 'jenkins'
      ? `${provider === 'dag' ? 'DAG' : 'Native'} 构建无 Jenkins 阶段视图，请查看下方节点日志与失败诊断`
      : active
        ? '构建正在排队，分配构建号后显示阶段'
        : '未创建 Jenkins 构建，请查看下方失败诊断'
    return <Alert showIcon type="info" message={message} />
  }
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
        <EmptyState description="Jenkins 尚未返回阶段；可先查看完整构建日志" kind="dag" />
      )}
      <div style={{ display: 'flex', gap: 8, overflowX: 'auto', paddingBottom: 8 }}>
        {stages.data?.map((stage) => {
          const meta = statuses[stage.status] ?? { text: stage.status || '未知', tone: 'neutral' as PillTone, background: toneBg('var(--ud-neutral)') }
          return (
            <button key={stage.id} type="button" aria-pressed={selectedId === stage.id}
              onClick={() => setSelectedId(stage.id)}
              style={{ minWidth: 150, maxWidth: 220, flexShrink: 0, cursor: 'pointer', borderRadius: 6,
                padding: 16, background: meta.background, color: ui.textPrimary,
                border: selectedId === stage.id ? `2px solid ${colors.primary}` : '2px solid var(--ud-glass-border)' }}>
              <strong style={{ display: 'block', marginBottom: 12, overflowWrap: 'anywhere' }}>{stage.name}</strong>
              <StatusPill tone={meta.tone}>{meta.text}</StatusPill>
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
