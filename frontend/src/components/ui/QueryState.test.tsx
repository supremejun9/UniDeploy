import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import QueryState from './QueryState'

describe('QueryState', () => {
  it('renders skeleton while loading', () => {
    render(
      <QueryState loading>
        <div>loaded content</div>
      </QueryState>,
    )
    expect(screen.getByTestId('query-state-loading')).toBeInTheDocument()
    expect(screen.queryByText('loaded content')).not.toBeInTheDocument()
  })

  it('renders error alert and invokes onRetry', () => {
    const onRetry = vi.fn()
    const axiosLikeError = {
      isAxiosError: true,
      response: { data: { message: '网关超时' } },
    }
    render(
      <QueryState isError error={axiosLikeError} onRetry={onRetry}>
        <div>loaded content</div>
      </QueryState>,
    )
    expect(screen.getByRole('alert')).toHaveTextContent('数据加载失败')
    expect(screen.getByRole('alert')).toHaveTextContent('网关超时')
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }))
    expect(onRetry).toHaveBeenCalledTimes(1)
  })

  it('renders EmptyState when empty and children when ready', () => {
    const { rerender } = render(
      <QueryState isEmpty emptyDescription="暂无环境记录">
        <div>loaded content</div>
      </QueryState>,
    )
    expect(screen.getByText('暂无环境记录')).toBeInTheDocument()

    rerender(
      <QueryState isEmpty={false}>
        <div>loaded content</div>
      </QueryState>,
    )
    expect(screen.getByText('loaded content')).toBeInTheDocument()
  })
})
