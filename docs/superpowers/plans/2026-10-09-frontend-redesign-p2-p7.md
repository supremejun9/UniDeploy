# 前端视觉升级 P2-P7 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 按 spec 逐期完成仪表盘/部署三页/应用环境/流水线三页/系统设置的浅色玻璃重设计与 P7 收尾（含终审 Minor 清单）。

**Architecture:** 延续 P0+P1 基座：`theme/`（tokens/motion.css/hooks）+ `components/ui/`（GlassCard/StatCard/StatusPill/PageHeader/GradientButton）向各页面铺开。业务逻辑/API/路由/权限零改动，状态语义经 `StatusTag` 一处收编全局生效。

**Tech Stack:** React 18 + antd 5.21 + echarts 6 + vitest(jsdom)。

**Spec:** `docs/superpowers/specs/2026-09-30-frontend-redesign-design.md`

**约定：**
- 工作目录 `frontend/`；每任务门禁 `npm run lint && npm test -- --run && npm run build`
- 语义 tone 映射基准：success/成功绿、running/进行中靛、warning/等待与回滚橙、error/失败红、neutral/无风险终态灰
- 硬编码色收编去向：文字辅色 → `colors.textTertiary`/`var(--ud-text-tertiary)`；状态色 → tone；图表色 → `theme/echartsTheme.ts`
- 提交信息中文，`feat(ui|theme|dashboard|deploy|app|pipeline|settings|polish): 描述`

**语义映射总表（StatusTag 与 Dashboard 共用）：**

| 原状态 | tone | 说明 |
|---|---|---|
| success | success | 成功 |
| approved | running | 已批准待执行，归入进行中 |
| running / pending | running | 流光 |
| pending_approval | warning | 待审批 |
| rollback | warning | 已回滚 |
| aborted | warning | 已中止 |
| failed | error | 失败 |
| rejected / expired / queued | neutral | 无风险终态 |

---

### Task 1 (P2): ui 基座扩展 + echarts 主题

**Files:**
- Modify: `src/components/ui/GlassCard.tsx`、`src/components/ui/GlassCard.test.tsx`
- Modify: `src/components/ui/StatCard.tsx`、`src/components/ui/StatCard.test.tsx`
- Create: `src/components/ui/Reveal.tsx`、`src/components/ui/Reveal.test.tsx`
- Create: `src/theme/echartsTheme.ts`、`src/theme/echartsTheme.test.ts`

- [ ] **Step 1: GlassCard 透传 CardProps（title/extra 供页面卡使用）**

测试追加：

```tsx
it('透传 antd Card 属性（title/extra）', () => {
  render(<GlassCard title="卡题" extra={<span data-testid="x">操</span>}>内容</GlassCard>)
  expect(screen.getByText('卡题')).toBeInTheDocument()
  expect(screen.getByTestId('x')).toBeInTheDocument()
})
```

实现：`interface GlassCardProps extends Omit<CardProps, 'children'> { children: ReactNode; hoverable?: boolean }`，rest 展开给 Card。

- [ ] **Step 2: StatCard 增 trend 与 onClick**

测试追加：

```tsx
it('trend 节点渲染在数值下方，onClick 整卡可点', async () => {
  const onClick = vi.fn()
  render(<StatCard title="今日部署" value={5} trend={<span data-testid="tr">较昨日 +25%</span>} onClick={onClick} />)
  expect(screen.getByTestId('tr')).toBeInTheDocument()
  const card = screen.getByTestId('stat-value').closest('.ant-card')
  expect(card).toHaveClass('ud-glass-hover')
  await userEvent.click(screen.getByTestId('stat-value'))
  expect(onClick).toHaveBeenCalledTimes(1)
})
```

实现：props 加 `trend?: ReactNode; onClick?: () => void`；onClick 存在时 Card 挂 `hoverable` 与 `onClick`、`style.cursor='pointer'`；trend 渲染于数值行之后 `<div style={{ marginTop: 2, fontSize: 12 }}>`。

- [ ] **Step 3: Reveal 包装组件**

```tsx
// src/components/ui/Reveal.tsx
import type { CSSProperties, ReactNode } from 'react'
import { useReveal } from '../../theme/hooks'

// 入场编排包装：进入视口后挂 .ud-reveal-in，delay 为 stagger 毫秒
export default function Reveal({
  children,
  delay = 0,
  className,
}: {
  children: ReactNode
  delay?: number
  className?: string
}) {
  const { ref, visible } = useReveal<HTMLDivElement>()
  const cls = ['ud-reveal', visible ? 'ud-reveal-in' : '', className ?? ''].filter(Boolean).join(' ')
  return (
    <div ref={ref} className={cls} style={{ '--ud-reveal-delay': `${delay}ms` } as CSSProperties}>
      {children}
    </div>
  )
}
```

测试：jsdom 兜底路径下 `data-delay` 断言 CSS 变量、可见后挂 `ud-reveal-in`（复用 hooks 测试的 FakeIO 手法，直接断言最终类名）。

- [ ] **Step 4: echarts 主题注册**

```ts
// src/theme/echartsTheme.ts
import * as echarts from 'echarts'
import { colors, fontSans } from './tokens'

let registered = false

// 图表统一主题：品牌色系 + 统一字族 + 入场 stagger（60ms/系列项）
export function ensureUdChartTheme(): void {
  if (registered) return
  echarts.registerTheme('ud', {
    color: [colors.primary, colors.success, colors.accent, colors.warning, colors.error],
    textStyle: { fontFamily: fontSans },
    animationDuration: 600,
    animationDelay: (idx: number) => idx * 60,
  })
  registered = true
}
```

测试：`ensureUdChartTheme()` 幂等（连调两次不抛错）；`import 'echarts'` 后注册成功（断言不抛错即可，echarts 无公开查询 API，用 `expect(() => ensureUdChartTheme()).not.toThrow()`）。

- [ ] **Step 5: 门禁 + 提交**

```bash
git add src/components/ui src/theme/echartsTheme.ts src/theme/echartsTheme.test.ts
git commit -m "feat(ui): GlassCard/StatCard 扩展与 Reveal 入场编排，echarts 统一主题"
```

---

### Task 2 (P2): Dashboard 富动效重设计

**Files:**
- Modify: `src/pages/Dashboard.tsx`（视觉重写，queries/自动刷新/漂移展开/导航口径逐行保留）
- Modify: `src/pages/Dashboard.test.tsx`（仅修复因结构变化破裂的断言，补 pill/StatCard 断言）

逻辑保留清单：6 个 useQuery 与 refetchInterval、autoRefresh 总开关 60s 兜底 interval、`showDrift` 角标展开、统计卡跳转 target 与今日 UTC 口径、DORA methodology Popover、活动项点击 `navigate(item.detail_url)`。

改造点：

1. 头部 → `<PageHeader title="仪表盘" subtitle="全环境发布状态与交付效能一览" extra={自动刷新 Switch + 刷新按钮} />`；页面根挂 `className="ud-breathe" style={{ position: 'relative' }}`（spec：呼吸光斑仅登录页与仪表盘）。
2. OverviewCards → `Reveal delay={i * 60}` 包 `StatCard`（数字滚动）：title/value/suffix 照旧，`trend` 承接"较昨日"节点，`onClick={() => onNavigate(card.target)}`；trend 色用 `colors.success`/`colors.error`；跳转参数计算原样保留。
3. TrendChart / DoraTrend：`echarts.init(el, 'ud')`；系列色 `colors.primary`（部署）/`colors.success`（构建）/`colors.error`（失败）；areaStyle 用 LinearGradient（`rgba(99,102,241,.18)→0` / `rgba(16,185,129,.18)→0`）。
4. 环境健康卡 → GlassCard（title/extra 透传，角标 Badge 色用 `colors.warning`）；环境状态 `Tag color=success/error/default` → `StatusPill`（healthy→success、unhealthy→error、unknown→neutral）；降级文案 `#ff4d4f` → `colors.error`；环境卡包 `Reveal`。
5. DORA 四卡 → StatCard（frequency 为字符串不滚动、其余 `formatDuration`/百分比字符串同样直显，suffix"次/天"“%"）；外层 Card → GlassCard；信息图标 `rgba(0,0,0,0.45)` → `colors.textTertiary`。
6. ActivityTimeline：`activityStatusMeta` 从 `{color,text}` 改 `{tone,text}`（按总表映射），`Tag color` → `StatusPill tone pulsing={tone==='running'}`；Timeline `color` 字段映射 tone→hex（success/error/warning/running/neutral 取自 tokens）。
7. DriftList：Tag → 中性 pill；`#fa8c16` Badge → `colors.warning`。
8. 所有耗时/百分比/数值文案挂 `ud-mono`。

测试适配要点：`Dashboard.test.tsx` mock 数据不变；新增断言 `document.querySelector('.ud-breathe')` 存在；活动断言中状态文本照旧可查。

- [ ] 门禁 + 提交

```bash
git add src/pages/Dashboard.tsx src/pages/Dashboard.test.tsx
git commit -m "feat(dashboard): 玻璃化仪表盘，数字滚动/stagger 入场/流光 pill/图表品牌主题"
```

---

### Task 3 (P3): StatusTag pill 化 + 部署三页

**Files:**
- Modify: `src/components/StatusTag.tsx`、Create `src/components/StatusTag.test.tsx`
- Modify: `src/pages/DeploymentConsole.tsx`、`src/pages/DeploymentHistory.tsx`、`src/pages/PendingApprovals.tsx`

- [ ] **Step 1: StatusTag 内部切 StatusPill（API 不变，全局生效）**

```tsx
// src/components/StatusTag.tsx（关键改动）
import StatusPill from './ui/StatusPill'
import type { PillTone } from './ui/StatusPill'
import { colors } from '../theme/tokens'

const STATUS_TONE: Record<string, PillTone> = {
  success: 'success', failed: 'error', running: 'running', pending: 'running',
  pending_approval: 'warning', rollback: 'warning', rejected: 'neutral',
  expired: 'neutral', approved: 'running', aborted: 'warning', queued: 'neutral',
}
const TONE_HEX: Record<PillTone, string> = { success: colors.success, running: colors.running, warning: colors.warning, error: colors.error, neutral: colors.neutral }

export default function StatusTag({ status, text }: StatusTagProps) {
  const tone = STATUS_TONE[status] ?? 'neutral'
  const label = text ?? STATUS_TEXT[status] ?? status
  return <StatusPill tone={tone} pulsing={status === 'running' || status === 'pending'}>{label}</StatusPill>
}
```

保留 `k8sStatusToTag` 原样。`bordered` prop 保留签名但不再透传（pill 自带描边），调用处无影响。新测试断言：success→`data-tone="success"`、running 带 `ud-pill-pulsing`、未知状态回退 neutral、文本映射（"部署中"等）。

- [ ] **Step 2: DeploymentConsole 视觉层**

- 外层两卡 → `PageHeader`（"部署控制台"/"选择应用与镜像，跟踪部署全过程"）+ `GlassCard` 包表单区与状态区
- 「部署」按钮 → `GradientButton`
- 资源树健康 `Tag color={success|error|processing}` → `StatusPill`（Healthy→success、Degraded→error、其余→running）
- ArgoCD Health/Sync Tag → StatusPill（Synced→success、Unknown→neutral、其余→warning）
- `rgba(0,0,0,0.45)` 提示 → `colors.textTertiary`
- 审批人 `Tag color="purple"` 保留 antd 预设（非状态语义）

- [ ] **Step 3: DeploymentHistory 视觉层**

- `Card` → PageHeader（"部署历史"/"全量部署记录检索与一键回滚"）+ GlassCard；extra 的"自动刷新"提示 `Tag color="processing"` → `StatusPill tone="running" pulsing`
- 镜像 Tag `Typography.Text code` → `<span className="ud-mono">`（等宽数据规范）
- 行高亮 `<style>` 块删除，新增 motion.css 工具类（见 Step 5），`rowClassName` 改挂 `ud-row-highlight`

- [ ] **Step 4: PendingApprovals 视觉层**

- `Card` → PageHeader（"待审批"/"需要审批人放行的部署申请"）+ GlassCard；标题内数量 `Tag purple` → `StatusPill tone="warning"`
- 拒绝按钮内联 `style={{ background:'#ff4d4f',... }}` → `danger` 属性（antd 语义红，零内联）
- 剩余时间 Statistic `color:'#ff4d4f'` → `colors.error`
- 抽屉标题镜像 Tag 保留 purple 预设

- [ ] **Step 5: motion.css 补行高亮**

```css
/* 部署历史回滚新记录行高亮（从页面内联 <style> 收编） */
.deployment-row-highlight > td {
  background-color: color-mix(in srgb, var(--ud-success) 14%, transparent) !important;
}
.deployment-row-highlight:hover > td {
  background-color: color-mix(in srgb, var(--ud-success) 22%, transparent) !important;
}
```

`tokens-css.test.ts` 追加断言该类存在。

- [ ] 门禁 + 提交

```bash
git add src/components/StatusTag.tsx src/components/StatusTag.test.tsx src/pages/Deployment*.tsx src/pages/PendingApprovals.tsx src/theme/motion.css src/theme/tokens-css.test.ts
git commit -m "feat(deploy): 状态标签全局 pill 化，部署三页玻璃化与硬编码色收编"
```

---

### Task 4 (P4): 应用管理 + 环境管理

**Files:**
- Modify: `src/pages/applications/ApplicationListPage.tsx`、`src/pages/applications/ApplicationDetail.tsx`
- Modify: `src/pages/Environments.tsx`

改造点（模式同 P3）：

1. ApplicationListPage：Card → PageHeader（"应用管理"/"应用清单、部署位置与生命周期"）+ GlassCard；「新建应用」→ GradientButton；`#bfbfbf`/`#888` → `colors.textTertiary`；环境/命名空间 Tag 的 `geekblue/purple` 预设保留（标识分组非状态）。
2. ApplicationDetail：读文件后做同模式收编（PageHeader + GlassCard 包信息区、硬编码色清理、数字 ud-mono），零逻辑改动。
3. Environments：Card → PageHeader（"环境管理"/"集群接入、审批策略与连通性"）+ GlassCard；「新建环境」→ GradientButton；状态列 `Tag green/default` → StatusPill（启用→success、停用→neutral）；在途 `Tag orange` → StatusPill warning；连通状态 Tag → StatusPill（正常→success、异常→error、未测试→neutral）；环境名 `geekblue` 与审批 `purple` 预设保留；连通性 Modal 内 success/error Tag 保留 antd 图标 Tag（Modal 内临时反馈）。

- [ ] 门禁 + 提交

```bash
git add src/pages/applications/ApplicationListPage.tsx src/pages/applications/ApplicationDetail.tsx src/pages/Environments.tsx
git commit -m "feat(app): 应用/环境页玻璃化，状态列 pill 化与文字色收编"
```

---

### Task 5 (P5): 构建记录 + 制品管理 + 流水线面板

**Files:**
- Modify: `src/pages/PipelineConsole.tsx`、`src/pages/Artifacts.tsx`
- Modify: `src/components/pipeline/PipelinePanel.tsx`（执行时先读，仅做色收编与容器化）

改造点：

1. PipelineConsole：两卡 → PageHeader（"构建记录"/"流水线触发、日志下钻与交付跳转"）+ GlassCard；筛选 Tag `blue/processing` → StatusPill；构建号/耗时列 `ud-mono`；「部署」ghost 保留（次级操作不抢主按钮渐变）。
2. Artifacts：Card → PageHeader（"制品管理"/"制品仓库与版本化交付物"）+ GlassCard；「新建仓库」→ GradientButton；文件大小/版本 `ud-mono`。
3. PipelinePanel：内联硬编码色扫描收编（grep `#52c41a|#ff4d4f|#1890ff|#fa8c16` 定位），阶段步骤色走 tone 语义；容器外层不重复包卡（页面已包）。

- [ ] 门禁 + 提交

```bash
git add src/pages/PipelineConsole.tsx src/pages/Artifacts.tsx src/components/pipeline
git commit -m "feat(pipeline): 流水线三页玻璃化，构建状态 pill 与等宽数据规范"
```

---

### Task 6 (P6): 系统设置

**Files:**
- Modify: `src/pages/settings/SettingsPage.tsx`
- Modify: `src/pages/settings/*.tsx`（仅内联色收编，grep 定位，逻辑零改动）

改造点：

1. SettingsPage：外壳 → PageHeader（"系统设置"/"通知、认证、流水线与访问控制"）+ GlassCard 包 Tabs；`?tab=` URL 事实源逻辑逐行保留。
2. 子页（Notification/LDAP/Jenkins/Credential/GitLab/Role/SWR/User/Takeover）：`grep -n "#[0-9a-fA-F]\{3,6\}\|rgba(0,0,0" src/pages/settings` 定位内联色 → tokens/CSS 变量；表单页主体由 AntdTheme 全局换肤，不逐页加壳。

- [ ] 门禁 + 提交

```bash
git add src/pages/settings
git commit -m "feat(settings): 设置页玻璃容器与子页内联色收编"
```

---

### Task 7 (P7): 收尾与 Minor 清单

**Files:**
- Modify: `src/pages/LoginPage.tsx`、`src/pages/NotFoundPage.tsx`
- Modify: `src/components/pod/pods-panel.css`、`src/pages/takeover/takeover.css`
- Modify: `src/theme/motion.css`、`src/theme/tokens-css.test.ts`

Minor 清单（终审记录）：

1. **LoginPage 内联色收编**：`#1E1B4B` → `var(--ud-text-primary)`；chips 内联样式（`rgba(255,255,255,.55)` 底/`rgba(255,255,255,.85)` 边/`#475569` 字）→ motion.css 新增 `.ud-chip` 工具类；玻璃卡 `rgba` 引用 `.ud-glass` 变量。逻辑零改动。
2. **404 aria-hidden**：装饰性渐变"404"数字加 `aria-hidden`（语义由 Result title/subTitle 承担）。
3. **pods-panel.css / takeover.css 收编**：文件内硬编码色（grep `#[0-9a-f]{3,6}`）→ `var(--ud-*)` 变量；布局类规则保留原文件。
4. **全局扫描**：`grep -rn "#52c41a\|#ff4d4f\|#1890ff\|#fa8c16\|#1677ff\|rgba(0,0,0" src --include="*.tsx"` 清零（ant 预设色字符串如 `color="purple"` 不在清理范围）。
5. **护栏测试**：tokens-css.test.ts 追加——motion.css 含 `.ud-chip`、`.ud-row-highlight`、`prefers-reduced-motion` 块。

验证（spec §8）：

- [ ] `npm run lint && npm test -- --run && npm run build` 全绿
- [ ] 浏览器核查（如可用 `npm run dev`）：1280/1440/1920/768 四档布局；`prefers-reduced-motion` 降级（动效静止、reveal 直接可见）；侧栏折叠偏好持久化

```bash
git add -A
git commit -m "feat(polish): P7 收尾——登录页色收编/404 aria-hidden/旧样式收编/护栏"
```

---

## Self-Review

- Spec 覆盖：§5 分期表 P2-P7 全覆盖；§3.4 富动效（滚动/stagger/流光/呼吸）落 P2；§6 旧 CSS 收编落 P7；§8 验收落 P7。P4 ApplicationDetail、P5 PipelinePanel 执行时按同模式细读处理。
- 占位符：无 TBD；P4/P5 两处"执行时先读"为现状未读文件的必要前置，改造模式已完整给出。
- 类型一致性：PillTone 五值与 StatusPill 现有定义一致；StatCard/GlassCard 扩展向后兼容现有测试。
