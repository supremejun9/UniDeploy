import { useNavigate, useParams } from 'react-router-dom'
import PipelineEditor from '../components/pipeline/editor/PipelineEditor'
import PageHeader from '../components/ui/PageHeader'

/** DAG 编排画布页：React Flow 三栏编辑器 */
export default function PipelineDagEditorPage() {
  const { pipelineId } = useParams<{ pipelineId: string }>()
  const navigate = useNavigate()
  if (!pipelineId) return null
  return (
    <div>
      <PageHeader title="流水线编排" subtitle="拖拽节点、连线依赖、配置参数后全量保存" />
      <PipelineEditor pipelineId={pipelineId} onBack={() => navigate(-1)} />
    </div>
  )
}
