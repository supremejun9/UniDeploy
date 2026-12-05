import type { ReactNode } from 'react'
import { Component, Suspense } from 'react'
import { Button, Result } from 'antd'

// 懒加载 chunk 加载失败的典型特征：前端发新版后旧标签页仍持有旧模块图，
// 首次切换路由时请求已被新镜像删除的旧 chunk → 404 → import() promise reject。
// 只匹配各浏览器 chunk 加载失败的专属措辞，不含裸 "Failed to fetch"
// （那是通用网络错误消息，会误伤后端不可达/网络抖动场景）
const CHUNK_LOAD_ERROR = /dynamically imported|loading chunk|importing a module script/i

// 自动 reload 防循环：1 分钟内至多自动刷新一次，超限改由用户手动刷新
const RELOAD_COOLDOWN_MS = 60_000
const RELOAD_AT_KEY = 'ud_lazy_reload_at'

interface BoundaryState {
  failed: boolean
  chunkError: boolean
}

// 懒加载错误边界：chunk 404 提示版本已更新并自动整页刷新；
// 其他渲染错误展示可手动刷新的错误页，不无限 reload
class LazyLoadBoundary extends Component<{ children: ReactNode }, BoundaryState> {
  state: BoundaryState = { failed: false, chunkError: false }

  static getDerivedStateFromError(error: unknown): BoundaryState {
    const message = String((error as Error)?.message ?? error)
    const chunkError = CHUNK_LOAD_ERROR.test(message)
    return { failed: true, chunkError }
  }

  componentDidCatch(error: unknown) {
    const message = String((error as Error)?.message ?? error)
    if (!CHUNK_LOAD_ERROR.test(message)) {
      return
    }
    try {
      const lastAt = Number(sessionStorage.getItem(RELOAD_AT_KEY) ?? 0)
      const now = Date.now()
      if (now - lastAt < RELOAD_COOLDOWN_MS) {
        return
      }
      sessionStorage.setItem(RELOAD_AT_KEY, String(now))
    } catch {
      // sessionStorage 不可用（隐私模式等）：跳过防循环检查，仍执行自动刷新
    }
    window.setTimeout(() => window.location.reload(), 3000)
  }

  render() {
    if (!this.state.failed) {
      return this.props.children
    }
    return this.state.chunkError ? (
      <Result
        status="warning"
        title="页面版本已更新"
        subTitle="检测到页面资源已发布新版本，即将自动刷新；若长时间未刷新请点击下方按钮"
        extra={
          <Button type="primary" onClick={() => window.location.reload()}>
            立即刷新
          </Button>
        }
      />
    ) : (
      <Result
        status="error"
        title="页面渲染出错"
        subTitle="刷新页面通常可以恢复；若反复出现请联系管理员"
        extra={
          <Button type="primary" onClick={() => window.location.reload()}>
            刷新页面
          </Button>
        }
      />
    )
  }
}

// 懒加载页面的切页占位：顶部进度条 + 居中加载态，避免白屏与高度跳动
export default function LazyPage({ children }: { children: ReactNode }) {
  return (
    <LazyLoadBoundary>
      <Suspense
        fallback={
          <div className="ud-page-loading" role="status" aria-live="polite">
            <span className="ud-page-loading-bar" aria-hidden="true" />
            <span className="ud-page-loading-text">加载中…</span>
          </div>
        }
      >
        {children}
      </Suspense>
    </LazyLoadBoundary>
  )
}
