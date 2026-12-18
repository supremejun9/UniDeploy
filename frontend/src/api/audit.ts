import { apiGet, apiGetBlob } from './client'


export interface AuditLogItem {
  id: string
  actor_id?: string | null
  actor_username: string
  actor_role: string
  action: string
  resource_type: string
  resource_id: string
  detail?: Record<string, unknown> | null
  ip: string
  request_id: string
  status_code?: number | null
  created_at: string
}

export interface AuditLogListResult {
  items: AuditLogItem[]
  total: number
  page: number
  page_size: number
}

export interface AuditLogQuery {
  actor?: string
  action?: string
  resource_type?: string
  start_time?: string
  end_time?: string
  page?: number
  page_size?: number
}

export async function listAuditLogs(params: AuditLogQuery): Promise<AuditLogListResult> {
  const res = await apiGet<AuditLogListResult>(
    '/v1/audit-logs',
    { params },
  )
  return res.data
}

/** 通过已鉴权会话流式导出全量审计日志 CSV 并触发浏览器下载 */
export async function exportAuditLogsCsv(): Promise<void> {
  const blob = await apiGetBlob('/v1/audit-logs/export')
  const filename = `audit-logs-${Date.now()}.csv`
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}
