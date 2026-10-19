export interface ApiEnvelope<T> {
  code: number
  message: string
  data: T
  timestamp: string
}

export interface ApiErrorEnvelope {
  code: number
  message: string
  /** 部分错误响应附带安全的数据负载（如触发失败的 run_id 与失败诊断） */
  data?: unknown
  /** 结构化错误详情（如 40901 工作负载差异确认信息） */
  detail?: unknown
  timestamp: string
}

export interface Paged<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}
