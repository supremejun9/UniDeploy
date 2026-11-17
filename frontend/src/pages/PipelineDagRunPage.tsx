import { useNavigate, useParams } from 'react-router-dom'
import PipelineRunView from '../components/pipeline/view/PipelineRunView'
import PageHeader from '../components/ui/PageHeader'

/** DAG 运行视图页：只读画布 + 节点状态实时同步 + 节点日志抽屉 */
export default function PipelineDagRunPage() {
  const { runId } = useParams<{ runId: string }>()
  const navigate = useNavigate()
  if (!runId) return null
  return (
    <div>
      <PageHeader title="DAG 运行详情" subtitle="节点状态实时同步；点击节点查看实时日志" />
      <PipelineRunView
        runId={runId}
        onBack={() => navigate(-1)}
        onOpenEditor={(pid) => navigate(`/pipelines/dag/${pid}/edit`)}
      />
    </div>
  )
}
