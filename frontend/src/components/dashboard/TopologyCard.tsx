import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Skeleton } from 'antd'
import { NodeIndexOutlined } from '@ant-design/icons'
import { listAllApplications } from '../../api/applications'
import type { Application } from '../../types/application'
import type { EnvironmentHealth } from '../../types/dashboard'
import EmptyState from '../EmptyState'

const STATUS_COLOR: Record<EnvironmentHealth['cluster_status'], string> = {
  healthy: '#16A34A',
  unhealthy: '#DC2626',
  unknown: '#A1A1AA',
}

interface TopologyCardProps {
  /** 环境健康列表（Dashboard 已拉取，直接传入避免重复请求） */
  environments: EnvironmentHealth[] | undefined
  loading?: boolean
}

/** 部署拓扑：环境节点 → 该环境上运行的应用节点，点击应用跳详情 */
export default function TopologyCard({ environments, loading }: TopologyCardProps) {
  const navigate = useNavigate()
  const apps = useQuery({
    queryKey: ['topology-applications'],
    queryFn: listAllApplications,
    staleTime: 30_000,
  })

  // 按环境名分组（deployment_locations 装配的应用部署位置；一应用多环境会出现在多行）
  const groups = useMemo(() => {
    const list = apps.data ?? []
    const byEnv = new Map<string, { app: Application; namespace?: string }[]>()
    for (const app of list) {
      for (const loc of app.deployment_locations ?? []) {
        const arr = byEnv.get(loc.environment_name) ?? []
        arr.push({ app, namespace: loc.namespace })
        byEnv.set(loc.environment_name, arr)
      }
    }
    return (environments ?? []).map((env) => ({
      env,
      apps: byEnv.get(env.environment) ?? [],
    }))
  }, [apps.data, environments])

  if (loading) {
    return <Skeleton active paragraph={{ rows: 4 }} title={false} />
  }

  const empty = groups.every((g) => g.apps.length === 0)
  if (empty) {
    return <EmptyState description="暂无部署拓扑：应用配置部署环境后在此展示" />
  }

  return (
    <div className="topo-list">
      {groups.map(({ env, apps: envApps }) => (
        <div key={env.environment} className="topo-row">
          <span
            className="topo-env"
            style={{ cursor: 'default' }}
            title={`${env.total_pods} pods · ${env.deployment_success_rate}% 近 24h 成功率`}
          >
            <i
              className="topo-dot"
              style={{ background: STATUS_COLOR[env.cluster_status] }}
              aria-hidden="true"
            />
            <span>{env.environment}</span>
            <span className="topo-pods">{env.total_pods} pods</span>
          </span>
          <span className="topo-link" aria-hidden="true" />
          <div className="topo-apps">
            {envApps.length === 0 ? (
              <span className="topo-empty">该环境暂无应用部署</span>
            ) : (
              envApps.map(({ app }) => (
                <button
                  key={app.id}
                  type="button"
                  className="topo-app"
                  onClick={() => navigate(`/applications/${app.id}`)}
                  title={`查看 ${app.name}`}
                >
                  <NodeIndexOutlined style={{ fontSize: 11 }} />
                  {app.name}
                </button>
              ))
            )}
          </div>
        </div>
      ))}
    </div>
  )
}
