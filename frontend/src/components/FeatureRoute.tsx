import { Outlet, useNavigate } from 'react-router-dom'
import { Button, Result, Spin } from 'antd'
import { DEFAULT_PLATFORM_FEATURES, usePlatformFeaturesQuery } from '../api/features'
import type { PlatformFeatures } from '../api/features'
import { useAuthStore } from '../stores/authStore'

interface FeatureRouteProps {
  feature: keyof PlatformFeatures
  title?: string
  description?: string
}

/** 特性开关路由守卫：关闭状态下直达 URL 不暴露已下线/未启用模块，给出明确返回引导 */
export default function FeatureRoute({
  feature,
  title = '该功能模块未开启',
  description = '当前环境未启用此特性开关，如需使用请联系平台管理员。',
}: FeatureRouteProps) {
  const navigate = useNavigate()
  const user = useAuthStore((s) => s.user)
  const featuresQuery = usePlatformFeaturesQuery(!!user)

  if (featuresQuery.isLoading) {
    return (
      <div style={{ display: 'flex', justifyContent: 'center', padding: 64 }}>
        <Spin />
      </div>
    )
  }

  if (featuresQuery.isError && !featuresQuery.data) {
    return (
      <Result
        status="warning"
        title="功能开关状态加载失败"
        subTitle="网络连接波动或服务暂时不可用，请点击重试。"
        extra={
          <Button type="primary" loading={featuresQuery.isFetching} onClick={() => void featuresQuery.refetch()}>
            重试加载
          </Button>
        }
      />
    )
  }

  const features = featuresQuery.data ?? DEFAULT_PLATFORM_FEATURES

  if (!features[feature]) {
    return (
      <Result
        status="403"
        title={title}
        subTitle={description}
        extra={
          <Button type="primary" onClick={() => navigate('/dashboard', { replace: true })}>
            返回仪表盘
          </Button>
        }
      />
    )
  }

  return <Outlet />
}
