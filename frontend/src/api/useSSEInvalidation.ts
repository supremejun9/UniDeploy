import { useEffect } from 'react'
import { useQueryClient, type QueryClient } from '@tanstack/react-query'
import { subscribeEvents, type SSEEvent } from './sse'

let dashboardDebounceTimer: ReturnType<typeof setTimeout> | null = null
/** dashboard 聚合失效 10s 去抖：部署生命周期连发多条事件时合并为一次重拉 */
function invalidateDashboardDebounced(queryClient: QueryClient): void {
  if (dashboardDebounceTimer) return // 窗口内已有待执行失效，合并
  dashboardDebounceTimer = setTimeout(() => {
    dashboardDebounceTimer = null
    for (const key of ['dashboard-overview', 'dashboard-activity', 'dashboard-trends', 'dashboard-dora']) {
      void queryClient.invalidateQueries({ queryKey: [key] })
    }
  }, 10_000)
}

/**
 * SSE → react-query 失效桥（R31）：订阅全局事件流，按事件主题失效
 * 对应查询，页面数据即时刷新；各页 refetchInterval 降为 60s 兜底轮询
 * （断线、多副本丢推送时的补偿路径）。
 *
 * 在应用根部挂载一次即可（App.tsx）。
 * dashboard 聚合类 key 走 10s 去抖（部署生命周期连发多条事件时合并为一次重拉）。
 */
export function useSSEInvalidation(): void {
  const queryClient = useQueryClient()
  useEffect(
    () =>
      subscribeEvents((evt: SSEEvent) => {
        if (evt.topic.startsWith('deployment.')) {
          // 部署状态/审批/历史/详情类查询；带记录 ID 的精确失效 + 列表粗失效
          if (evt.topic !== 'deployment.created') {
            queryClient.invalidateQueries({ queryKey: ['deployment-status', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['deployment-approval', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['approval-detail', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['approval-steps', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['deployment-resources', evt.id] })
          queryClient.invalidateQueries({ queryKey: ['deployment-events', evt.id] })
          queryClient.invalidateQueries({ queryKey: ['deployment-pod-log', evt.id] })
          queryClient.invalidateQueries({ queryKey: ['application-pods'] })
          }
          queryClient.invalidateQueries({ queryKey: ['pending-approvals'] })
          queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] })
          queryClient.invalidateQueries({ queryKey: ['deployments'] })
          queryClient.invalidateQueries({ queryKey: ['application-detail-deployments'] })
          invalidateDashboardDebounced(queryClient)
        } else if (evt.topic.startsWith('pipeline.')) {
          queryClient.invalidateQueries({ queryKey: ['pipeline-runs'] })
          queryClient.invalidateQueries({ queryKey: ['pipeline-runs-all'] })
          queryClient.invalidateQueries({ queryKey: ['pipeline'] })
        }
      }),
    [queryClient],
  )
}
