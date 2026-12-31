import { useEffect, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import axios from 'axios'
import { Modal, message } from 'antd'
import {
  getApplication,
  getApplicationEnvPermissions,
  getApplicationRuntimeConfig,
  getApplicationValues,
} from '../../api/applications'
import { getDeploymentStatus, listDeployments, syncDeployment } from '../../api/deployments'
import { listApplicationPods } from '../../api/pods'
import { listEnvironments } from '../../api/environments'
import { queryKeys } from '../../api/queryKeys'
import { usePlatformFeatures } from '../../api/features'
import { extractErrorMessage } from '../../api/client'
import { useAuthStore } from '../../stores/authStore'
import { PERM, hasPerm } from '../../auth/permissions'
import { resolveEnvironmentBinding } from '../../utils/applicationBinding'
import type { Environment } from '../../types/environment'
import {
  buildEnvTabs,
  computePodsBadge,
  getValidDetailTabs,
  resolveDefaultEnvId,
} from './applicationDetailUtils'

/**
 * 应用详情页核心数据与交互状态 Hook：
 * 聚合应用详情、运行态、环境字典、Values、部署历史、Pods、ArgoCD 状态、URL 同步与草稿离开守卫。
 */
export function useApplicationDetail(id?: string) {
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.user)
  const storedPermissions = useAuthStore((s) => s.permissions)
  const features = usePlatformFeatures()
  const canEdit = hasPerm(user, storedPermissions, PERM.ApplicationsEdit)

  const [deployDraftDirty, setDeployDraftDirty] = useState(false)
  const [buildDraftDirty, setBuildDraftDirty] = useState(false)
  const [extraEnvIds, setExtraEnvIds] = useState<string[]>([])
  const [onboardTargetEnv, setOnboardTargetEnv] = useState<Environment | null>(null)

  // 跨应用跳转（/applications/:id1 → :id2）时重置应用局部状态，避免草稿标记或预接入环境串味
  useEffect(() => {
    setExtraEnvIds([])
    setDeployDraftDirty(false)
    setBuildDraftDirty(false)
    setOnboardTargetEnv(null)
  }, [id])

  const [searchParams, setSearchParams] = useSearchParams()
  const validTabs = getValidDetailTabs(features.artifacts_enabled)
  const rawTab = searchParams.get('tab') ?? 'overview'
  const tab = validTabs.includes(rawTab) ? rawTab : 'overview'

  const appQuery = useQuery({
    queryKey: ['application', id],
    queryFn: () => getApplication(id!),
    enabled: !!id,
    refetchInterval: (query) => (query.state.data?.takeover?.status === 'registered' ? 30000 : false),
  })
  const app = appQuery.data

  const runtimeQuery = useQuery({
    queryKey: ['application-runtime-config', id],
    queryFn: () => getApplicationRuntimeConfig(id!),
    enabled: !!id,
    refetchInterval: 60000,
  })

  const environmentsQuery = useQuery({
    queryKey: queryKeys.environments.active,
    queryFn: () => listEnvironments({ is_active: true }),
    staleTime: 60_000,
  })

  const requestedEnv = searchParams.get('env') ?? ''

  const envTabs = useMemo(
    () => buildEnvTabs(app, runtimeQuery.data, environmentsQuery.data, extraEnvIds, requestedEnv),
    [app, runtimeQuery.data, environmentsQuery.data, extraEnvIds, requestedEnv],
  )

  const defaultEnvId = useMemo(
    () => resolveDefaultEnvId(app, envTabs, environmentsQuery.data),
    [app, envTabs, environmentsQuery.data],
  )
  const activeEnvId = envTabs.some((e) => e.id === requestedEnv) ? requestedEnv : defaultEnvId
  const activeEnvName = envTabs.find((e) => e.id === activeEnvId)?.name
  const activeEnv = (environmentsQuery.data ?? []).find((e) => e.id === activeEnvId)
  const isHostEnv = activeEnv?.env_type === 'host'
  const effectiveTab =
    isHostEnv && tab === 'pods' ? 'docker' : !isHostEnv && tab === 'docker' ? 'pods' : tab

  // 按环境类型严格隔离可接入环境：Docker 主机应用仅展示其他 Docker 主机环境，K8s 应用仅展示其他 K8s 环境
  const appEnvKind = useMemo<'host' | 'gitops' | null>(() => {
    const envs = environmentsQuery.data ?? []
    if (activeEnv) return activeEnv.env_type === 'host' ? 'host' : 'gitops'
    for (const t of envTabs) {
      const found = envs.find((e) => e.id === t.id)
      if (found) return found.env_type === 'host' ? 'host' : 'gitops'
    }
    return null
  }, [activeEnv, envTabs, environmentsQuery.data])

  const availableEnvsToAdd = useMemo(
    () =>
      (environmentsQuery.data ?? []).filter((e) => {
        if (envTabs.some((t) => t.id === e.id)) return false
        if (appEnvKind) {
          return (e.env_type ?? 'gitops') === appEnvKind
        }
        return true
      }),
    [environmentsQuery.data, envTabs, appEnvKind],
  )

  const envRows = useMemo(
    () => (runtimeQuery.data ?? []).filter((r) => r.environment_id === activeEnvId),
    [runtimeQuery.data, activeEnvId],
  )
  const envBinding = resolveEnvironmentBinding(app, activeEnvId)

  const envPermissionsQuery = useQuery({
    queryKey: ['application-env-permissions', user?.id, id, activeEnvId ?? ''],
    queryFn: () => getApplicationEnvPermissions(id!, activeEnvId!),
    enabled: !!id && !!activeEnvId,
    staleTime: 30_000,
    retry: false,
  })

  const valuesQuery = useQuery({
    queryKey: ['application-values', user?.id, id, activeEnvId ?? ''],
    queryFn: () => getApplicationValues(id!, activeEnvId!),
    enabled: !!id && !!activeEnvId && environmentsQuery.isSuccess && !isHostEnv,
    refetchOnWindowFocus: false,
    retry: false,
  })
  const valuesUnbound =
    valuesQuery.isError &&
    axios.isAxiosError(valuesQuery.error) &&
    [404, 409].includes(valuesQuery.error.response?.status ?? 0)

  const deploymentsQuery = useQuery({
    queryKey: ['application-detail-deployments', id, activeEnvId ?? 'all'],
    queryFn: () =>
      listDeployments({
        application_id: id,
        ...(activeEnvId ? { environment_id: activeEnvId } : {}),
        page: 1,
        page_size: 10,
      }),
    enabled: !!id && !!app,
    placeholderData: keepPreviousData,
    refetchInterval: (query) => {
      const items = query.state.data?.items ?? []
      const hasActive = items.some(
        (r) => r.status === 'pending' || r.status === 'running' || r.post_watch_status === 'watching',
      )
      return hasActive ? 3000 : false
    },
  })

  // 与 PodsPanel 共享同一 queryKey（['application-pods', id, envName, undefined]），消除重复 60s Pod 轮询
  const resolvedPodEnvName = activeEnv?.name ?? envRows[0]?.environment_name ?? ''
  const podsQuery = useQuery({
    queryKey: ['application-pods', id, resolvedPodEnvName, undefined],
    queryFn: () =>
      listApplicationPods(id!, { environment: resolvedPodEnvName, status: undefined }),
    enabled: !!id && !isHostEnv && resolvedPodEnvName !== '',
    refetchInterval: 60000,
  })

  const envDeployments = deploymentsQuery.data?.items ?? []
  const envLatestDeployment = envDeployments[0] ?? null
  const deploymentsStale = deploymentsQuery.isPlaceholderData

  const envPods = useMemo(() => {
    if (envRows.length === 0) return undefined
    const envName = envRows[0]?.environment_name
    const all = podsQuery.data ?? []
    return envName ? all.filter((p) => p.environment === envName) : all
  }, [envRows, podsQuery.data])

  const argocdStatusQuery = useQuery({
    queryKey: ['application-argocd-status', activeEnvId ?? 'all', envLatestDeployment?.id],
    queryFn: () => getDeploymentStatus(envLatestDeployment!.id),
    enabled: !!envLatestDeployment?.id && !deploymentsStale,
    refetchInterval: 30000,
  })

  const updateParams = (mutate: (p: URLSearchParams) => void, opts?: { replace?: boolean }) =>
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      mutate(next)
      return next
    }, opts)

  const confirmDiscardDrafts = (action: () => void) => {
    if (!deployDraftDirty && !buildDraftDirty) {
      action()
      return
    }
    const kinds = [deployDraftDirty ? '部署配置' : '', buildDraftDirty ? '构建配置' : '']
      .filter(Boolean)
      .join('与')
    Modal.confirm({
      title: `有未保存的${kinds}修改`,
      content: '离开当前环境将丢弃未保存的修改，确定继续吗？',
      okText: '放弃并离开',
      cancelText: '继续编辑',
      onOk: () => {
        setDeployDraftDirty(false)
        setBuildDraftDirty(false)
        action()
      },
    })
  }

  const onOpenLogs = () =>
    confirmDiscardDrafts(() => {
      updateParams((p) => p.set('tab', isHostEnv ? 'docker' : 'pods'))
      window.requestAnimationFrame(() => {
        const target = document.getElementById('app-instances-section')
        target?.scrollIntoView?.({ behavior: 'smooth', block: 'start' })
      })
    })
  const onOpenArtifacts = () =>
    confirmDiscardDrafts(() => updateParams((p) => p.set('tab', 'artifacts')))
  const onOpenDeployments = () =>
    confirmDiscardDrafts(() => updateParams((p) => p.set('tab', 'deployments')))
  const onOpenDeploymentConfig = () =>
    confirmDiscardDrafts(() => updateParams((p) => p.set('tab', 'deployconf')))
  const onOpenPipeline = () =>
    confirmDiscardDrafts(() => updateParams((p) => p.set('tab', 'pipeline')))

  const onSwitchEnv = (envId: string) => {
    if (envId === activeEnvId) return
    confirmDiscardDrafts(() =>
      updateParams(
        (p) => {
          if (envId === defaultEnvId) p.delete('env')
          else p.set('env', envId)
        },
        { replace: true },
      ),
    )
  }

  const onSwitchTab = (key: string) => {
    if (key === tab) return
    const apply = () =>
      updateParams((p) => {
        if (key === 'overview') p.delete('tab')
        else p.set('tab', key)
      })
    if (deployDraftDirty || buildDraftDirty) confirmDiscardDrafts(apply)
    else apply()
  }

  // 非法/冗余 ?env= 归一化
  useEffect(() => {
    if (!activeEnvId) return
    const expected = activeEnvId === defaultEnvId ? null : activeEnvId
    const current = searchParams.get('env')
    if (expected === null ? current === null : current === expected) return
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (expected === null) next.delete('env')
        else next.set('env', expected)
        return next
      },
      { replace: true },
    )
  }, [activeEnvId, defaultEnvId, searchParams, setSearchParams])

  const syncMutation = useMutation({
    mutationFn: () => syncDeployment(envLatestDeployment!.id),
    onSuccess: () => {
      message.success('已触发 ArgoCD 重新同步')
      void queryClient.invalidateQueries({ queryKey: ['application-runtime-config', id] })
      void queryClient.invalidateQueries({
        queryKey: ['application-detail-deployments', id, activeEnvId ?? 'all'],
      })
    },
    onError: (error) => message.error(extractErrorMessage(error)),
  })
  const syncDisabled =
    deploymentsQuery.isPlaceholderData ||
    !envLatestDeployment ||
    !['pending', 'running', 'approved'].includes(envLatestDeployment.status)
  const onSync = () => {
    if (!envLatestDeployment) return
    syncMutation.mutate()
  }

  const envArgocdUrl = useMemo(() => {
    if (!app || !envBinding || envBinding.environment_id !== activeEnvId) return undefined
    const env = (environmentsQuery.data ?? []).find((e) => e.id === activeEnvId)
    if (!env?.argocd_url) return undefined
    const isTakeover = app.takeover?.environment_id === activeEnvId
    const envName = envTabs.find((e) => e.id === activeEnvId)?.name ?? activeEnvId
    const argoAppName = isTakeover
      ? app.takeover!.argocd_application
      : (envBinding.argocd_application ?? `${app.name}-${envName}`)
    return argoAppName
      ? `${env.argocd_url.replace(/\/+$/, '')}/applications/${argoAppName}`
      : undefined
  }, [app, envBinding, activeEnvId, environmentsQuery.data, envTabs])

  const podsBadge = useMemo(() => computePodsBadge(envRows), [envRows])

  const onEnvironmentBound = (envId: string) => {
    setOnboardTargetEnv(null)
    setExtraEnvIds((prev) => (prev.includes(envId) ? prev : [...prev, envId]))
    updateParams(
      (p) => {
        p.set('env', envId)
      },
      { replace: true },
    )
  }

  const onEnvironmentUnbound = (envId: string) => {
    setExtraEnvIds((prev) => prev.filter((item) => item !== envId))
    updateParams(
      (p) => {
        if (p.get('env') === envId) p.delete('env')
      },
      { replace: true },
    )
    void Promise.all([
      queryClient.invalidateQueries({ queryKey: ['application', id] }),
      queryClient.invalidateQueries({ queryKey: ['application-runtime-config', id] }),
      queryClient.invalidateQueries({ queryKey: ['applications'] }),
    ])
  }

  const onSwitchExistingEnv = (envId: string) => {
    setExtraEnvIds((prev) => (prev.includes(envId) ? prev : [...prev, envId]))
    updateParams(
      (p) => {
        p.set('env', envId)
      },
      { replace: true },
    )
  }

  return {
    features,
    canEdit,
    tab: effectiveTab,
    app,
    appQuery,
    runtimeQuery,
    environmentsQuery,
    valuesQuery,
    valuesUnbound,
    deploymentsQuery,
    podsQuery,
    argocdStatusQuery,
    envTabs,
    availableEnvsToAdd,
    activeEnvId,
    activeEnvName,
    envRows,
    envBinding,
    envPermissionsQuery,
    envDeployments,
    envLatestDeployment,
    deploymentsStale,
    envPods,
    envArgocdUrl,
    podsBadge,
    syncMutation,
    syncDisabled,
    onboardTargetEnv,
    setOnboardTargetEnv,
    setDeployDraftDirty,
    setBuildDraftDirty,
    confirmDiscardDrafts,
    onOpenLogs,
    onOpenArtifacts,
    onOpenDeployments,
    onOpenDeploymentConfig,
    onOpenPipeline,
    onSwitchEnv,
    onSwitchTab,
    onSync,
    onEnvironmentBound,
    onEnvironmentUnbound,
    onSwitchExistingEnv,
    onRefreshIgnoreFields: () => queryClient.invalidateQueries({ queryKey: ['application', id] }),
  }
}
