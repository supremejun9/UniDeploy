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
      // 回跳编辑器仅携带来源应用（S3 流水线归属应用级，不强制锁死单一环境）
      onOpenEditor={(pid, ctx) => {
        const params = new URLSearchParams()
        if (ctx?.appName) params.set('app_name', ctx.appName)
        const qs = params.toString()
        navigate(`/pipelines/dag/${pid}/edit${qs ? `?${qs}` : ''}`)
      }}
      onOpenBuildLogs={(id) => navigate(`/builds/${id}`)}
      onOpenApp={(appId) => navigate(`/applications/${appId}?tab=pipeline`)}
    />
  )
}
