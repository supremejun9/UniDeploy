import { useEffect, useState } from 'react'
import { Modal } from 'antd'
import { useBlocker, useNavigate, useParams } from 'react-router-dom'
import PipelineEditor from '../components/pipeline/editor/PipelineEditor'
import PageHeader from '../components/ui/PageHeader'

/**
 * DAG 编排画布页：React Flow 三栏编辑器。
 * dirty 时统一拦截离开：返回按钮/路由跳转经 useBlocker（data router）弹确认，
 * 刷新/关页由编辑器内 beforeunload 兜底。
 */
export default function PipelineDagEditorPage() {
  const { pipelineId } = useParams<{ pipelineId: string }>()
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
    <div>
      <PageHeader title="流水线编排" subtitle="拖拽节点、连线依赖、配置参数后全量保存" />
      <PipelineEditor
        pipelineId={pipelineId}
        onDirtyChange={setDirty}
        onBack={() => navigate(-1)}
        onTriggered={(runId) => navigate(`/pipelines/dag-runs/${runId}`)}
        onOpenRun={(runId) => navigate(`/pipelines/dag-runs/${runId}`)}
      />
    </div>
  )
}
