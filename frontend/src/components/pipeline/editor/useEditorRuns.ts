import { useCallback, useEffect, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import type { MessageInstance } from 'antd/es/message/interface'
import { listPipelineRuns, triggerPipelineBuild } from '../../../api/pipelines'
import { extractErrorMessage } from '../../../api/client'
import type { PipelineRun } from '../../../types/pipeline'

/** 运行 Tab 状态文案（与运行页保持一致） */
export const RUN_STATUS_LABEL: Record<string, string> = {
  pending: '等待中',
  running: '运行中',
  success: '成功',
  failed: '失败',
  skipped: '已跳过',
  aborted: '已中止',
  cancelled: '已取消',
}

export function formatRunTime(value: string | null | undefined): string {
  if (!value) return '—'
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}

interface EditorRunsOptions {
  pipelineId: string
  messageApi: MessageInstance
  inspectorTab: 'node' | 'run' | 'pipeline'
  onTriggered?: (runId: string) => void
  onOpenRun?: (runId: string) => void
}

/** 触发构建 / 最近运行查询：编辑器顶栏与运行 Tab 共用的一条运行链路 */
export function useEditorRuns({ pipelineId, messageApi, inspectorTab, onTriggered, onOpenRun }: EditorRunsOptions) {
  // 触发构建：成功回调宿主跳运行详情；失败信息落 Alert（如未配编排节点/成环/幽灵依赖的后端 400）
  const [triggerError, setTriggerError] = useState<string | null>(null)
  const triggerMutation = useMutation({
    mutationFn: () => triggerPipelineBuild(pipelineId),
    onSuccess: (run) => {
      setTriggerError(null)
      messageApi.success('已触发运行，即将打开运行视图')
      onTriggered?.(run.id)
    },
    onError: (err) => setTriggerError(extractErrorMessage(err)),
  })

  // 查看最近运行：点击时手动查询（避免挂载即拉数据），无记录用 message 提示，查询失败落 Alert；
  // in-flight 守卫防连点重复请求
  const [lastRunError, setLastRunError] = useState<string | null>(null)
  const [lastRunLoading, setLastRunLoading] = useState(false)
  const [latestRun, setLatestRun] = useState<PipelineRun | null>(null)
  const [latestRunLoading, setLatestRunLoading] = useState(false)
  const openLastRun = useCallback(async () => {
    if (lastRunLoading) return
    setLastRunLoading(true)
    setLastRunError(null)
    try {
      const res = await listPipelineRuns({ pipeline_id: pipelineId, page_size: 1 })
      const latest = res.items[0]
      if (!latest) {
        messageApi.info('该流水线还没有运行记录，先触发一次构建吧')
        return
      }
      onOpenRun?.(latest.id)
    } catch (err) {
      setLastRunError(extractErrorMessage(err))
    } finally {
      setLastRunLoading(false)
    }
  }, [lastRunLoading, pipelineId, onOpenRun, messageApi])

  // 运行 Tab 打开时按需拉取最近一次运行
  useEffect(() => {
    if (inspectorTab !== 'run') return
    let alive = true
    setLatestRunLoading(true)
    setLastRunError(null)
    listPipelineRuns({ pipeline_id: pipelineId, page_size: 1 })
      .then((res) => { if (alive) setLatestRun(res.items[0] ?? null) })
      .catch((err) => {
        if (alive) {
          setLatestRun(null)
          setLastRunError(extractErrorMessage(err))
        }
      })
      .finally(() => { if (alive) setLatestRunLoading(false) })
    return () => { alive = false }
  }, [inspectorTab, pipelineId])

  return {
    triggerError,
    setTriggerError,
    triggerMutation,
    lastRunError,
    setLastRunError,
    lastRunLoading,
    latestRun,
    latestRunLoading,
    openLastRun,
  }
}
