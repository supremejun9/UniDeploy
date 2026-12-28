import { apiGet } from './client'
import { useQuery } from '@tanstack/react-query'


export interface PlatformFeatures {
  ssh_deploy_enabled: boolean
  artifacts_enabled: boolean
}

export const DEFAULT_PLATFORM_FEATURES: PlatformFeatures = {
  ssh_deploy_enabled: false,
  artifacts_enabled: false,
}

/** 读取后端平台特性开关（S8：控制 ssh_deploy 与制品管理实验入口显隐） */
export async function getPlatformFeatures(): Promise<PlatformFeatures> {
  const res = await apiGet<PlatformFeatures>('/v1/features')
  return res.data ?? DEFAULT_PLATFORM_FEATURES
}

/** 全局复用特性开关查询 Hook（返回完整 query 对象，便于路由守卫识别加载态） */
export function usePlatformFeaturesQuery(enabled = true) {
  return useQuery({
    queryKey: ['platform-features'],
    queryFn: getPlatformFeatures,
    enabled,
    staleTime: 5 * 60_000,
    retry: false,
  })
}

/** 全局复用特性开关查询（5 分钟缓存，失败安全降级为默认关闭） */
export function usePlatformFeatures(enabled = true): PlatformFeatures {
  const query = usePlatformFeaturesQuery(enabled)
  return query.data ?? DEFAULT_PLATFORM_FEATURES
}
