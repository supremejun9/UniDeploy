import { useEffect, useState } from 'react'
import { Modal } from 'antd'
import { useQuery } from '@tanstack/react-query'
import { useBlocker, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import PipelineEditor from '../components/pipeline/editor/PipelineEditor'
import { listPipelineRuns } from '../api/pipelines'

/**
 * DAG 编排画布页：React Flow 三栏编辑器，占满内容区高度（MainLayout 面包屑已标识页面）。
 * dirty 时统一拦截离开：返回按钮/路由跳转经 useBlocker（data router）弹确认，
 * 刷新/关页由编辑器内 beforeunload 兜底。
 *
 * 应用详情环境页签进入时经 URL 携带 app_name/env_id 上下文（运行详情「查看编排」
 * 回跳携带 app_name/env_name），编辑器把 deploy 节点目标写死为「当前应用 + 进入时环境」
 * （uat 进入只能发 uat）。
 */
export default function PipelineDagEditorPage() {
  const { pipelineId } = useParams<{ pipelineId: string }>()
  const [searchParams] = useSearchParams()
  const navigate = useNavigate()
  const [dirty, setDirty] = useState(false)
  const blocker = useBlocker(dirty)
  const { state: blockerState, proceed, reset } = blocker
  const appNameParam = searchParams.get('app_name') ?? undefined

  // 直接访问编排页（无 app_name 上下文）时，用最近一次运行反查应用名，面包屑保持完整
  const { data: latestRun } = useQuery({
    queryKey: ['pipeline-latest-run-for-name', pipelineId],
    queryFn: () => listPipelineRuns({ pipeline_id: pipelineId!, page_size: 1 }),
    enabled: !!pipelineId && !appNameParam,
    staleTime: 60_000,
  })
  const applicationName = appNameParam ?? latestRun?.items?.[0]?.application_name

  // 路由离开被拦截：弹确认框，确认放行导航、取消留在编辑页
  useEffect(() => {
    if (blockerState !== 'blocked') return
    const modal = Modal.confirm({
      title: '有未保存的修改',
      content: '离开将丢失未保存的编排修改，确定离开吗？',
      okText: '离开',
      okType: 'danger',
      cancelText: '继续编辑',
      onOk: () => proceed(),
      onCancel: () => reset(),
    })
    return () => modal.destroy()
  }, [blockerState, proceed, reset])

  if (!pipelineId) return null
  return (
    <PipelineEditor
      pipelineId={pipelineId}
      applicationName={applicationName}
      fixedAppName={appNameParam}
      fixedEnvId={searchParams.get('env_id') ?? undefined}
      fixedEnvName={searchParams.get('env_name') ?? undefined}
      onDirtyChange={setDirty}
      onBack={() => navigate(-1)}
      onTriggered={(runId) => navigate(`/pipelines/dag-runs/${runId}`)}
      onOpenRun={(runId) => navigate(`/pipelines/dag-runs/${runId}`)}
    />
  )
}
