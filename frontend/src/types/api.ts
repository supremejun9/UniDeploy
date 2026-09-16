export interface ApiEnvelope<T> {
  code: number
  message: string
  data: T
  timestamp: string
}

export interface ApiErrorEnvelope {
  code: number
  message: string
  timestamp: string
}

export interface Paged<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}
