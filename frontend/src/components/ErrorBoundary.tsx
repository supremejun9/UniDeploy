import { Component } from 'react'
import type { ErrorInfo, ReactNode } from 'react'
import { Button, Result } from 'antd'

interface Props {
  children: ReactNode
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
            <Button type="primary" onClick={this.reset}>
              返回仪表盘
            </Button>
          }
        />
      )
    }
    return this.props.children
  }
}
