import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import Reveal from './Reveal'

describe('Reveal', () => {
  it('observer 缺失时兜底立即可见并挂 in 类', async () => {
    const origIO = globalThis.IntersectionObserver
    // @ts-expect-error 模拟 jsdom 缺失
    delete globalThis.IntersectionObserver
    try {
      render(
        <Reveal delay={120}>
          <span data-testid="box">内容</span>
        </Reveal>,
      )
      const wrapper = screen.getByTestId('box').parentElement!
      expect(wrapper).toHaveClass('ud-reveal')
      expect(wrapper).toHaveClass('ud-reveal-in')
      expect(wrapper.style.getPropertyValue('--ud-reveal-delay')).toBe('120ms')
    } finally {
      globalThis.IntersectionObserver = origIO
    }
  })
})
