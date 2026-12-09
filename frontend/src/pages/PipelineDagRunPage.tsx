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
      // 回跳编辑器携带来源应用/环境：deploy 节点目标在编辑器内保持锁定（同来源页签进入语义）
      onOpenEditor={(pid, ctx) => {
        const params = new URLSearchParams()
        if (ctx?.appName) params.set('app_name', ctx.appName)
        if (ctx?.envName) params.set('env_name', ctx.envName)
        const qs = params.toString()
        navigate(`/pipelines/dag/${pid}/edit${qs ? `?${qs}` : ''}`)
      }}
    />
  )
}
