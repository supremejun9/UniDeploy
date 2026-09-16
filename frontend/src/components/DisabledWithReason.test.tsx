import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import DisabledWithReason from './DisabledWithReason'

describe('DisabledWithReason', () => {
  it('悬浮禁用按钮展示无权限原因', async () => {
    const user = userEvent.setup()
    render(
      <DisabledWithReason reason="当前账号无回滚权限（deployments:rollback）">
        <button disabled>回滚到此版本</button>
      </DisabledWithReason>,
    )
    // disabled 按钮不触发鼠标事件，hover 落在承接容器 span 上
    await user.hover(screen.getByText('回滚到此版本').parentElement as HTMLElement)
    expect(await screen.findByText(/当前账号无回滚权限/)).toBeInTheDocument()
  })

  it('未悬浮时不渲染提示', () => {
    render(
      <DisabledWithReason reason="无权限">
        <button disabled>删除</button>
      </DisabledWithReason>,
    )
    expect(screen.queryByText('无权限')).not.toBeInTheDocument()
  })
})
