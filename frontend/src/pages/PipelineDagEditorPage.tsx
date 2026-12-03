import { useEffect, useState } from 'react'
import { Modal } from 'antd'
import { useBlocker, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import PipelineEditor from '../components/pipeline/editor/PipelineEditor'

/**
 * DAG 编排画布页：React Flow 三栏编辑器，占满内容区高度（MainLayout 面包屑已标识页面）。
 * dirty 时统一拦截离开：返回按钮/路由跳转经 useBlocker（data router）弹确认，
 * 刷新/关页由编辑器内 beforeunload 兜底。
 *
 * 应用详情环境页签进入时经 URL 携带 app_name/env_id 上下文：
 * 编辑器把 deploy 节点目标写死为「当前应用 + 进入时环境」（uat 进入只能发 uat）。
 */
export default function PipelineDagEditorPage() {
  const { pipelineId } = useParams<{ pipelineId: string }>()
  const [searchParams] = useSearchParams()
  const navigate = useNavigate()
  const [dirty, setDirty] = useState(false)
  const blocker = useBlocker(dirty)
  const { state: blockerState, proceed, reset } = blocker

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
      fixedAppName={searchParams.get('app_name') ?? undefined}
      fixedEnvId={searchParams.get('env_id') ?? undefined}
      onDirtyChange={setDirty}
      onBack={() => navigate(-1)}
      onTriggered={(runId) => navigate(`/pipelines/dag-runs/${runId}`)}
      onOpenRun={(runId) => navigate(`/pipelines/dag-runs/${runId}`)}
    />
  )
}
