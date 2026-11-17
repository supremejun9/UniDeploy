import '@testing-library/jest-dom/vitest'
import { afterEach } from 'vitest'
import { cleanup } from '@testing-library/react'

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

afterEach(() => {
  cleanup()
  sessionStorage.clear()
  localStorage.clear()
})
