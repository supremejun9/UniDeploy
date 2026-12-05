import { Component } from 'react'
import type { ErrorInfo, ReactNode } from 'react'
import { Button, Result, Space } from 'antd'

interface Props {
  children: ReactNode
  /** 传入时重置仅清错误态并回调（局部边界由父组件重挂载子树），不再整页跳转 */
  onReset?: () => void
  /** 兜底按钮文案；默认整页跳转语义为「返回仪表盘」，局部边界传「重试」类文案 */
  resetLabel?: string
}

interface State {
  error: Error | null
}

/**
 * 全局错误边界：渲染期异常不再白屏打崩整个页面，
 * 用户可一键重置恢复（路由回仪表盘）。
 */
export default class ErrorBoundary extends Component<Props, State> {
  state: State = { error: null }

  static getDerivedStateFromError(error: Error): State {
    return { error }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('页面渲染异常:', error, info.componentStack)
  }

  private reset = () => {
    this.setState({ error: null })
    if (this.props.onReset) {
      this.props.onReset()
      return
    }
    window.location.hash = ''
    window.location.href = '/dashboard'
  }

  render() {
    if (this.state.error) {
      return (
        <Result
          status="error"
          title="页面出现异常"
          subTitle={this.state.error.message || '渲染过程中发生未知错误'}
          extra={
            <Space>
              <Button type="primary" onClick={this.reset}>
                {this.props.resetLabel ?? '返回仪表盘'}
              </Button>
              {/* 重置仍无法恢复时（如依赖状态损坏），刷新页面是最后的逃生入口 */}
              <Button onClick={() => window.location.reload()}>刷新页面</Button>
            </Space>
          }
        />
      )
    }
    return this.props.children
  }
}
