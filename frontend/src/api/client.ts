import axios, { AxiosError } from 'axios'
import type { AxiosRequestConfig } from 'axios'
import { useAuthStore } from '../stores/authStore'
import type { ApiEnvelope, ApiErrorEnvelope } from '../types/api'

export const apiBaseUrl = import.meta.env.VITE_API_BASE_URL || '/api'

export const client = axios.create({
  baseURL: apiBaseUrl,
  timeout: 15000,
  // 会话凭证在 HttpOnly Cookie 中：跨域部署时也随请求携带（同源部署无影响）
  withCredentials: true,
})

const unauthorizedListeners = new Set<() => void>()

export function registerOnUnauthorized(listener: () => void): () => void {
  unauthorizedListeners.add(listener)
  return () => {
    unauthorizedListeners.delete(listener)
  }
}

export function extractErrorMessage(error: unknown): string {
  if (axios.isAxiosError(error)) {
    const axiosError = error as AxiosError<ApiErrorEnvelope>
    if (axiosError.response?.data?.message) {
      return axiosError.response.data.message
    }
    if (axiosError.code === 'ECONNABORTED') {
      return '请求超时，请稍后重试'
    }
    if (!axiosError.response) {
      return '网络错误，请检查服务是否可用'
    }
    return '请求失败，请稍后重试'
  }
  if (error instanceof Error && error.message) {
    return error.message
  }
  return '请求失败，请稍后重试'
}

client.interceptors.response.use(
  (response) => {
    const body = response.data
    if (
      response.config.responseType !== 'blob' &&
      body &&
      typeof body === 'object' &&
      'code' in body &&
      typeof (body as { code?: unknown }).code === 'number' &&
      (body as { code: number }).code !== 0
    ) {
      const msg =
        typeof (body as { message?: unknown }).message === 'string' && (body as { message: string }).message
          ? (body as { message: string }).message
          : '请求返回业务错误码'
      return Promise.reject(new Error(msg))
    }
    return body
  },
  (error) => {
    if (axios.isAxiosError(error) && error.response?.status === 401) {
      useAuthStore.getState().logout()
      unauthorizedListeners.forEach((fn) => fn())
      const pathname = window.location.pathname
      if (!pathname.startsWith('/login') && !pathname.startsWith('/oauth2/callback')) {
        // 携带当前地址，重新登录后回到原页面（避免硬跳转丢失上下文）
        const redirect = encodeURIComponent(
          pathname + window.location.search,
        )
        window.location.assign(`/login?redirect=${redirect}&expired=1`)
      }
    }
    return Promise.reject(error)
  },
)

// 统一请求封装：响应拦截器已剥掉 AxiosResponse 只留 ApiEnvelope，
// 因此这里声明为直接返回 ApiEnvelope<T>，调用方不再需要
// client.get<ApiEnvelope<T>, ApiEnvelope<T>> 双泛型写法（第二泛型仅用于抑制拦截器类型错位）。
// blob / 流式下载等非信封响应仍直接使用 client 实例。
export function apiGet<T>(url: string, config?: AxiosRequestConfig): Promise<ApiEnvelope<T>> {
  return client.get(url, config) as Promise<ApiEnvelope<T>>
}

export function apiPost<T>(
  url: string,
  body?: unknown,
  config?: AxiosRequestConfig,
): Promise<ApiEnvelope<T>> {
  return client.post(url, body, config) as Promise<ApiEnvelope<T>>
}

export function apiPut<T>(
  url: string,
  body?: unknown,
  config?: AxiosRequestConfig,
): Promise<ApiEnvelope<T>> {
  return client.put(url, body, config) as Promise<ApiEnvelope<T>>
}

export function apiPatch<T>(
  url: string,
  body?: unknown,
  config?: AxiosRequestConfig,
): Promise<ApiEnvelope<T>> {
  return client.patch(url, body, config) as Promise<ApiEnvelope<T>>
}

export function apiDelete<T>(url: string, config?: AxiosRequestConfig): Promise<ApiEnvelope<T>> {
  return client.delete(url, config) as Promise<ApiEnvelope<T>>
}

/** blob / 流式下载：响应不是 ApiEnvelope 信封，单独封装（仍走统一拦截器与 401 处理） */
export function apiGetBlob(url: string, config?: AxiosRequestConfig): Promise<Blob> {
  return client.get(url, { responseType: 'blob', ...config }) as Promise<Blob>
}
