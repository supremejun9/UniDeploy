# 前端视觉升级 P0+P1（设计基座 + 登录页/404）实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 落地「浅色玻璃」设计体系基座（token/主题/动效/壳组件/布局壳）并重设计登录页与 404 页，形成第一个可验收里程碑。

**Architecture:** antd 5 ConfigProvider token 深度定制 + `src/theme/` 集中管理（唯一取色处）+ `src/components/ui/` 壳组件。业务逻辑/API/路由零改动。动效走 CSS keyframes + 自研 hooks，不新增运行时依赖。

**Tech Stack:** React 18 + antd 5.21 + Vite 5 + vitest(jsdom) + @testing-library/react 16。

**Spec:** `docs/superpowers/specs/2026-09-30-frontend-redesign-design.md`（色彩/玻璃/动效全部取值以 spec 为准）。

**约定：**
- 工作目录：`frontend/`
- 每个任务的门禁命令：`npm run lint && npm test -- --run`（除注明仅跑单文件的快速验证步骤）
- 提交信息用中文，格式 `feat(theme|ui|login|layout): 描述`

---

### Task 1: theme/tokens.ts 设计 token 常量

**Files:**
- Create: `src/theme/tokens.ts`
- Test: `src/theme/tokens.test.ts`

- [ ] **Step 1: 写失败测试**

```ts
// src/theme/tokens.test.ts
import { describe, expect, it } from 'vitest'
import { colors, durations, easing, fontMono, glass, gradients, radius, shadows } from './tokens'

const HEX = /^#[0-9A-Fa-f]{6}$/

describe('tokens', () => {
  it('色板全部为合法 6 位 hex', () => {
    for (const v of Object.values(colors)) {
      expect(v).toMatch(HEX)
    }
  })

  it('关键取值与 spec 一致', () => {
    expect(colors.primary).toBe('#6366F1')
    expect(colors.primarySecondary).toBe('#8B5CF6')
    expect(colors.accent).toBe('#22D3EE')
    expect(colors.success).toBe('#10B981')
    expect(colors.warning).toBe('#F59E0B')
    expect(colors.error).toBe('#EF4444')
    expect(colors.neutral).toBe('#64748B')
  })

  it('品牌渐变包含主色与辅色', () => {
    expect(gradients.brand).toContain(colors.primary)
    expect(gradients.brand).toContain(colors.primarySecondary)
  })

  it('动效时长与曲线', () => {
    expect(durations).toEqual({ fast: 150, base: 250, slow: 400 })
    expect(easing).toBe('cubic-bezier(0.22, 1, 0.36, 1)')
  })

  it('玻璃卡片规范', () => {
    expect(glass.background).toBe('rgba(255, 255, 255, 0.65)')
    expect(glass.blur).toBe(12)
    expect(radius.card).toBe(14)
  })

  it('等宽字体栈', () => {
    expect(fontMono).toContain('JetBrains Mono')
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/theme/tokens.test.ts`
Expected: FAIL（模块不存在）

- [ ] **Step 3: 实现 tokens.ts**

```ts
// src/theme/tokens.ts
// UniDeploy 浅色玻璃设计体系——唯一取色处。任何页面/组件不得硬编码主题色。

export const colors = {
  // 品牌主色：indigo → violet 渐变；accent 仅作渐变第二色与链接 hover
  primary: '#6366F1',
  primarySecondary: '#8B5CF6',
  accent: '#22D3EE',
  // 文字
  textPrimary: '#0F172A',
  textSecondary: '#475569',
  textTertiary: '#94A3B8',
  // 状态语义色
  success: '#10B981',
  running: '#6366F1',
  warning: '#F59E0B',
  error: '#EF4444',
  neutral: '#64748B',
} as const

export const gradients = {
  brand: `linear-gradient(135deg, ${colors.primary} 0%, ${colors.primarySecondary} 100%)`,
  brandWide: `linear-gradient(90deg, ${colors.primary} 0%, ${colors.accent} 100%)`,
  // 全站背景皮肤：三段对角渐变（光斑由 motion.css 的伪元素叠加）
  page: 'linear-gradient(135deg, #EEF2FF 0%, #E0F2FE 55%, #F5F3FF 100%)',
}

export const shadows = {
  card: '0 8px 32px rgba(79, 70, 229, 0.08)',
  cardHover: '0 12px 40px rgba(79, 70, 229, 0.14)',
}

export const radius = {
  card: 14,
  control: 10,
} as const

export const durations = { fast: 150, base: 250, slow: 400 } as const
export const easing = 'cubic-bezier(0.22, 1, 0.36, 1)'

export const fontSans = "-apple-system, 'PingFang SC', 'Inter', sans-serif"
export const fontMono = "'JetBrains Mono', 'SF Mono', Consolas, monospace"

export const glass = {
  background: 'rgba(255, 255, 255, 0.65)',
  border: '1px solid rgba(255, 255, 255, 0.85)',
  blur: 12,
} as const
```

- [ ] **Step 4: 跑测试确认通过**

Run: `npm test -- --run src/theme/tokens.test.ts`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add src/theme/tokens.ts src/theme/tokens.test.ts
git commit -m "feat(theme): 浅色玻璃设计 token 常量（色板/渐变/阴影/动效/字体）"
```

---

### Task 2: theme/AntdTheme.tsx 主题封装并接入应用

**Files:**
- Create: `src/theme/AntdTheme.tsx`
- Modify: `src/main.tsx`
- Test: `src/theme/AntdTheme.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
// src/theme/AntdTheme.test.tsx
import { render, screen } from '@testing-library/react'
import { Button, Pagination, theme } from 'antd'
import { describe, expect, it } from 'vitest'
import AntdTheme from './AntdTheme'

function Probe() {
  const { token } = theme.useToken()
  return (
    <div>
      <span data-testid="primary">{token.colorPrimary}</span>
      <span data-testid="radius">{token.borderRadius}</span>
      <Button type="primary">主按钮</Button>
    </div>
  )
}

describe('AntdTheme', () => {
  it('antd token 使用浅色玻璃主色与圆角', () => {
    render(
      <AntdTheme>
        <Probe />
      </AntdTheme>,
    )
    expect(screen.getByTestId('primary')).toHaveTextContent('#6366F1')
    expect(screen.getByTestId('radius')).toHaveTextContent('10')
    expect(screen.getByRole('button', { name: '主按钮' })).toBeInTheDocument()
  })

  it('中文 locale 生效（antd 内置文案）', () => {
    // ConfigProvider zhCN 下内置文案为中文；用 Pagination 的「条/页」验证 locale 注入
    render(
      <AntdTheme>
        <Pagination total={100} showSizeChanger />
      </AntdTheme>,
    )
    expect(screen.getAllByText('条/页').length).toBeGreaterThan(0)
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/theme/AntdTheme.test.tsx`
Expected: FAIL（模块不存在）

- [ ] **Step 3: 实现 AntdTheme.tsx**

```tsx
// src/theme/AntdTheme.tsx
import type { ReactNode } from 'react'
import { ConfigProvider } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import { colors, fontSans, radius } from './tokens'

// antd 主题唯一封装：全局 token + 组件级 token 都在此处，
// 页面代码通过 antd 组件默认样式即可获得浅色玻璃观感
export default function AntdTheme({ children }: { children: ReactNode }) {
  return (
    <ConfigProvider
      locale={zhCN}
      theme={{
        token: {
          colorPrimary: colors.primary,
          colorInfo: colors.primary,
          colorLink: colors.primary,
          colorSuccess: colors.success,
          colorWarning: colors.warning,
          colorError: colors.error,
          colorTextBase: colors.textPrimary,
          colorTextSecondary: colors.textSecondary,
          colorTextTertiary: colors.textTertiary,
          borderRadius: radius.control,
          fontFamily: fontSans,
          // 近实色的半透白容器：玻璃感由 motion.css 的页面渐变透出
          colorBgContainer: 'rgba(255, 255, 255, 0.85)',
          colorBgElevated: 'rgba(255, 255, 255, 0.92)',
          wireframe: false,
        },
        components: {
          Menu: { itemBorderRadius: 8, itemMarginInline: 8 },
          Table: { headerBg: 'rgba(99, 102, 241, 0.06)', headerSplitColor: 'transparent' },
          Card: { paddingLG: 20 },
        },
      }}
    >
      {children}
    </ConfigProvider>
  )
}
```

- [ ] **Step 4: main.tsx 替换 ConfigProvider**

`src/main.tsx` 修改（删除原 ConfigProvider/locale import，替换为 AntdTheme）：

```tsx
import React from 'react'
import ReactDOM from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import dayjs from 'dayjs'
import 'dayjs/locale/zh-cn'
import App from './App'
import AntdTheme from './theme/AntdTheme'
import './index.css'

dayjs.locale('zh-cn')

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: 1,
      refetchOnWindowFocus: false,
      staleTime: 30_000,
    },
  },
})

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <QueryClientProvider client={queryClient}>
      <AntdTheme>
        <App />
      </AntdTheme>
    </QueryClientProvider>
  </React.StrictMode>,
)
```

- [ ] **Step 5: 跑测试确认通过**

Run: `npm test -- --run src/theme/AntdTheme.test.tsx`
Expected: PASS

- [ ] **Step 6: 提交**

```bash
git add src/theme/AntdTheme.tsx src/theme/AntdTheme.test.tsx src/main.tsx
git commit -m "feat(theme): AntdTheme 封装接入应用，antd token 浅色玻璃化"
```

---

### Task 3: motion.css 与页面背景皮肤（无 JS 逻辑，构建验证）

CSS 无法/不必单测，本任务以 lint + build + 既有测试全绿为门禁。

**Files:**
- Create: `src/theme/motion.css`
- Modify: `src/index.css`
- Modify: `src/main.tsx`（追加 import './theme/motion.css'，位于 index.css 之后）

- [ ] **Step 1: 实现 motion.css**

```css
/* src/theme/motion.css
   浅色玻璃体系：CSS 变量、页面背景皮肤、玻璃工具类、动效 keyframes。
   选择器全部收敛在本文件，业务代码只允许引用工具类，不允许手写主题样式。 */

:root {
  --ud-primary: #6366f1;
  --ud-primary-secondary: #8b5cf6;
  --ud-accent: #22d3ee;
  --ud-text-primary: #0f172a;
  --ud-text-secondary: #475569;
  --ud-text-tertiary: #94a3b8;
  --ud-success: #10b981;
  --ud-running: #6366f1;
  --ud-warning: #f59e0b;
  --ud-error: #ef4444;
  --ud-neutral: #64748b;
  --ud-easing: cubic-bezier(0.22, 1, 0.36, 1);
  --ud-dur-fast: 150ms;
  --ud-dur-base: 250ms;
  --ud-dur-slow: 400ms;
  --ud-glass-bg: rgba(255, 255, 255, 0.65);
  --ud-glass-border: rgba(255, 255, 255, 0.85);
  --ud-shadow-card: 0 8px 32px rgba(79, 70, 229, 0.08);
  --ud-shadow-card-hover: 0 12px 40px rgba(79, 70, 229, 0.14);
}

/* ---- 页面背景皮肤：渐变基底 + 光斑（登录页/仪表盘共用） ---- */
.ud-page-bg {
  position: relative;
  background:
    radial-gradient(ellipse 55% 60% at 12% 15%, rgba(99, 102, 241, 0.1), transparent),
    radial-gradient(ellipse 45% 55% at 88% 80%, rgba(34, 211, 238, 0.08), transparent),
    linear-gradient(135deg, #eef2ff 0%, #e0f2fe 55%, #f5f3ff 100%);
}

/* 光斑呼吸：仅加在 .ud-page-bg::before 上，需要动效的页面挂 .ud-breathe */
.ud-page-bg::before {
  content: '';
  position: absolute;
  inset: 0;
  pointer-events: none;
  background:
    radial-gradient(ellipse 30% 24% at 70% 8%, rgba(139, 92, 246, 0.12), transparent),
    radial-gradient(ellipse 26% 20% at 30% 90%, rgba(34, 211, 238, 0.1), transparent);
}

.ud-breathe::before {
  animation: ud-breathe 9s var(--ud-easing) infinite alternate;
}

@keyframes ud-breathe {
  from { opacity: 0.55; }
  to { opacity: 1; }
}

/* ---- 玻璃工具类 ---- */
.ud-glass {
  background: var(--ud-glass-bg);
  backdrop-filter: blur(12px);
  -webkit-backdrop-filter: blur(12px);
  border: 1px solid var(--ud-glass-border);
  box-shadow: var(--ud-shadow-card);
  transition: box-shadow var(--ud-dur-base) var(--ud-easing),
    transform var(--ud-dur-base) var(--ud-easing);
}

.ud-glass-hover:hover {
  transform: translateY(-2px);
  box-shadow: var(--ud-shadow-card-hover);
}

/* ---- 状态 pill（配合 StatusPill 组件的 --ud-pill-color） ---- */
.ud-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 1px 10px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 500;
  color: var(--ud-pill-color, var(--ud-neutral));
  background: color-mix(in srgb, var(--ud-pill-color, var(--ud-neutral)) 12%, transparent);
  border: 1px solid color-mix(in srgb, var(--ud-pill-color, var(--ud-neutral)) 24%, transparent);
  white-space: nowrap;
}

.ud-pill-dot {
  width: 5px;
  height: 5px;
  border-radius: 50%;
  background: var(--ud-pill-color, var(--ud-neutral));
}

/* 进行中流光 */
.ud-pill-pulsing .ud-pill-dot {
  animation: ud-pulse 1.6s ease-in-out infinite;
}

@keyframes ud-pulse {
  0%, 100% { opacity: 1; box-shadow: 0 0 0 0 color-mix(in srgb, var(--ud-pill-color) 45%, transparent); }
  50% { opacity: 0.6; box-shadow: 0 0 0 4px color-mix(in srgb, var(--ud-pill-color) 0%, transparent); }
}

/* ---- 入场动效（配合 useReveal） ---- */
.ud-reveal {
  opacity: 0;
  transform: translateY(8px);
}

.ud-reveal.ud-reveal-in {
  opacity: 1;
  transform: translateY(0);
  transition: opacity var(--ud-dur-slow) var(--ud-easing),
    transform var(--ud-dur-slow) var(--ud-easing);
  transition-delay: var(--ud-reveal-delay, 0ms);
}

/* 页面切换淡入 */
.ud-page-enter {
  animation: ud-fade-up var(--ud-dur-slow) var(--ud-easing) both;
}

@keyframes ud-fade-up {
  from { opacity: 0; transform: translateY(8px); }
  to { opacity: 1; transform: translateY(0); }
}

/* ---- 品牌元素 ---- */
.ud-brand-mark {
  width: 30px;
  height: 30px;
  border-radius: 8px;
  background: linear-gradient(135deg, var(--ud-primary), var(--ud-accent));
  color: #fff;
  font-weight: 800;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

/* ---- 侧边菜单激活态：左缘渐变指示条 ---- */
.ud-sider .ant-menu-item-selected::before {
  content: '';
  position: absolute;
  left: 0;
  top: 20%;
  height: 60%;
  width: 3px;
  border-radius: 2px;
  background: linear-gradient(180deg, var(--ud-primary), var(--ud-accent));
}

.ud-gradient-btn {
  background: linear-gradient(135deg, var(--ud-primary) 0%, var(--ud-primary-secondary) 100%);
  border: none;
}

.ud-gradient-btn:hover,
.ud-gradient-btn:focus-visible {
  background: linear-gradient(135deg, #5458ee 0%, #7c4cf0 100%);
}

/* ---- 数字等宽 ---- */
.ud-mono {
  font-family: 'JetBrains Mono', 'SF Mono', Consolas, monospace;
  font-variant-numeric: tabular-nums;
}

/* ---- 降级：用户偏好减少动效时全部静止 ---- */
@media (prefers-reduced-motion: reduce) {
  *,
  *::before,
  *::after {
    animation-duration: 0.01ms !important;
    animation-iteration-count: 1 !important;
    transition-duration: 0.01ms !important;
  }

  .ud-reveal {
    opacity: 1;
    transform: none;
  }
}
```

- [ ] **Step 2: index.css 追加基础样式**

```css
/* src/index.css */
html,
body,
#root {
  height: 100%;
  margin: 0;
}

body {
  font-family: -apple-system, 'PingFang SC', 'Inter', sans-serif;
  color: #0f172a;
  background: #eef2ff;
}

/* 玻璃 Card 统一覆盖：antd Card 无边框化 + 圆角对齐体系 */
.ant-card.ud-glass {
  border: 1px solid rgba(255, 255, 255, 0.85);
}
```

- [ ] **Step 3: main.tsx 引入 motion.css**

在 `src/main.tsx` 的 `import './index.css'` 之后追加一行：

```tsx
import './theme/motion.css'
```

- [ ] **Step 4: 门禁验证**

Run: `npm run lint && npm test -- --run && npm run build`
Expected: 全部通过（build 确认 CSS 语法有效）

- [ ] **Step 5: 提交**

```bash
git add src/theme/motion.css src/index.css src/main.tsx
git commit -m "feat(theme): 页面渐变皮肤/玻璃与 pill 工具类/动效 keyframes/降级"
```

---

### Task 4: theme/hooks.ts 动效 hooks

**Files:**
- Create: `src/theme/hooks.ts`
- Test: `src/theme/hooks.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
// src/theme/hooks.test.tsx
import { render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { useCountUp, useReveal } from './hooks'

function CountUpProbe({ target }: { target: number }) {
  const value = useCountUp(target)
  return <span data-testid="count">{value}</span>
}

describe('useCountUp', () => {
  it('从 0 滚动到目标值', async () => {
    render(<CountUpProbe target={128} />)
    const el = screen.getByTestId('count')
    // 动画起点
    expect(Number(el.textContent)).toBeLessThan(128)
    // rAF 推进后收敛到目标值
    await waitFor(() => expect(Number(el.textContent)).toBe(128), { timeout: 3000 })
  })

  it('目标值变化后重新收敛到新值', async () => {
    const { rerender } = render(<CountUpProbe target={10} />)
    rerender(<CountUpProbe target={0} />)
    await waitFor(() => expect(screen.getByTestId('count')).toHaveTextContent('0'))
  })
})

describe('useReveal', () => {
  it('jsdom 无 IntersectionObserver 时兜底为立即可见', async () => {
    const origIO = globalThis.IntersectionObserver
    // @ts-expect-error 模拟 jsdom 缺失
    delete globalThis.IntersectionObserver
    try {
      function Probe() {
        const { ref, visible } = useReveal<HTMLDivElement>()
        return (
          <div ref={ref} data-testid="box" data-visible={visible}>
            内容
          </div>
        )
      }
      render(<Probe />)
      await waitFor(() =>
        expect(screen.getByTestId('box')).toHaveAttribute('data-visible', 'true'),
      )
    } finally {
      globalThis.IntersectionObserver = origIO
    }
  })

  it('存在 IntersectionObserver 时进入视口后置 visible（回调直调验证）', async () => {
    const observers: { cb: IntersectionObserverCallback; el: Element }[] = []
    class FakeIO {
      cb: IntersectionObserverCallback
      constructor(cb: IntersectionObserverCallback) {
        this.cb = cb
      }
      observe(el: Element) {
        observers.push({ cb: this.cb, el })
      }
      disconnect() {}
      unobserve() {}
    }
    // @ts-expect-error 测试桩
    globalThis.IntersectionObserver = FakeIO
    try {
      function Probe() {
        const { ref, visible } = useReveal<HTMLDivElement>()
        return (
          <div ref={ref} data-testid="box" data-visible={visible}>
            内容
          </div>
        )
      }
      render(<Probe />)
      expect(observers).toHaveLength(1)
      // 模拟进入视口
      observers[0].cb(
        [{ isIntersecting: true } as IntersectionObserverEntry],
        {} as IntersectionObserver,
      )
      await waitFor(() =>
        expect(screen.getByTestId('box')).toHaveAttribute('data-visible', 'true'),
      )
    } finally {
      // @ts-expect-error 清理测试桩
      delete globalThis.IntersectionObserver
      observers.length = 0
      vi.restoreAllMocks()
    }
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/theme/hooks.test.tsx`
Expected: FAIL（模块不存在）

- [ ] **Step 3: 实现 hooks.ts**

```ts
// src/theme/hooks.ts
// 轻量动效 hooks：reduced-motion 优先，不引入第三方动画库
import { useEffect, useRef, useState, type RefObject } from 'react'

function usePrefersReducedMotion(): boolean {
  const [reduced, setReduced] = useState(
    () => window.matchMedia('(prefers-reduced-motion: reduce)').matches,
  )
  useEffect(() => {
    const mq = window.matchMedia('(prefers-reduced-motion: reduce)')
    const onChange = () => setReduced(mq.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])
  return reduced
}

// 数字滚动增长：从 0 缓动到 target；reduced-motion 时直接显示目标值
export function useCountUp(
  target: number,
  options?: { duration?: number; enabled?: boolean },
): number {
  const reduced = usePrefersReducedMotion()
  const duration = options?.duration ?? 800
  const enabled = options?.enabled ?? true
  const [value, setValue] = useState(enabled && !reduced ? 0 : target)

  useEffect(() => {
    if (!enabled || reduced) {
      setValue(target)
      return
    }
    let raf = 0
    const start = performance.now()
    const tick = (now: number) => {
      const p = Math.min((now - start) / duration, 1)
      const eased = 1 - Math.pow(1 - p, 3)
      setValue(Math.round(target * eased))
      if (p < 1) raf = requestAnimationFrame(tick)
    }
    raf = requestAnimationFrame(tick)
    return () => cancelAnimationFrame(raf)
  }, [target, duration, enabled, reduced])

  return value
}

// 入场可见性：进入视口后置 visible 一次（不回退）；observer 缺失时兜底立即可见
export function useReveal<T extends HTMLElement>(options?: {
  threshold?: number
}): { ref: RefObject<T | null>; visible: boolean } {
  const ref = useRef<T>(null)
  const [visible, setVisible] = useState(false)

  useEffect(() => {
    const el = ref.current
    if (!el) return
    if (typeof IntersectionObserver === 'undefined') {
      setVisible(true)
      return
    }
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          setVisible(true)
          io.disconnect()
        }
      },
      { threshold: options?.threshold ?? 0.15 },
    )
    io.observe(el)
    return () => io.disconnect()
  }, [options?.threshold])

  return { ref, visible }
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `npm test -- --run src/theme/hooks.test.tsx`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add src/theme/hooks.ts src/theme/hooks.test.tsx
git commit -m "feat(theme): useCountUp/useReveal 动效 hooks，含 reduced-motion 降级"
```

---

### Task 5: ui/GlassCard 玻璃卡片

**Files:**
- Create: `src/components/ui/GlassCard.tsx`
- Test: `src/components/ui/GlassCard.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
// src/components/ui/GlassCard.test.tsx
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import GlassCard from './GlassCard'

describe('GlassCard', () => {
  it('渲染 children 并挂玻璃工具类', () => {
    render(<GlassCard>卡片内容</GlassCard>)
    expect(screen.getByText('卡片内容')).toBeInTheDocument()
    const card = screen.getByText('卡片内容').closest('.ant-card')
    expect(card).toHaveClass('ud-glass')
  })

  it('hoverable 挂浮起类', () => {
    render(<GlassCard hoverable>悬停卡</GlassCard>)
    const card = screen.getByText('悬停卡').closest('.ant-card')
    expect(card).toHaveClass('ud-glass-hover')
  })

  it('透传 className', () => {
    render(<GlassCard className="extra">透传</GlassCard>)
    const card = screen.getByText('透传').closest('.ant-card')
    expect(card).toHaveClass('extra')
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/components/ui/GlassCard.test.tsx`
Expected: FAIL

- [ ] **Step 3: 实现**

```tsx
// src/components/ui/GlassCard.tsx
import type { CSSProperties, ReactNode } from 'react'
import { Card } from 'antd'

interface GlassCardProps {
  children: ReactNode
  /** 悬停浮起（可点击/可交互卡片使用，纯展示勿开） */
  hoverable?: boolean
  className?: string
  style?: CSSProperties
}

export default function GlassCard({ children, hoverable, className, style }: GlassCardProps) {
  const cls = ['ud-glass', hoverable ? 'ud-glass-hover' : '', className ?? '']
    .filter(Boolean)
    .join(' ')
  return (
    <Card className={cls} style={{ borderRadius: 14, ...style }}>
      {children}
    </Card>
  )
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `npm test -- --run src/components/ui/GlassCard.test.tsx`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add src/components/ui/GlassCard.tsx src/components/ui/GlassCard.test.tsx
git commit -m "feat(ui): GlassCard 玻璃卡片组件"
```

---

### Task 6: ui/StatusPill 状态徽标

**Files:**
- Create: `src/components/ui/StatusPill.tsx`
- Test: `src/components/ui/StatusPill.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
// src/components/ui/StatusPill.test.tsx
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import StatusPill from './StatusPill'

describe('StatusPill', () => {
  it('渲染文本与语义 tone', () => {
    render(<StatusPill tone="success">运行中</StatusPill>)
    const pill = screen.getByText('运行中').closest('.ud-pill')
    expect(pill).toHaveAttribute('data-tone', 'success')
    expect(pill).toBeInTheDocument()
  })

  it('pulsing 修饰进行中流光', () => {
    render(
      <StatusPill tone="running" pulsing>
        部署中
      </StatusPill>,
    )
    expect(screen.getByText('部署中').closest('.ud-pill')).toHaveClass('ud-pill-pulsing')
  })

  it('五种 tone 都可渲染', () => {
    ;(['success', 'running', 'warning', 'error', 'neutral'] as const).forEach((tone) => {
      render(<StatusPill tone={tone}>{tone}</StatusPill>)
      expect(screen.getByText(tone).closest('.ud-pill')).toHaveAttribute('data-tone', tone)
    })
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/components/ui/StatusPill.test.tsx`
Expected: FAIL

- [ ] **Step 3: 实现**

```tsx
// src/components/ui/StatusPill.tsx
import type { CSSProperties, ReactNode } from 'react'
import { colors } from '../../theme/tokens'

export type PillTone = 'success' | 'running' | 'warning' | 'error' | 'neutral'

const toneColor: Record<PillTone, string> = {
  success: colors.success,
  running: colors.running,
  warning: colors.warning,
  error: colors.error,
  neutral: colors.neutral,
}

interface StatusPillProps {
  tone: PillTone
  /** 进行中流光动画（running 态使用） */
  pulsing?: boolean
  children: ReactNode
}

export default function StatusPill({ tone, pulsing, children }: StatusPillProps) {
  const cls = ['ud-pill', pulsing ? 'ud-pill-pulsing' : ''].filter(Boolean).join(' ')
  return (
    <span
      className={cls}
      data-tone={tone}
      style={{ '--ud-pill-color': toneColor[tone] } as CSSProperties}
    >
      <span className="ud-pill-dot" />
      {children}
    </span>
  )
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `npm test -- --run src/components/ui/StatusPill.test.tsx`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add src/components/ui/StatusPill.tsx src/components/ui/StatusPill.test.tsx
git commit -m "feat(ui): StatusPill 状态徽标（五语义色 + 流光）"
```

---

### Task 7: ui/StatCard 统计卡（数字滚动）

**Files:**
- Create: `src/components/ui/StatCard.tsx`
- Test: `src/components/ui/StatCard.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
// src/components/ui/StatCard.test.tsx
import { render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import StatCard from './StatCard'

describe('StatCard', () => {
  it('渲染标题与数值，数值最终收敛到目标', async () => {
    render(<StatCard title="在线应用" value={128} />)
    expect(screen.getByText('在线应用')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('stat-value')).toHaveTextContent('128'), {
      timeout: 3000,
    })
  })

  it('支持后缀与色点', () => {
    render(<StatCard title="成功率" value={99} suffix="%" tone="success" />)
    expect(screen.getByText('%')).toBeInTheDocument()
    expect(document.querySelector('.ud-pill-dot')).toBeInTheDocument()
  })

  it('非数字值（如 --）直接展示不滚动', () => {
    render(<StatCard title="待审批" value="--" />)
    expect(screen.getByTestId('stat-value')).toHaveTextContent('--')
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/components/ui/StatCard.test.tsx`
Expected: FAIL

- [ ] **Step 3: 实现**

```tsx
// src/components/ui/StatCard.tsx
import type { ReactNode } from 'react'
import { Col, Row, Typography } from 'antd'
import GlassCard from './GlassCard'
import { useCountUp } from '../../theme/hooks'
import { colors, fontMono } from '../../theme/tokens'

type StatTone = 'success' | 'running' | 'warning' | 'error' | 'neutral'

const toneColor: Record<StatTone, string> = {
  success: colors.success,
  running: colors.running,
  warning: colors.warning,
  error: colors.error,
  neutral: colors.neutral,
}

interface StatCardProps {
  title: string
  /** 数字自动滚动；字符串（如 "--"）直接展示 */
  value: number | string
  suffix?: string
  icon?: ReactNode
  tone?: StatTone
}

export default function StatCard({ title, value, suffix, icon, tone = 'running' }: StatCardProps) {
  const numeric = typeof value === 'number'
  const rolled = useCountUp(numeric ? value : 0, { enabled: numeric })

  return (
    <GlassCard hoverable>
      <Row align="middle" justify="space-between">
        <Typography.Text type="secondary">{title}</Typography.Text>
        {icon}
      </Row>
      <Row align="baseline" gap={4} style={{ marginTop: 4 }}>
        <span
          data-testid="stat-value"
          className="ud-mono"
          style={{ fontSize: 26, fontWeight: 700, lineHeight: 1.2 }}
        >
          {numeric ? rolled : value}
        </span>
        {suffix && <span style={{ color: toneColor[tone], fontWeight: 600 }}>{suffix}</span>}
        <span
          className="ud-pill-dot"
          style={{ background: toneColor[tone], marginLeft: 8, display: 'inline-block' }}
        />
      </Row>
    </GlassCard>
  )
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `npm test -- --run src/components/ui/StatCard.test.tsx`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add src/components/ui/StatCard.tsx src/components/ui/StatCard.test.tsx
git commit -m "feat(ui): StatCard 统计卡，数字滚动与语义色点"
```

---

### Task 8: ui/PageHeader 与 GradientButton

**Files:**
- Create: `src/components/ui/PageHeader.tsx`
- Create: `src/components/ui/GradientButton.tsx`
- Test: `src/components/ui/PageHeader.test.tsx`
- Test: `src/components/ui/GradientButton.test.tsx`

- [ ] **Step 1: 写 PageHeader 失败测试**

```tsx
// src/components/ui/PageHeader.test.tsx
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import PageHeader from './PageHeader'

describe('PageHeader', () => {
  it('渲染标题、副标题与右侧操作', () => {
    render(
      <PageHeader title="部署总览" subtitle="全环境发布状态一览" extra={<button>操作</button>} />,
    )
    expect(screen.getByText('部署总览')).toBeInTheDocument()
    expect(screen.getByText('全环境发布状态一览')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '操作' })).toBeInTheDocument()
  })

  it('副标题可省略', () => {
    render(<PageHeader title="应用管理" />)
    expect(screen.getByText('应用管理')).toBeInTheDocument()
    expect(screen.queryByText(/一览/)).not.toBeInTheDocument()
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/components/ui/PageHeader.test.tsx`
Expected: FAIL

- [ ] **Step 3: 实现 PageHeader**

```tsx
// src/components/ui/PageHeader.tsx
import type { ReactNode } from 'react'
import { Col, Row, Typography } from 'antd'

interface PageHeaderProps {
  title: string
  subtitle?: string
  /** 右侧主操作区（如「＋ 发起部署」） */
  extra?: ReactNode
}

export default function PageHeader({ title, subtitle, extra }: PageHeaderProps) {
  return (
    <Row justify="space-between" align="end" style={{ marginBottom: 16 }}>
      <Col>
        <Typography.Title level={4} style={{ margin: 0 }}>
          {title}
        </Typography.Title>
        {subtitle && (
          <Typography.Text type="secondary" style={{ fontSize: 13 }}>
            {subtitle}
          </Typography.Text>
        )}
      </Col>
      {extra && <Col>{extra}</Col>}
    </Row>
  )
}
```

- [ ] **Step 4: 写 GradientButton 失败测试**

```tsx
// src/components/ui/GradientButton.test.tsx
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import GradientButton from './GradientButton'

describe('GradientButton', () => {
  it('渲染渐变主按钮并触发点击', async () => {
    const onClick = vi.fn()
    render(<GradientButton onClick={onClick}>＋ 发起部署</GradientButton>)
    const btn = screen.getByRole('button', { name: '＋ 发起部署' })
    expect(btn).toHaveClass('ud-gradient-btn')
    await userEvent.click(btn)
    expect(onClick).toHaveBeenCalledTimes(1)
  })
})
```

- [ ] **Step 5: 跑测试确认失败**

Run: `npm test -- --run src/components/ui/GradientButton.test.tsx`
Expected: FAIL

- [ ] **Step 6: 实现 GradientButton**

```tsx
// src/components/ui/GradientButton.tsx
import { Button } from 'antd'
import type { ButtonProps } from 'antd'

// 渐变主按钮：brand 渐变背景，其余行为与 antd Button 一致
export default function GradientButton(props: ButtonProps) {
  return <Button type="primary" className="ud-gradient-btn" {...props} />
}
```

- [ ] **Step 7: 跑测试确认通过**

Run: `npm test -- --run src/components/ui/PageHeader.test.tsx src/components/ui/GradientButton.test.tsx`
Expected: PASS

- [ ] **Step 8: 提交**

```bash
git add src/components/ui/PageHeader.tsx src/components/ui/PageHeader.test.tsx \
  src/components/ui/GradientButton.tsx src/components/ui/GradientButton.test.tsx
git commit -m "feat(ui): PageHeader 页头与 GradientButton 渐变按钮"
```

---

### Task 9: MainLayout 玻璃化改造

**Files:**
- Modify: `src/layouts/MainLayout.tsx`（整体重写视觉层，保留菜单/权限/用户菜单逻辑）
- Test: `src/layouts/MainLayout.test.tsx`

逻辑保留清单（改造时不可破坏）：`buildMenuItems` 权限构建、`selectedKey` 推导（`/`→dashboard、`/takeover`→settings）、退出流程（apiLogout + logout + navigate）、修改密码/API Token 弹层。

- [ ] **Step 1: 写失败测试**

```tsx
// src/layouts/MainLayout.test.tsx
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import MainLayout from './MainLayout'
import { useAuthStore } from '../stores/authStore'

vi.mock('../api/auth', () => ({ logout: vi.fn().mockResolvedValue(undefined) }))
vi.mock('../components/ChangePasswordModal', () => ({
  default: () => <div data-testid="pwd-modal" />,
}))
vi.mock('../components/ApiTokenCard', () => ({ default: () => <div /> }))

function renderLayout(path = '/dashboard') {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <MainLayout />
    </MemoryRouter>,
  )
}

describe('MainLayout', () => {
  beforeEach(() => {
    useAuthStore.setState({ user: { username: 'admin', role: 'admin' }, permissions: null })
  })

  it('渲染品牌区与全部基础菜单', () => {
    renderLayout()
    expect(screen.getByText('UniDeploy')).toBeInTheDocument()
    expect(screen.getByText('仪表盘')).toBeInTheDocument()
    expect(screen.getByText('部署控制台')).toBeInTheDocument()
    expect(screen.getByText('部署历史')).toBeInTheDocument()
  })

  it('Header 显示当前页面标题', () => {
    renderLayout('/deployments/history')
    expect(screen.getByTestId('page-title')).toHaveTextContent('部署历史')
  })

  it('折叠按钮切换并写入 localStorage', async () => {
    renderLayout()
    const toggle = screen.getByTestId('sider-toggle')
    await userEvent.click(toggle)
    expect(localStorage.getItem('ud.sider-collapsed')).toBe('1')
    await userEvent.click(toggle)
    expect(localStorage.getItem('ud.sider-collapsed')).toBe('0')
  })

  it('折叠偏好持久化：初始化时读取', () => {
    localStorage.setItem('ud.sider-collapsed', '1')
    renderLayout()
    expect(screen.getByTestId('sider-toggle')).toHaveAttribute('aria-pressed', 'true')
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/layouts/MainLayout.test.tsx`
Expected: FAIL（无 page-title/sider-toggle）

- [ ] **Step 3: 改造 MainLayout 视觉层**

在保留逻辑清单不变的前提下重写 `src/layouts/MainLayout.tsx`：

```tsx
import { useEffect, useState } from 'react'
import { Outlet, useLocation, useNavigate } from 'react-router-dom'
import {
  AppstoreOutlined,
  AuditOutlined,
  CloudServerOutlined,
  CodeOutlined,
  DashboardOutlined,
  DeploymentUnitOutlined,
  HistoryOutlined,
  KeyOutlined,
  LogoutOutlined,
  MenuFoldOutlined,
  MenuUnfoldOutlined,
  RocketOutlined,
  SettingOutlined,
  UserOutlined,
  FileZipOutlined,
  LockOutlined,
} from '@ant-design/icons'
import { Avatar, Button, Drawer, Dropdown, Layout, Menu, Typography } from 'antd'
import type { MenuProps } from 'antd'
import { useAuthStore } from '../stores/authStore'
import { PERM, hasPerm } from '../auth/permissions'
import { logout as apiLogout } from '../api/auth'
import ChangePasswordModal from '../components/ChangePasswordModal'
import ApiTokenCard from '../components/ApiTokenCard'
import ErrorBoundary from '../components/ErrorBoundary'

const { Header, Sider, Content } = Layout

const roleLabels: Record<string, string> = {
  admin: '管理员',
  developer: '开发人员',
  ops: '运维人员',
}

interface MenuContext {
  user: Parameters<typeof hasPerm>[0]
  permissions: string[] | null
}

function can(ctx: MenuContext, perm: string): boolean {
  return hasPerm(ctx.user, ctx.permissions, perm)
}

// 路由 → 页面标题（Header 左侧展示）
const pageTitles: Record<string, string> = {
  '/dashboard': '仪表盘',
  '/applications': '应用管理',
  '/deployments': '部署控制台',
  '/deployments/history': '部署历史',
  '/deployments/pending-approvals': '待审批',
  '/pipelines': '构建记录',
  '/artifacts': '制品管理',
  '/environments': '环境管理',
  '/settings': '系统设置',
}

function buildMenuItems(ctx: MenuContext): MenuProps['items'] {
  const items: MenuProps['items'] = []
  if (can(ctx, PERM.DeploymentsView)) {
    items.push({ key: '/dashboard', icon: <DashboardOutlined />, label: '仪表盘' })
  }
  items.push({ key: '/applications', icon: <AppstoreOutlined />, label: '应用管理' })
  items.push({ key: '/deployments', icon: <RocketOutlined />, label: '部署控制台' })
  items.push({ key: '/deployments/history', icon: <HistoryOutlined />, label: '部署历史' })
  if (can(ctx, PERM.ApprovalsView)) {
    items.push({
      key: '/deployments/pending-approvals',
      icon: <AuditOutlined />,
      label: '待审批',
    })
  }
  items.push({ key: '/pipelines', icon: <CodeOutlined />, label: '构建记录' })
  items.push({ key: '/artifacts', icon: <FileZipOutlined />, label: '制品管理' })
  if (can(ctx, PERM.EnvironmentsView)) {
    items.push({ key: '/environments', icon: <CloudServerOutlined />, label: '环境管理' })
  }
  // 系统设置聚合入口：所有设置分区收敛到 /settings 单页（按权限显隐分区）
  if (can(ctx, PERM.SettingsManage) || can(ctx, PERM.UsersManage)) {
    items.push({
      key: '/settings',
      icon: <SettingOutlined />,
      label: '系统设置',
    })
  }
  return items
}

const SIDER_COLLAPSE_KEY = 'ud.sider-collapsed'

// 窄屏（<992px）判定：与 antd Sider breakpoint="lg" 对齐；
// collapsedWidth 依赖它区分「窄屏隐藏（0）」与「宽屏折叠图标栏（64）」
function useIsMobile(): boolean {
  const [mobile, setMobile] = useState(() => window.matchMedia('(max-width: 991px)').matches)
  useEffect(() => {
    const mq = window.matchMedia('(max-width: 991px)')
    const onChange = () => setMobile(mq.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])
  return mobile
}

export default function MainLayout() {
  const navigate = useNavigate()
  const location = useLocation()
  const user = useAuthStore((s) => s.user)
  const permissions = useAuthStore((s) => s.permissions)
  const logout = useAuthStore((s) => s.logout)

  // 接管存量已收敛进系统设置（?tab=takeover），其子页面（preview/tasks）保持设置菜单高亮
  const selectedKey =
    location.pathname === '/'
      ? '/dashboard'
      : location.pathname.startsWith('/takeover')
        ? '/settings'
        : location.pathname
  const menuCtx: MenuContext = { user, permissions }
  const menuItems = buildMenuItems(menuCtx)
  const isMobile = useIsMobile()

  const [collapsed, setCollapsed] = useState(
    () => localStorage.getItem(SIDER_COLLAPSE_KEY) === '1',
  )
  // 折叠偏好持久化
  useEffect(() => {
    localStorage.setItem(SIDER_COLLAPSE_KEY, collapsed ? '1' : '0')
  }, [collapsed])

  const [pwdOpen, setPwdOpen] = useState(false)
  const [tokensOpen, setTokensOpen] = useState(false)

  const userMenuItems: MenuProps['items'] = [
    {
      key: 'profile',
      label: `${user?.username ?? ''}（${roleLabels[user?.role ?? 'developer'] ?? user?.role ?? ''}）`,
      disabled: true,
    },
    { type: 'divider' },
    { key: 'change-password', icon: <LockOutlined />, label: '修改密码' },
    { key: 'api-tokens', icon: <KeyOutlined />, label: 'API Token' },
    { key: 'logout', icon: <LogoutOutlined />, label: '退出登录' },
  ]

  const pageTitle =
    selectedKey === '/settings' && location.pathname.startsWith('/takeover')
      ? pageTitles['/settings']
      : (pageTitles[selectedKey] ?? 'UniDeploy')

  return (
    <Layout style={{ minHeight: '100vh' }} className="ud-page-bg">
      <Sider
        width={216}
        // 窄屏收起时完全隐藏（保留原 breakpoint 行为）；宽屏折叠为 64px 图标栏
        collapsedWidth={isMobile ? 0 : 64}
        collapsed={collapsed}
        breakpoint="lg"
        onCollapse={(value, type) => {
          // 窄屏响应式收起不写偏好（避免污染宽屏记忆），手动切换才持久化
          if (type === 'clickTrigger') setCollapsed(value)
        }}
        trigger={null}
        theme="light"
        className="ud-glass"
        style={{
          // Sider 覆盖玻璃底：更实一些保证菜单可读性
          background: 'rgba(255, 255, 255, 0.55)',
          backdropFilter: 'blur(12px)',
          WebkitBackdropFilter: 'blur(12px)',
          borderRight: '1px solid rgba(255, 255, 255, 0.85)',
          position: 'sticky',
          top: 0,
          height: '100vh',
          overflow: 'auto',
        }}
      >
        <div
          style={{
            height: 56,
            margin: 12,
            display: 'flex',
            alignItems: 'center',
            justifyContent: collapsed ? 'center' : 'flex-start',
            gap: 8,
            paddingInline: collapsed ? 0 : 8,
          }}
        >
          <span className="ud-brand-mark" style={{ fontSize: 15 }}>
            U
          </span>
          {!collapsed && (
            <Typography.Title level={5} style={{ margin: 0 }} ellipsis>
              UniDeploy
            </Typography.Title>
          )}
        </div>
        <Menu
          mode="inline"
          inlineCollapsed={collapsed}
          className="ud-sider"
          selectedKeys={[selectedKey]}
          items={menuItems}
          onClick={({ key }) => navigate(key)}
          style={{ background: 'transparent', borderInlineEnd: 'none', paddingInline: 8 }}
        />
      </Sider>
      <Layout style={{ background: 'transparent' }}>
        <Header
          style={{
            background: 'rgba(255, 255, 255, 0.55)',
            backdropFilter: 'blur(12px)',
            WebkitBackdropFilter: 'blur(12px)',
            borderBottom: '1px solid rgba(255, 255, 255, 0.85)',
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            paddingInline: 16,
            position: 'sticky',
            top: 0,
            zIndex: 10,
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Button
              type="text"
              aria-pressed={collapsed}
              data-testid="sider-toggle"
              icon={collapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
              onClick={() => setCollapsed((v) => !v)}
            />
            <Typography.Text strong data-testid="page-title">
              {pageTitle}
            </Typography.Text>
          </div>
          <Dropdown
            menu={{
              items: userMenuItems,
              onClick: ({ key }) => {
                if (key === 'logout') {
                  // 先清服务端会话 Cookie（失败不阻塞本地登出）
                  void apiLogout().catch(() => undefined)
                  logout()
                  navigate('/login', { replace: true })
                }
                if (key === 'change-password') {
                  setPwdOpen(true)
                }
                if (key === 'api-tokens') {
                  setTokensOpen(true)
                }
              },
            }}
          >
            <span
              style={{
                cursor: 'pointer',
                display: 'flex',
                alignItems: 'center',
                gap: 8,
                padding: '4px 8px',
                borderRadius: 8,
              }}
            >
              {/* 渐变描边头像 */}
              <span
                style={{
                  display: 'inline-flex',
                  borderRadius: '50%',
                  padding: 1.5,
                  background: 'linear-gradient(135deg, #6366F1, #22D3EE)',
                }}
              >
                <Avatar size={26} icon={<UserOutlined />} />
              </span>
              {user?.username ?? '未知用户'}
            </span>
          </Dropdown>
        </Header>
        <Content style={{ padding: 24, overflow: 'auto' }}>
          <div className="ud-page-enter" key={location.pathname}>
            <ErrorBoundary>
              <Outlet />
            </ErrorBoundary>
          </div>
        </Content>
      </Layout>
      <ChangePasswordModal
        open={pwdOpen}
        onClose={() => setPwdOpen(false)}
        // 新凭证经 HttpOnly Cookie 下发，前端无需更新任何状态
        onSuccess={() => undefined}
      />
      {/* 个人 API Token（R21）：与修改密码同处用户菜单的个人中心入口 */}
      <Drawer
        title="个人中心 · API Token"
        open={tokensOpen}
        onClose={() => setTokensOpen(false)}
        width={880}
        destroyOnHidden
      >
        <ApiTokenCard />
      </Drawer>
    </Layout>
  )
}
```

- [ ] **Step 4: 跑本任务测试 + 既有全量测试**

Run: `npm test -- --run src/layouts/MainLayout.test.tsx && npm test -- --run`
Expected: 全部 PASS（任何既有测试破裂说明视觉层改动破坏了逻辑，必须修复）

- [ ] **Step 5: 提交**

```bash
git add src/layouts/MainLayout.tsx src/layouts/MainLayout.test.tsx
git commit -m "feat(layout): 玻璃化 Sider/Header，页面标题与折叠持久化"
```

---

### Task 10: LoginPage 左右分栏重设计

**Files:**
- Modify: `src/pages/LoginPage.tsx`（视觉重写，登录逻辑逐行保留）
- Create: `src/pages/LoginPage.test.tsx`

逻辑保留清单（不可破坏）：`onFinish`（login → setAuth → message → redirect 链：query `redirect` → `location.state.from` → `/dashboard`）、`publicConfig?.oauth2_enabled` 的 SSO 入口、错误 `extractErrorMessage`、loading 态、开发提示 Alert。

- [ ] **Step 1: 写失败测试**

```tsx
// src/pages/LoginPage.test.tsx
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import LoginPage from './LoginPage'
import { login, fetchPublicConfig } from '../api/auth'
import { useAuthStore } from '../stores/authStore'

vi.mock('../api/auth', () => ({
  login: vi.fn(),
  oauth2LoginURL: 'https://sso.example.com/oauth2/v1/authorize',
  fetchPublicConfig: vi.fn(),
}))

function LocationProbe() {
  const location = useLocation()
  return <span data-testid="loc">{location.pathname}</span>
}

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/login']}>
        <LoginPage />
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('LoginPage', () => {
  beforeEach(() => {
    vi.mocked(fetchPublicConfig).mockResolvedValue({ oauth2_enabled: false } as never)
    useAuthStore.setState({ user: null, permissions: null })
  })

  it('渲染品牌区与表单', () => {
    renderPage()
    expect(screen.getByText('UniDeploy')).toBeInTheDocument()
    expect(screen.getByText('让每一次发布')).toBeInTheDocument()
    expect(screen.getByPlaceholderText('用户名')).toBeInTheDocument()
    expect(screen.getByPlaceholderText('密码')).toBeInTheDocument()
  })

  it('空提交显示校验错误且不调登录', async () => {
    renderPage()
    await userEvent.click(screen.getByRole('button', { name: /登 录/ }))
    await waitFor(() => expect(screen.getAllByText('请输入用户名').length).toBeGreaterThan(0))
    expect(vi.mocked(login)).not.toHaveBeenCalled()
  })

  it('登录成功后记录会话并跳转仪表盘', async () => {
    vi.mocked(login).mockResolvedValue({
      user: { username: 'admin', role: 'admin' },
      permissions: [],
    } as never)
    renderPage()
    await userEvent.type(screen.getByPlaceholderText('用户名'), 'admin')
    await userEvent.type(screen.getByPlaceholderText('密码'), 'admin123')
    await userEvent.click(screen.getByRole('button', { name: /登 录/ }))
    await waitFor(() => expect(useAuthStore.getState().user?.username).toBe('admin'))
    await waitFor(() => expect(screen.getByTestId('loc')).toHaveTextContent('/dashboard'), {
      timeout: 3000,
    })
  })

  it('登录失败展示后端错误信息', async () => {
    vi.mocked(login).mockRejectedValue(new Error('用户名或密码错误'))
    renderPage()
    await userEvent.type(screen.getByPlaceholderText('用户名'), 'admin')
    await userEvent.type(screen.getByPlaceholderText('密码'), 'wrong')
    await userEvent.click(screen.getByRole('button', { name: /登 录/ }))
    await waitFor(() => expect(screen.getByText('用户名或密码错误')).toBeInTheDocument())
  })

  it('oauth2_enabled 时显示 SSO 入口', async () => {
    vi.mocked(fetchPublicConfig).mockResolvedValue({ oauth2_enabled: true } as never)
    renderPage()
    await waitFor(() =>
      expect(screen.getByRole('link', { name: /企业 SSO/ })).toBeInTheDocument(),
    )
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/pages/LoginPage.test.tsx`
Expected: FAIL（找不到「让每一次发布」等新品牌区元素；SSO 名称不匹配）

- [ ] **Step 3: 视觉重写 LoginPage**

```tsx
// src/pages/LoginPage.tsx
import { useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { LockOutlined, UserOutlined } from '@ant-design/icons'
import { Alert, Button, Divider, Form, Input, Typography, message } from 'antd'
import { login, oauth2LoginURL, fetchPublicConfig } from '../api/auth'
import { extractErrorMessage } from '../api/client'
import { useAuthStore } from '../stores/authStore'

// 登录页特性 chips（品牌叙事区）
const featureChips = ['灰度发布', '一键回滚', 'DORA 度量']

export default function LoginPage() {
  const navigate = useNavigate()
  const location = useLocation()
  const setAuth = useAuthStore((s) => s.setAuth)
  const [loading, setLoading] = useState(false)

  const { data: publicConfig } = useQuery({
    queryKey: ['public-config'],
    queryFn: fetchPublicConfig,
  })

  const onFinish = async (values: { username: string; password: string }) => {
    setLoading(true)
    try {
      const result = await login(values.username, values.password)
      // 会话凭证已在响应 Set-Cookie（HttpOnly）中下发，前端只记录用户信息
      setAuth(result.user, result.permissions)
      message.success(`欢迎回来，${result.user.username}`)
      // 优先取 401 拦截器保留的 redirect，其次路由 state，最后回仪表盘
      const redirectParam = new URLSearchParams(window.location.search).get('redirect')
      const from =
        redirectParam ?? (location.state as { from?: string } | null)?.from ?? '/dashboard'
      navigate(from, { replace: true })
    } catch (error) {
      message.error(extractErrorMessage(error))
    } finally {
      setLoading(false)
    }
  }

  return (
    <div
      className="ud-page-bg ud-breathe"
      style={{
        minHeight: '100vh',
        display: 'flex',
        overflow: 'hidden',
      }}
    >
      {/* 左侧品牌叙事区（≥992px 显示） */}
      <div
        className="login-brand"
        style={{
          flex: 1.2,
          padding: '40px 48px',
          display: 'flex',
          flexDirection: 'column',
          justifyContent: 'space-between',
          position: 'relative',
          zIndex: 1,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
          <span className="ud-brand-mark">U</span>
          <Typography.Title level={4} style={{ margin: 0 }}>
            UniDeploy
          </Typography.Title>
        </div>
        <div>
          <Typography.Title level={2} style={{ color: '#1E1B4B', lineHeight: 1.35 }}>
            让每一次发布
            <br />
            优雅且可控
          </Typography.Title>
          <Typography.Text type="secondary" style={{ fontSize: 15 }}>
            应用 · 构建 · 审批 · 部署 · 回滚，一站式云原生交付平台
          </Typography.Text>
          <div style={{ marginTop: 16 }}>
            {featureChips.map((chip) => (
              <span
                key={chip}
                style={{
                  display: 'inline-block',
                  background: 'rgba(255, 255, 255, 0.55)',
                  border: '1px solid rgba(255, 255, 255, 0.85)',
                  borderRadius: 999,
                  padding: '3px 12px',
                  margin: '4px 6px 0 0',
                  fontSize: 13,
                  color: '#475569',
                }}
              >
                ◉ {chip}
              </span>
            ))}
          </div>
        </div>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          © 2026 UniDeploy
        </Typography.Text>
      </div>

      {/* 右侧玻璃表单卡 */}
      <div
        className="login-panel"
        style={{
          flex: 1,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          padding: 16,
          position: 'relative',
          zIndex: 1,
        }}
      >
        <div
          className="ud-glass"
          style={{
            width: 400,
            maxWidth: '100%',
            borderRadius: 16,
            padding: 28,
          }}
        >
          <div style={{ marginBottom: 20 }}>
            <Typography.Title level={3} style={{ marginBottom: 2 }}>
              欢迎回来
            </Typography.Title>
            <Typography.Text type="secondary">登录你的工作台</Typography.Text>
          </div>
          <Form layout="vertical" onFinish={onFinish} autoComplete="off" size="large">
            <Form.Item
              name="username"
              rules={[{ required: true, message: '请输入用户名' }]}
            >
              <Input prefix={<UserOutlined />} placeholder="用户名" />
            </Form.Item>
            <Form.Item
              name="password"
              rules={[{ required: true, message: '请输入密码' }]}
            >
              <Input.Password prefix={<LockOutlined />} placeholder="密码" />
            </Form.Item>
            <Form.Item style={{ marginBottom: 12 }}>
              <Button
                type="primary"
                htmlType="submit"
                block
                loading={loading}
                className="ud-gradient-btn"
              >
                登 录
              </Button>
            </Form.Item>
          </Form>
          {publicConfig?.oauth2_enabled && (
            <>
              <Divider plain style={{ margin: '8px 0' }}>
                或
              </Divider>
              <Button block href={oauth2LoginURL}>
                企业 SSO（Keycloak）登录
              </Button>
            </>
          )}
          <Alert
            style={{ marginTop: 16 }}
            type="info"
            showIcon
            message="开发环境默认账号 admin / admin123"
          />
        </div>
      </div>
    </div>
  )
}
```

- [ ] **Step 4: index.css 追加登录页响应式规则**

```css
/* 登录页：窄屏隐藏品牌叙事区，单栏居中 */
@media (max-width: 991px) {
  .login-brand {
    display: none;
  }

  .login-panel {
    flex: 1 !important;
  }
}
```

- [ ] **Step 5: 跑测试确认通过**

Run: `npm test -- --run src/pages/LoginPage.test.tsx`
Expected: PASS

- [ ] **Step 6: 提交**

```bash
git add src/pages/LoginPage.tsx src/pages/LoginPage.test.tsx src/index.css
git commit -m "feat(login): 左右分栏玻璃登录页，品牌叙事区+呼吸光斑，逻辑零改动"
```

---

### Task 11: NotFoundPage 升级

**Files:**
- Modify: `src/pages/NotFoundPage.tsx`
- Test: `src/pages/NotFoundPage.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
// src/pages/NotFoundPage.test.tsx
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import NotFoundPage from './NotFoundPage'

describe('NotFoundPage', () => {
  it('渲染 404 渐变字与返回按钮', () => {
    render(<NotFoundPage />)
    expect(screen.getByTestId('notfound-404')).toBeInTheDocument()
    expect(screen.getByText('页面不存在或已被移动')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: '返回首页' })).toHaveAttribute(
      'href',
      '/dashboard',
    )
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `npm test -- --run src/pages/NotFoundPage.test.tsx`
Expected: FAIL

- [ ] **Step 3: 实现**

```tsx
// src/pages/NotFoundPage.tsx
import { Button, Result, Typography } from 'antd'

export default function NotFoundPage() {
  return (
    <div
      className="ud-page-bg"
      style={{ minHeight: '100vh', display: 'flex', alignItems: 'center', justifyContent: 'center' }}
    >
      <Result
        icon={
          <Typography.Title
            data-testid="notfound-404"
            style={{
              fontSize: 96,
              margin: 0,
              background: 'linear-gradient(135deg, #6366F1, #22D3EE)',
              WebkitBackgroundClip: 'text',
              WebkitTextFillColor: 'transparent',
            }}
          >
            404
          </Typography.Title>
        }
        title="页面不存在或已被移动"
        subTitle="检查地址是否正确，或返回仪表盘继续工作"
        extra={
          <Button type="primary" size="large" className="ud-gradient-btn" href="/dashboard">
            返回首页
          </Button>
        }
      />
    </div>
  )
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `npm test -- --run src/pages/NotFoundPage.test.tsx`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add src/pages/NotFoundPage.tsx src/pages/NotFoundPage.test.tsx
git commit -m "feat(ui): 404 页渐变字与玻璃基底升级"
```

---

### Task 12: P0+P1 门禁与视觉验收

**Files:** 无新增

- [ ] **Step 1: 全量门禁**

Run: `npm run lint && npm test -- --run && npm run build`
Expected: 三项全部通过

- [ ] **Step 2: 真实页面视觉验收（用户参与）**

Run: `npm run dev`（后端 8080 需在跑；或连 dev 环境）

验收清单：
1. `http://localhost:5173/login`：左右分栏、光斑呼吸、玻璃表单卡、SSO 按钮条件显隐、登录成功跳转
2. `http://localhost:5173/dashboard`（需登录）：玻璃 Sider/Header、渐变品牌方块、Header 页面标题随路由变化、折叠按钮 + localStorage 记忆、页面切换淡入
3. `http://localhost:5173/不存在的路径`：渐变 404
4. 窄窗（<992px）：登录页单栏；Sider 手动折叠为图标栏

- [ ] **Step 3: 视觉问题修正循环**

用户反馈的视觉偏差在当前任务内修复并追加提交（`style(...)` 前缀），直至验收通过。

- [ ] **Step 4: P0+P1 完成标记**

提交空提交或在本文件勾选全部 checkbox：

```bash
git add docs/superpowers/plans/2026-09-30-frontend-redesign-p0-p1.md
git commit -m "docs: P0+P1 实施计划勾选完成"
```
