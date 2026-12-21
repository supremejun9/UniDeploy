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
      // 回跳编辑器携带来源应用与环境上下文，锁定目标环境防误发
      onOpenEditor={(pid, ctx) => {
        const params = new URLSearchParams()
        if (ctx?.appName) params.set('app_name', ctx.appName)
        if (ctx?.envId) params.set('env_id', ctx.envId)
        if (ctx?.envName) params.set('env_name', ctx.envName)
        const qs = params.toString()
        navigate(`/pipelines/dag/${pid}/edit${qs ? `?${qs}` : ''}`)
      }}
      onOpenBuildLogs={(id) => navigate(`/builds/${id}`)}
      onOpenRecords={() => navigate('/records?tab=builds')}
      onGoHome={() => navigate('/dashboard')}
      onOpenApp={(appId, envId) =>
        navigate(`/applications/${appId}?tab=pipeline${envId ? `&env=${encodeURIComponent(envId)}` : ''}`)
      }
    />
  )
}
