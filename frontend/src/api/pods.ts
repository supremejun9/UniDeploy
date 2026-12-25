import { apiDelete, apiGet, apiPost } from './client'

import { apiBaseUrl } from './client'
import type { PodEvent } from './deployments'
import type { NetworkTestResult, PodLogResult, PodSummary } from '../types/pod'

export interface PodListParams {
  environment?: string
  status?: string
}

export async function listApplicationPods(
  appId: string,
  params: PodListParams = {},
): Promise<PodSummary[]> {
  const res = await apiGet<PodSummary[]>(
    `/v1/applications/${appId}/pods`,
    { params },
  )
  return res.data
}

export interface PodLogParams {
  container?: string
  environment?: string
  since?: number
  tail?: number
  previous?: boolean
}

/** 单实例安全驱逐重建：删除异常 Pod，由所属 Deployment 自动拉起新实例 */
export async function deleteApplicationPod(
  appId: string,
  namespace: string,
  pod: string,
  environment?: string,
): Promise<void> {
  await apiDelete<void>(
    `/v1/applications/${appId}/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(pod)}`,
    { params: environment ? { environment } : undefined },
  )
}

export async function getPodLogs(
  appId: string,
  namespace: string,
  pod: string,
  params: PodLogParams = {},
): Promise<PodLogResult> {
  const res = await apiGet<PodLogResult>(
    `/v1/applications/${appId}/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(pod)}/logs`,
    { params },
  )
  return res.data
}

/** Pod 事件（时间倒序）：日志弹窗诊断框的 Kubelet 错误详情数据源 */
export async function getPodEvents(
  appId: string,
  namespace: string,
  pod: string,
  environment?: string,
): Promise<PodEvent[]> {
  const res = await apiGet<PodEvent[]>(
    `/v1/applications/${appId}/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(pod)}/events`,
    { params: environment ? { environment } : undefined },
  )
  return res.data
}

export interface NetworkTestPayload {
  host: string
  port: number
  container?: string
  environment?: string
}

export async function runNetworkTest(
  namespace: string,
  pod: string,
  payload: NetworkTestPayload,
): Promise<NetworkTestResult> {
  const res = await apiPost<NetworkTestResult>(
    `/v1/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(pod)}/network-test`,
    payload,
  )
  return res.data
}

/** 应用维度 Pod 网络连通性测试（非 prod 放行应用成员，prod 需全局开关与 pods:exec） */
export async function runApplicationNetworkTest(
  appId: string,
  namespace: string,
  pod: string,
  payload: NetworkTestPayload,
): Promise<NetworkTestResult> {
  const res = await apiPost<NetworkTestResult>(
    `/v1/applications/${appId}/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(pod)}/network-test`,
    payload,
  )
  return res.data
}

/** 获取一次性 WebSocket 连接票据（60 秒有效，消费即作废） */
export async function fetchWsTicket(): Promise<string> {
  const res = await apiGet<{ ticket: string }>(
    '/v1/ws-ticket',
  )
  return res.data.ticket
}

/**
 * 构建 exec 终端 WebSocket 地址（应用维度：namespace 锁定为应用名）。
 * 凭证为一次性短票据：避免把长期 JWT 放进 URL（会泄漏到访问日志/浏览器历史）
 */
export function buildExecWebSocketUrl(
  appId: string,
  namespace: string,
  pod: string,
  params: { container?: string; environment?: string; ticket: string },
): string {
  const qs = new URLSearchParams()
  if (params.container) qs.set('container', params.container)
  if (params.environment) qs.set('environment', params.environment)
  qs.set('ticket', params.ticket)
  const base = apiBaseUrl.startsWith('http')
    ? apiBaseUrl.replace(/^http/, 'ws')
    : `${window.location.protocol === 'https:' ? 'wss' : 'ws'}://${window.location.host}${apiBaseUrl}`
  return `${base}/v1/applications/${appId}/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(
    pod,
  )}/exec?${qs.toString()}`
}
