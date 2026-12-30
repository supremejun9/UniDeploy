import type { QueryClient } from '@tanstack/react-query'

/**
 * 统一查询键与跨域失效辅助：收口分散在各页面/弹窗的同域 queryKey，
 * 确保增删改操作后所有列表、下拉字典与命令面板缓存同步刷新。
 */
export const queryKeys = {
  environments: {
    all: ['environments'] as const,
    active: ['environments-active'] as const,
    options: ['environments-options'] as const,
    forHistory: ['environments-for-history'] as const,
    palette: ['palette-environments'] as const,
    dashboard: ['dashboard-environments'] as const,
  },
  applications: {
    all: ['applications'] as const,
    forDeploy: ['applications-for-deploy'] as const,
    forHistory: ['applications-for-history'] as const,
    forPipeline: ['applications-for-pipeline'] as const,
    options: ['applications-options'] as const,
    palette: ['palette-applications'] as const,
    deploymentLocations: ['application-deployment-locations'] as const,
    workspaceMyApps: ['workspace-my-apps'] as const,
  },
  deployments: {
    all: ['deployments'] as const,
    detailForApp: ['application-detail-deployments'] as const,
    runtimeConfig: ['application-runtime-config'] as const,
    argocdStatus: ['application-argocd-status'] as const,
    detailPods: ['application-detail-pods'] as const,
    workspaceRunning: ['workspace-running-deploys'] as const,
    diagnosis: ['deployment-diagnosis'] as const,
  },
  configFiles: {
    all: ['application-config-files'] as const,
    byAppEnv: (applicationId: string, environmentId: string) =>
      ['application-config-files', applicationId, environmentId] as const,
  },
  businessSecrets: {
    all: ['application-business-secrets'] as const,
    byAppEnv: (applicationId: string, environmentId: string) =>
      ['application-business-secrets', applicationId, environmentId] as const,
  },
  releaseTrains: {
    all: ['release-trains'] as const,
    detail: (id: string) => ['release-trains', 'detail', id] as const,
  },
  baseImages: {
    all: ['base-images'] as const,
    options: ['base-image-options'] as const,
  },
  buildCredentials: {
    all: ['build-credentials'] as const,
    options: ['build-credential-options'] as const,
  },
  credentials: {
    all: ['credentials'] as const,
    options: ['credential-options'] as const,
  },
  projectGroups: {
    all: ['project-groups'] as const,
  },
} as const

export function invalidateEnvironments(queryClient: QueryClient): Promise<void[]> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.environments.all }),
    queryClient.invalidateQueries({ queryKey: queryKeys.environments.active }),
    queryClient.invalidateQueries({ queryKey: queryKeys.environments.options }),
    queryClient.invalidateQueries({ queryKey: queryKeys.environments.forHistory }),
    queryClient.invalidateQueries({ queryKey: queryKeys.environments.palette }),
    queryClient.invalidateQueries({ queryKey: queryKeys.environments.dashboard }),
  ])
}

export function invalidateApplications(queryClient: QueryClient): Promise<void[]> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.all }),
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.forDeploy }),
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.forHistory }),
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.forPipeline }),
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.options }),
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.palette }),
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.deploymentLocations }),
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.workspaceMyApps }),
    queryClient.invalidateQueries({ queryKey: queryKeys.environments.all }),
  ])
}

export function invalidateDeployments(queryClient: QueryClient): Promise<void[]> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.deployments.all }),
    queryClient.invalidateQueries({ queryKey: queryKeys.deployments.detailForApp }),
    queryClient.invalidateQueries({ queryKey: queryKeys.deployments.runtimeConfig }),
    queryClient.invalidateQueries({ queryKey: queryKeys.deployments.workspaceRunning }),
  ])
}

export function invalidateBaseImages(queryClient: QueryClient): Promise<void[]> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.baseImages.all }),
    queryClient.invalidateQueries({ queryKey: queryKeys.baseImages.options }),
  ])
}

export function invalidateBuildCredentials(queryClient: QueryClient): Promise<void[]> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.buildCredentials.all }),
    queryClient.invalidateQueries({ queryKey: queryKeys.buildCredentials.options }),
  ])
}

export function invalidateCredentials(queryClient: QueryClient): Promise<void[]> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.credentials.all }),
    queryClient.invalidateQueries({ queryKey: queryKeys.credentials.options }),
  ])
}

export function invalidateProjectGroups(queryClient: QueryClient): Promise<void[]> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.projectGroups.all }),
    queryClient.invalidateQueries({ queryKey: queryKeys.applications.all }),
  ])
}

export function invalidateReleaseTrains(queryClient: QueryClient): Promise<void[]> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.releaseTrains.all }),
  ])
}
