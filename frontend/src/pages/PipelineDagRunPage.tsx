import { useNavigate, useParams } from 'react-router-dom'
import PipelineRunView from '../components/pipeline/view/PipelineRunView'
export default function PipelineDagRunPage() {
  const { runId } = useParams<{ runId: string }>()
  const navigate = useNavigate()
  if (!runId) return null
  return (
    <PipelineRunView
      runId={runId}
      onBack={() => navigate(-1)}
      onOpenEditor={(pid) => navigate(`/pipelines/dag/${pid}/edit`)}
    />
  )
}
