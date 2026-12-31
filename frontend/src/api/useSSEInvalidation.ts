import { useEffect } from 'react'
import { useQueryClient, type QueryClient } from '@tanstack/react-query'
import { subscribeEvents, type SSEEvent } from './sse'
import { queryKeys } from './queryKeys'
import type { Paged } from '../types/api'
import type { DeploymentRecord, DeploymentStatusResult } from '../types/deployment'

/** SSE 失效去抖（窗口内多事件合并一次 refetch）：同窗后续调用直接合并，窗口结算自动复位 timer */
function debounceInvalidate(
  keys: readonly string[],
  ms: number,
): (queryClient: QueryClient) => void {
  let timer: ReturnType<typeof setTimeout> | null = null
  return (queryClient) => {
    if (timer) return // 窗口内已有待执行失效，合并
    timer = setTimeout(() => {
      timer = null
      for (const key of keys) {
        void queryClient.invalidateQueries({ queryKey: [key] })
      }
    }, ms)
  }
}

/** dashboard 聚合失效 10s 去抖：部署生命周期连发多条事件时合并为一次重拉。
 *  key 须与各卡片的实际 queryKey 对齐（dashboard-trends-14d 等，错一字节即失效不了） */
const invalidateDashboardDebounced = debounceInvalidate(
  [
    'dashboard-overview',
    'dashboard-activity',
    'dashboard-trends-14d',
    'dashboard-dora',
    'dashboard-health',
    'dashboard-environments',
    'dashboard-failure-reasons',
    'dashboard-heatmap-14d',
    'dashboard-drift',
    'applications',
    'workspace-my-apps',
    'workspace-running-deploys',
  ],
  10_000,
)
/** pipeline 列表聚合失效 10s 去抖：运行期节点状态/日志事件连发时合并为一次重拉 */
const invalidatePipelineDebounced = debounceInvalidate(
  ['pipeline-runs', 'pipeline-runs-all', 'pipeline'],
  10_000,
)

/** deployment 事件 payload 中可安全 merge 进 DeploymentRecord 行的字段
 *  （字段名与 types/deployment.ts 的 snake_case 对齐；environment_name 不是
 *  record 顶层字段、duration/finished_at 等终态字段不在 payload 内，均不参与 patch） */
const DEPLOYMENT_PATCH_FIELDS = ['status', 'image_tag', 'operator', 'namespace', 'rollback_from'] as const

/**
 * 批次 4.14 行内 patch：用事件 payload 直接改写 react-query 缓存中的部署行，
 * 省一次列表重拉 RTT。与失效通道并存——patch 覆盖 payload 携带的有限字段，
 * 其余字段由既有失效重拉保最终一致（双通道语义）。
 */
function patchDeploymentCaches(queryClient: QueryClient, evt: SSEEvent): void {
  const id = evt.deployment_id ?? evt.id
  if (!id) return
  const patch: Partial<DeploymentRecord> = {}
  for (const key of DEPLOYMENT_PATCH_FIELDS) {
    const value = evt[key]
    if (value != null) {
      // payload 为服务端原样字符串，status 合法值域即 DeploymentStatus
      ;(patch as Record<string, string>)[key] = value
    }
  }
  if (Object.keys(patch).length === 0) return
  // 列表缓存（['deployments', filters] → Paged<DeploymentRecord>）：遍历该前缀
  // 全部 query，items 中匹配行 merge patch，不匹配行保持原引用（不触发重渲染）
  for (const query of queryClient.getQueryCache().findAll({ queryKey: ['deployments'] })) {
    queryClient.setQueryData<Paged<DeploymentRecord>>(query.queryKey, (old) => {
      if (!old?.items?.some((r) => r.id === id)) return old
      return { ...old, items: old.items.map((r) => (r.id === id ? { ...r, ...patch } : r)) }
    })
  }
  // 单条详情（['deployment-status', id] → DeploymentStatusResult）：record 同步
  queryClient.setQueryData<DeploymentStatusResult>(['deployment-status', id], (old) =>
    old?.record ? { ...old, record: { ...old.record, ...patch } } : old,
  )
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
          // 批次 4.14：先行内 patch（零 RTT 即时性），失效机制保留兜底
          patchDeploymentCaches(queryClient, evt)
          // 部署状态/审批/历史/详情类查询；带记录 ID 的精确失效 + 列表粗失效
          if (evt.topic !== 'deployment.created') {
            queryClient.invalidateQueries({ queryKey: ['deployment-status', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['deployment-approval', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['approval-detail', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['approval-steps', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['deployment-resources', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['deployment-events', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['deployment-diagnosis-pod-log', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['deployment-failed-pod-log', evt.id] })
            queryClient.invalidateQueries({ queryKey: ['application-pods'] })
            queryClient.invalidateQueries({ queryKey: ['application-detail-pods'] })
            queryClient.invalidateQueries({ queryKey: ['application-runtime-config'] })
            queryClient.invalidateQueries({ queryKey: ['application-argocd-status'] })
          }
          // 待审批：角标（pending-approvals-count）与待审批中心列表（['approvals', tab]）
          // 及仪表盘待审批卡（pending-approvals-list）三处消费者，key 各自对齐
          queryClient.invalidateQueries({ queryKey: ['approvals'] })
          queryClient.invalidateQueries({ queryKey: ['pending-approvals-list'] })
          queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] })
          queryClient.invalidateQueries({ queryKey: ['deployments'] })
          queryClient.invalidateQueries({ queryKey: ['application-detail-deployments'] })
          invalidateDashboardDebounced(queryClient)
        } else if (evt.topic.startsWith('pipeline.')) {
          // 节点日志每行一条且无前端消费者（实时日志走 WebSocket），SSE 失效
          // 纯属请求风暴开销，跳过（历史回看走 log_snapshot 接口）
          if (evt.topic === 'pipeline.node_log') return
          if (evt.run_id) {
            // run 级查询即时失效（runId 不同不合并）：DAG 运行页终态不再冻结；
            // 节点列表同失效——全部终态后 10s 轮询兜底会停止，断网窗口丢的事件
            // 若不失效画布将与库内终态长期不一致（P1-2）。
            // pipeline-run-detail/pipeline-stages/build-detail-logs 为构建详情页与阶段视图的
            // 同 run 消费者，一并失效保持三处形态同源
            void queryClient.invalidateQueries({ queryKey: ['pipeline-run', evt.run_id] })
            void queryClient.invalidateQueries({ queryKey: ['pipeline-run-nodes', evt.run_id] })
            void queryClient.invalidateQueries({ queryKey: ['pipeline-run-detail', evt.run_id] })
            void queryClient.invalidateQueries({ queryKey: ['pipeline-stages', evt.run_id] })
            void queryClient.invalidateQueries({ queryKey: ['build-detail-logs', evt.run_id] })
            void queryClient.invalidateQueries({ queryKey: ['pipeline-node-approval', evt.run_id] })
          }
          // S4 审批中心统一：DAG 审批节点进入/结束时同步刷新流水线审批列表与侧栏合并角标
          void queryClient.invalidateQueries({ queryKey: ['pipeline-approvals'] })
          void queryClient.invalidateQueries({ queryKey: ['pending-pipeline-approvals-list'] })
          void queryClient.invalidateQueries({ queryKey: ['pending-approvals-count'] })
          // 列表类粗失效走 10s 去抖（比照 dashboard 分支），合并运行期连发事件
          invalidatePipelineDebounced(queryClient)
        } else if (evt.topic.startsWith('release_train.')) {
          const trainId = evt.train_id ?? evt.id
          if (trainId) {
            void queryClient.invalidateQueries({ queryKey: queryKeys.releaseTrains.detail(trainId) })
          }
          void queryClient.invalidateQueries({ queryKey: queryKeys.releaseTrains.all })
        }
      }),
    [queryClient],
  )
}
