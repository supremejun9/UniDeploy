import '@testing-library/jest-dom/vitest'
import { afterEach } from 'vitest'
import { cleanup, configure } from '@testing-library/react'

// 全量并发/覆盖率采集时 CPU 争用明显，findBy*/waitFor 默认 1s 容易误判超时；
// 统一放宽异步查询窗口，避免偶发失败掩盖真实回归。
// CI 争用下实测 4s 仍偶发（如 BuildTemplateSettings 保存回填），故留足 8s。
configure({ asyncUtilTimeout: 8000 })

// jsdom 未实现 matchMedia：antd 栅格/响应式组件注册断点监听时必需
Object.defineProperty(window, 'matchMedia', {
  writable: true,
  value: (query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }),
})

// jsdom 未实现 scrollIntoView：antd Select 下拉定位选项时调用
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => {})

// jsdom 未实现 ResizeObserver：React Flow 画布（ZoomPane 尺寸监听）必需
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
Object.defineProperty(window, 'ResizeObserver', {
  writable: true,
  value: ResizeObserverStub,
})

// 禁止测试发起真实网络请求：jsdom 默认页面 URL 是 http://localhost:3000/，
// 若本机恰好跑着真实后端，未 mock 的 API 调用会拿到真实响应（如 401），
// 触发响应拦截器 logout() 污染 authStore，导致权限类断言随机失败。
// 拦掉 open() 让未 mock 调用立即抛错，与「后端未启动」的干净环境行为一致。
// axios 会把同步抛错包装为 rejected promise（网络错误语义，无 response），不会误触 401 逻辑。
XMLHttpRequest.prototype.open = function blockedOpen(
  _method: string,
  _url: string | URL,
  ..._rest: unknown[]
): void {
  throw new Error(`测试环境禁止真实网络请求（请 mock API）：${_method} ${_url}`)
}

afterEach(() => {
  cleanup()
  sessionStorage.clear()
  localStorage.clear()
})
