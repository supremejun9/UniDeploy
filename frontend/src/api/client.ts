import axios, { AxiosError } from 'axios'
import { useAuthStore } from '../stores/authStore'
import type { ApiErrorEnvelope } from '../types/api'

export const apiBaseUrl = import.meta.env.VITE_API_BASE_URL || '/api'

export const client = axios.create({
  baseURL: apiBaseUrl,
  timeout: 15000,
  // 会话凭证在 HttpOnly Cookie 中：跨域部署时也随请求携带（同源部署无影响）
  withCredentials: true,
})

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
  }
  return '请求失败，请稍后重试'
}

client.interceptors.response.use(
  (response) => response.data,
  (error) => {
    if (axios.isAxiosError(error) && error.response?.status === 401) {
      useAuthStore.getState().logout()
      if (!window.location.pathname.startsWith('/login')) {
        // 携带当前地址，重新登录后回到原页面（避免硬跳转丢失上下文）
        const redirect = encodeURIComponent(
          window.location.pathname + window.location.search,
        )
        window.location.assign(`/login?redirect=${redirect}&expired=1`)
      }
    }
    return Promise.reject(error)
  },
)
