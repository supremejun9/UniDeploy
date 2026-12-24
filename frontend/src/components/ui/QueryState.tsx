import type { ReactNode } from 'react'
import { ExclamationCircleOutlined, ReloadOutlined } from '@ant-design/icons'
import { Button, Skeleton } from 'antd'
import { extractErrorMessage } from '../../api/client'
import EmptyState from '../EmptyState'
import type { EmptyStateKind } from '../EmptyState'
import { ui } from '../../theme/tokens'

export interface QueryStateProps {
  loading?: boolean
  isError?: boolean
  error?: unknown
  errorTitle?: string
  errorDescription?: string
  onRetry?: () => void
  retrying?: boolean
  isEmpty?: boolean
  emptyDescription?: string
  emptyKind?: EmptyStateKind
  emptyAction?: {
    label: string
    onClick: () => void
  }
  skeletonRows?: number
  compact?: boolean
  children?: ReactNode
}

/**
 * 统一的数据查询状态态容器（Loading 骨架屏 / Error 重试面板 / Empty 空态 / 正常内容）。
 */
export default function QueryState({
  loading = false,
  isError = false,
  error,
  errorTitle = '数据加载失败',
  errorDescription,
  onRetry,
  retrying = false,
  isEmpty = false,
  emptyDescription = '暂无数据',
  emptyKind = 'default',
  emptyAction,
  skeletonRows = 4,
  compact = false,
  children,
}: QueryStateProps) {
  if (loading) {
    return (
      <div
        className="ud-query-state is-loading"
        data-testid="query-state-loading"
        style={{ padding: compact ? '8px 0' : '16px 0' }}
      >
        <Skeleton active paragraph={{ rows: skeletonRows }} />
      </div>
    )
  }

  if (isError) {
    const extracted = error ? extractErrorMessage(error) : '请检查网络连接或稍后重试'
    const resolvedDesc =
      errorDescription ??
      (extracted === '请求失败，请稍后重试' && error instanceof Error && error.message
        ? error.message
        : extracted)
    return (
      <div
        role="alert"
        className="ud-query-state is-error"
        data-testid="query-state-error"
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 14,
          flexWrap: 'wrap',
          padding: compact ? '12px 14px' : '16px 18px',
          borderRadius: 12,
          background: 'color-mix(in srgb, var(--ud-error) 6%, var(--ud-surface))',
          border: '1px solid color-mix(in srgb, var(--ud-error) 22%, var(--ud-border))',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'flex-start', gap: 10, minWidth: 0, flex: 1 }}>
          <ExclamationCircleOutlined
            style={{ color: ui.dangerText, fontSize: 16, marginTop: 2, flexShrink: 0 }}
          />
          <div style={{ minWidth: 0 }}>
            <div style={{ fontSize: 13, fontWeight: 600, color: ui.textPrimary }}>
              {errorTitle}
            </div>
            <div
              style={{
                fontSize: 12,
                color: ui.textSecondary,
                marginTop: 2,
                lineHeight: 1.5,
                wordBreak: 'break-word',
              }}
            >
              {resolvedDesc}
            </div>
          </div>
        </div>
        {onRetry && (
          <Button
            size="small"
            icon={<ReloadOutlined />}
            loading={retrying}
            onClick={onRetry}
          >
            重试
          </Button>
        )}
      </div>
    )
  }

  if (isEmpty) {
    return (
      <EmptyState description={emptyDescription} kind={emptyKind} action={emptyAction} />
    )
  }

  return <>{children}</>
}
