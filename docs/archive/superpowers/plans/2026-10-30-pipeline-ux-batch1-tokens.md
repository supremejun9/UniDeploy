# 流水线 UX 第 1 批：视觉底座（状态 token 与卡片规范）实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 流水线节点运行状态色与节点类型色收敛到 `src/theme/tokens.ts` 单一来源，三类节点卡片（CanvasNode/StageNode/RunNode）共享同一份卡片样式规范。

**Architecture:** 纯前端视觉收敛，无行为变化。`tokens.ts` 新增 `pipelineStatus`（七态色，含第 3 批甘特条要用的 approval 预留色）与 `pipelineNodeTypes`（七种节点类型色）；`dagMeta.ts` 的 `NODE_STATUS_STYLE` 与全部节点库 color 改为引用 token；新增 `nodeCardStyle.ts` 提供卡片外壳/图标徽标/连线手柄三个共享样式函数，三个节点组件消费。设计文档：`docs/superpowers/specs/2026-10-30-pipeline-ux-design.md`。

**Tech Stack:** React 18 + TypeScript + antd 5 + vitest（现仓库测试栈，无新增依赖）

**现状事实（已核实）：**
- `PipelineNodeRunStatus` 六态枚举：pending/running/success/failed/skipped/aborted（`types/pipeline.ts:133`）
- `NODE_STATUS_STYLE` 色值与 `tokens.colors` 语义色已一致，唯 `skipped` 与 `pending` 同为 `#71717A`（本批区分：skipped 改浅一档 `#94A3B8`）
- `StatusPill.tsx` 已引用 `tokens.colors`，无需改动
- `NODE_STATUS_STYLE` 消费方：`dagMeta.ts`、`RunNode.tsx`、`NodeLogDrawer.tsx`、`DagStatusEdge.tsx`（本批只改 dagMeta 定义处，消费方签名不变）
- 仓库提交风格：`feat(ui): 中文描述`

---

### Task 1: tokens.ts 新增流水线状态色与节点类型色

**Files:**
- Modify: `frontend/src/theme/tokens.ts`
- Test: `frontend/src/theme/tokens.test.ts`

- [ ] **Step 1: 写失败测试**

在 `frontend/src/theme/tokens.test.ts` 的 import 中加入 `pipelineNodeTypes, pipelineStatus`（加入现有 import 块），并在 `describe('tokens', ...)` 内追加：

```ts
  it('流水线状态色：合法 hex + softBg 合法 rgba', () => {
    const KEYS = ['pending', 'running', 'success', 'failed', 'skipped', 'aborted', 'approval'] as const
    for (const k of KEYS) {
      expect(pipelineStatus[k].color).toMatch(HEX)
      expect(pipelineStatus[k].softBg).toMatch(/^rgba\(/)
    }
  })

  it('流水线状态色：skipped 与 pending 视觉可区分', () => {
    expect(pipelineStatus.skipped.color).not.toBe(pipelineStatus.pending.color)
  })

  it('流水线状态色：关键取值锚定（与全局语义色同源）', () => {
    expect(pipelineStatus.running.color).toBe(colors.running)
    expect(pipelineStatus.success.color).toBe(colors.success)
    expect(pipelineStatus.failed.color).toBe(colors.error)
    expect(pipelineStatus.aborted.color).toBe(colors.warning)
    expect(pipelineStatus.pending.color).toBe(colors.neutral)
    expect(pipelineStatus.approval.color).toBe('#9333EA')
  })

  it('流水线节点类型色：合法 hex 且七种类型齐备', () => {
    const KEYS = ['shell', 'gitClone', 'buildkit', 'argocd', 'ssh', 'notify', 'approval'] as const
    for (const k of KEYS) {
      expect(pipelineNodeTypes[k]).toMatch(HEX)
    }
  })
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/theme/tokens.test.ts`
Expected: FAIL，报 `pipelineStatus`/`pipelineNodeTypes` 未导出（import 阶段语法错误也算 FAIL）

- [ ] **Step 3: 实现**

在 `frontend/src/theme/tokens.ts` 的 `export const terminal = {...}` 之后追加：

```ts
// ── 流水线模块 token（画布节点/运行视图/甘特时间线共用）──────────────

/** 节点运行状态视觉：主色 + 浅底色；skipped 用浅一档灰与 pending 区分 */
export const pipelineStatus = {
  pending: { color: '#71717A', softBg: 'rgba(113, 113, 122, 0.08)' },
  running: { color: '#2563EB', softBg: 'rgba(37, 99, 235, 0.05)' },
  success: { color: '#16A34A', softBg: 'rgba(22, 163, 74, 0.08)' },
  failed: { color: '#DC2626', softBg: 'rgba(220, 38, 38, 0.08)' },
  skipped: { color: '#94A3B8', softBg: 'rgba(148, 163, 184, 0.08)' },
  aborted: { color: '#D97706', softBg: 'rgba(217, 119, 6, 0.08)' },
  /** 预留：审批挂起高亮（甘特时间线/状态条用，与 approval 节点类型色呼应） */
  approval: { color: '#9333EA', softBg: 'rgba(147, 51, 234, 0.08)' },
} as const

export type PipelineStatusKey = keyof typeof pipelineStatus

/** 流水线节点类型主题色（节点库/画布卡片边框与图标） */
export const pipelineNodeTypes = {
  shell: '#2563EB',
  gitClone: '#0891B2',
  buildkit: '#7C3AED',
  argocd: '#16A34A',
  ssh: '#0D9488',
  notify: '#D97706',
  approval: '#9333EA',
} as const
```

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/theme/tokens.test.ts`
Expected: PASS（全部用例绿）

- [ ] **Step 5: 提交**

```bash
git add frontend/src/theme/tokens.ts frontend/src/theme/tokens.test.ts
git commit -m "feat(ui): 流水线状态色与节点类型色设计 token 底座"
```

---

### Task 2: dagMeta NODE_STATUS_STYLE 派生自 token

**Files:**
- Modify: `frontend/src/components/pipeline/dagMeta.ts`
- Test: `frontend/src/components/pipeline/dagMeta.test.ts`

- [ ] **Step 1: 写失败测试**

在 `frontend/src/components/pipeline/dagMeta.test.ts` 顶部 import 加入 `pipelineStatus`（from `'../../theme/tokens'`）与已有的 `NODE_STATUS_STYLE` 并列。找到现有 `NODE_STATUS_STYLE` 断言的 describe 块（约 141 行附近），在其后追加用例：

```ts
  it('状态样式色值全部派生自 pipelineStatus token', () => {
    const map: Record<string, keyof typeof pipelineStatus> = {
      pending: 'pending',
      running: 'running',
      success: 'success',
      failed: 'failed',
      skipped: 'skipped',
      aborted: 'aborted',
    }
    for (const [status, key] of Object.entries(map)) {
      expect(NODE_STATUS_STYLE[status as keyof typeof NODE_STATUS_STYLE].color).toBe(pipelineStatus[key].color)
      expect(NODE_STATUS_STYLE[status as keyof typeof NODE_STATUS_STYLE].softBg).toBe(pipelineStatus[key].softBg)
    }
  })

  it('skipped 与 pending 颜色可区分（浅一档灰）', () => {
    expect(NODE_STATUS_STYLE.skipped.color).not.toBe(NODE_STATUS_STYLE.pending.color)
  })
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/dagMeta.test.ts`
Expected: FAIL（`softBg` 属性不存在 / skipped 同色断言失败）

- [ ] **Step 3: 实现**

`frontend/src/components/pipeline/dagMeta.ts`：

1) 顶部 import 区加入：

```ts
import { pipelineStatus } from '../../theme/tokens'
```

2) 将现有 `NODE_STATUS_STYLE`（约 198-208 行）整体替换为：

```ts
/** 节点运行状态 → 画布节点视觉（颜色/浅底/文案/虚线），取值派生自设计 token */
export interface NodeStatusVisual {
  color: string
  /** 状态浅底色（运行中卡片背景、甘特条底衬） */
  softBg: string
  text: string
  dashed: boolean
  spinning: boolean
}

const statusVisual = (key: keyof typeof pipelineStatus): Pick<NodeStatusVisual, 'color' | 'softBg'> =>
  pipelineStatus[key]

export const NODE_STATUS_STYLE: Record<PipelineNodeRunStatus, NodeStatusVisual> = {
  pending: { ...statusVisual('pending'), text: '等待中', dashed: false, spinning: false },
  running: { ...statusVisual('running'), text: '运行中', dashed: false, spinning: true },
  success: { ...statusVisual('success'), text: '成功', dashed: false, spinning: false },
  failed: { ...statusVisual('failed'), text: '失败', dashed: false, spinning: false },
  skipped: { ...statusVisual('skipped'), text: '已跳过', dashed: true, spinning: false },
  aborted: { ...statusVisual('aborted'), text: '已中止', dashed: false, spinning: false },
}
```

- [ ] **Step 4: 跑 dagMeta 与消费方测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline`
Expected: PASS（RunNode/NodeLogDrawer/DagStatusEdge 只消费 color/text/dashed/spinning，签名兼容）

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/pipeline/dagMeta.ts frontend/src/components/pipeline/dagMeta.test.ts
git commit -m "refactor(ui): DAG 节点状态样式收敛至 pipelineStatus token，skipped 用浅灰与 pending 区分"
```

---

### Task 3: 节点类型色引用 token

**Files:**
- Modify: `frontend/src/components/pipeline/dagMeta.ts`
- Test: `frontend/src/components/pipeline/dagMeta.test.ts`

- [ ] **Step 1: 写失败测试**

在 `dagMeta.test.ts` 追加（import 需加 `pipelineNodeTypes`）：

```ts
  it('节点库与类型元数据的 color 全部来自 pipelineNodeTypes token', () => {
    const allowed = new Set(Object.values(pipelineNodeTypes))
    for (const meta of Object.values(NODE_TYPE_META)) {
      expect(allowed.has(meta.color as never)).toBe(true)
    }
    for (const group of PALETTE_GROUPS) {
      for (const item of group.items) {
        expect(allowed.has(item.color as never)).toBe(true)
      }
    }
  })
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/dagMeta.test.ts`
Expected: FAIL——现有硬编码色虽值相同但未引用 token 时测试同样通过；因此本用例先写「映射表锚定」版本更强，若直接 PASS 则跳过 Step 3 的失败验证直接实现并保留用例作回归护栏：

```ts
  it('节点类型色与 token 一一对应（锚定映射）', () => {
    expect(NODE_TYPE_META.shell.color).toBe(pipelineNodeTypes.shell)
    expect(NODE_TYPE_META.git_clone.color).toBe(pipelineNodeTypes.gitClone)
    expect(NODE_TYPE_META.buildkit.color).toBe(pipelineNodeTypes.buildkit)
    expect(NODE_TYPE_META.argocd_deploy.color).toBe(pipelineNodeTypes.argocd)
    expect(NODE_TYPE_META.ssh_deploy.color).toBe(pipelineNodeTypes.ssh)
    expect(NODE_TYPE_META.notify.color).toBe(pipelineNodeTypes.notify)
    expect(NODE_TYPE_META.approval.color).toBe(pipelineNodeTypes.approval)
  })
```

- [ ] **Step 3: 实现**

`dagMeta.ts` 顶部 import 加 `pipelineNodeTypes`，然后将文件内所有硬编码类型色替换为 token 引用（共 7 处 NODE_TYPE_META + 11 处 PALETTE_GROUPS item）：

- `#2563EB` → `pipelineNodeTypes.shell`（shell 卡片与 item）
- `#0891B2` → `pipelineNodeTypes.gitClone`（git_clone、unit-test）
- `#7C3AED` → `pipelineNodeTypes.buildkit`（buildkit、lint）
- `#16A34A` → `pipelineNodeTypes.argocd`（argocd_deploy）
- `#0D9488` → `pipelineNodeTypes.ssh`（ssh_deploy）
- `#D97706` → `pipelineNodeTypes.notify`（notify、webhook-curl）
- `#9333EA` → `pipelineNodeTypes.approval`（approval）

替换后在仓库确认无残留：`grep -n "#2563EB\|#0891B2\|#7C3AED\|#16A34A\|#0D9488\|#D97706\|#9333EA" src/components/pipeline/dagMeta.ts`，Expected: 无输出。

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline/dagMeta.test.ts`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/pipeline/dagMeta.ts frontend/src/components/pipeline/dagMeta.test.ts
git commit -m "refactor(ui): DAG 节点类型色收敛至 pipelineNodeTypes token"
```

---

### Task 4: nodeCardStyle 共享卡片样式 + 三组件消费

**Files:**
- Create: `frontend/src/components/pipeline/nodeCardStyle.ts`
- Create: `frontend/src/components/pipeline/nodeCardStyle.test.ts`
- Modify: `frontend/src/components/pipeline/editor/CanvasNode.tsx`
- Modify: `frontend/src/components/pipeline/view/RunNode.tsx`
- Modify: `frontend/src/components/pipeline/editor/StageNode.tsx`

- [ ] **Step 1: 写失败测试（新文件 nodeCardStyle.test.ts）**

```ts
import { describe, expect, it } from 'vitest'
import { NODE_CARD_RADIUS, dagHandleStyle, nodeCardShell, nodeIconBadge } from './nodeCardStyle'

describe('nodeCardStyle', () => {
  it('卡片外壳：默认色边 + 中性阴影，选中时类型色加粗 + 光环', () => {
    const base = nodeCardShell('#2563EB', false)
    expect(base.borderRadius).toBe(NODE_CARD_RADIUS)
    expect(base.border).toBe('1.5px solid #2563EB55')
    expect(base.boxShadow).not.toContain('#2563EB22')

    const selected = nodeCardShell('#2563EB', true)
    expect(selected.border).toBe('1.5px solid #2563EB')
    expect(selected.boxShadow).toContain('#2563EB22')
  })

  it('卡片外壳：dashed 变体（skipped 灰虚线）', () => {
    expect(nodeCardShell('#94A3B8', false, { dashed: true }).border).toBe('1.5px dashed #94A3B899')
  })

  it('卡片外壳：mutedBorder 覆盖默认边色（编辑器默认灰边观感保持）', () => {
    expect(nodeCardShell('#2563EB', false, { mutedBorder: 'rgba(0,0,0,0.10)' }).border).toBe(
      '1.5px solid rgba(0,0,0,0.10)',
    )
  })

  it('图标徽标：30px 圆角方块，色底 14 透明档', () => {
    const badge = nodeIconBadge('#16A34A')
    expect(badge).toMatchObject({ width: 30, height: 30, borderRadius: 8, color: '#16A34A' })
    expect(badge.background).toBe('#16A34A14')
  })

  it('连线手柄：12px 白边圆点', () => {
    expect(dagHandleStyle('#DC2626')).toMatchObject({
      width: 12,
      height: 12,
      background: '#DC2626',
      border: '2px solid #fff',
      zIndex: 10,
    })
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/nodeCardStyle.test.ts`
Expected: FAIL（模块不存在）

- [ ] **Step 3: 实现 nodeCardStyle.ts**

```ts
import type { CSSProperties } from 'react'

/**
 * 三类节点卡片共享视觉规范（底座批收敛，避免 CanvasNode/RunNode/StageNode 三处手写漂移）。
 * 取值沿用既有观感：圆角 12、轻投影、选中 3px 光环、图标徽标 30px。
 */
export const NODE_CARD_RADIUS = 12
export const NODE_ICON_SIZE = 30

export interface NodeCardShellOptions {
  /** 虚线边（skipped 灰虚线态） */
  dashed?: boolean
  /** 默认（未选中）边色覆盖；编辑器卡片保持中性灰边时传入 */
  mutedBorder?: string
  /** 背景覆盖（运行中卡片用状态浅底色） */
  background?: string
}

export function nodeCardShell(color: string, selected: boolean, opts?: NodeCardShellOptions): CSSProperties {
  const borderColor = opts?.mutedBorder ?? `${color}55`
  const border = opts?.dashed ? `1.5px dashed ${color}99` : `1.5px solid ${selected ? color : borderColor}`
  return {
    borderRadius: NODE_CARD_RADIUS,
    border,
    boxShadow: selected ? `0 0 0 3px ${color}22` : '0 3px 16px rgba(0, 0, 0, 0.05)',
    background: opts?.background ?? 'rgba(255, 255, 255, 0.94)',
    backdropFilter: 'blur(6px)',
  }
}

export function nodeIconBadge(color: string): CSSProperties {
  return {
    width: NODE_ICON_SIZE,
    height: NODE_ICON_SIZE,
    borderRadius: 8,
    background: `${color}14`,
    color,
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'center',
    fontSize: 15,
    flexShrink: 0,
  }
}

export function dagHandleStyle(color: string): CSSProperties {
  return {
    width: 12,
    height: 12,
    background: color,
    border: '2px solid #fff',
    boxShadow: '0 1px 4px rgba(0, 0, 0, 0.3)',
    zIndex: 10,
  }
}
```

- [ ] **Step 4: CanvasNode 消费**

`frontend/src/components/pipeline/editor/CanvasNode.tsx`：
1) 删除本地 `handleStyle` 函数（9-16 行），import 改为：

```ts
import { NODE_HEIGHT, NODE_WIDTH, metaOfNode, nodeSummary } from '../dagMeta'
import { dagHandleStyle, nodeCardShell, nodeIconBadge } from '../nodeCardStyle'
```

2) 根卡片 style 中删除这五个字面量属性（borderRadius/border/boxShadow/background/backdropFilter），改为展开（保留其余布局属性 position/width/height/display/flexDirection/justifyContent/gap/padding/cursor）：

```tsx
    <div
      data-testid="dag-editor-node"
      className={selected ? 'dag-node selected' : 'dag-node'}
      style={{
        ...nodeCardShell(meta.color, selected, { mutedBorder: 'rgba(0,0,0,0.10)' }),
        position: 'relative',
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        display: 'flex',
        flexDirection: 'column',
        justifyContent: 'center',
        gap: 2,
        padding: '6px 12px',
        cursor: 'grab',
      }}
    >
```

3) 图标徽标 span 的 style 字面量替换为 `style={nodeIconBadge(meta.color)}`；两处 `<Handle ... style={handleStyle(meta.color)} />` 改 `style={dagHandleStyle(meta.color)}`。

- [ ] **Step 5: RunNode 消费**

`frontend/src/components/pipeline/view/RunNode.tsx`：
1) 删除本地 `handleStyle`，import 加入：

```ts
import { dagHandleStyle, nodeCardShell, nodeIconBadge } from '../nodeCardStyle'
```

2) 根卡片 style 替换为（注意 running 背景由 `${status.color}0D` 改用 token 的 softBg，视觉等价）：

```tsx
    <div
      data-testid="dag-run-node"
      data-status={data.status}
      style={{
        ...nodeCardShell(status.color, selected, {
          dashed: status.dashed,
          background: data.status === 'running' ? status.softBg : undefined,
        }),
        position: 'relative',
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        display: 'flex',
        alignItems: 'center',
        gap: 10,
        padding: '0 12px',
        cursor: 'pointer',
        transition: 'border-color 150ms ease, background 150ms ease',
        overflow: 'hidden',
      }}
    >
```

3) 图标徽标 span 改 `style={nodeIconBadge(status.color)}`；两处 Handle 改 `style={dagHandleStyle(status.color)}`。

- [ ] **Step 6: StageNode 圆角对齐**

`frontend/src/components/pipeline/editor/StageNode.tsx`：泳道列容器 `borderRadius: 14` → `borderRadius: NODE_CARD_RADIUS`（import `NODE_CARD_RADIUS` from `'../nodeCardStyle'`）；「添加节点」占位框 `borderRadius: 10` → `borderRadius: 8`。仅这两处数值，其余容器观感不动。

- [ ] **Step 7: 跑流水线模块测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline`
Expected: PASS（既有 PipelineEditor/RunNode 等组件测试不依赖被删除的本地 handleStyle）

- [ ] **Step 8: 提交**

```bash
git add frontend/src/components/pipeline/nodeCardStyle.ts frontend/src/components/pipeline/nodeCardStyle.test.ts frontend/src/components/pipeline/editor/CanvasNode.tsx frontend/src/components/pipeline/view/RunNode.tsx frontend/src/components/pipeline/editor/StageNode.tsx
git commit -m "refactor(ui): 三类节点卡片共享 nodeCardStyle 规范，消除三处手写样式漂移"
```

---

### Task 5: 第 1 批全量验证

**Files:** 无新改动（纯验证；发现问题回对应任务修复后重跑）

- [ ] **Step 1: 流水线模块 + 主题测试**

Run: `cd frontend && npx vitest run src/components/pipeline src/theme`
Expected: 全部 PASS

- [ ] **Step 2: 全局回归（StatusTag/StatusPill 未动，防意外耦合）**

Run: `cd frontend && npx vitest run`
Expected: 全部 PASS（当前基线 354 用例 + 本批新增）

- [ ] **Step 3: 类型与规范检查**

Run: `cd frontend && npx tsc --noEmit && npx eslint src/theme/tokens.ts src/theme/tokens.test.ts src/components/pipeline/dagMeta.ts src/components/pipeline/dagMeta.test.ts src/components/pipeline/nodeCardStyle.ts src/components/pipeline/nodeCardStyle.test.ts src/components/pipeline/editor/CanvasNode.tsx src/components/pipeline/view/RunNode.tsx src/components/pipeline/editor/StageNode.tsx`
Expected: tsc 无错误；eslint 0 error

- [ ] **Step 4: 残留硬编码扫尾**

Run: `cd frontend && grep -rn "#71717A\|#94A3B8" src/components/pipeline --include="*.tsx" --include="*.ts" | grep -v test | grep -v node_modules`
Expected: 仅允许存在于注释或无（状态灰收敛后画布代码不再直引灰色 hex；`#94A3B8` 在 CanvasNode 快捷钮/addBtnBase 属中性 UI 灰非状态色，允许保留——如出现于状态相关代码则回改）

---

## 自审记录

- **Spec 覆盖**：spec 第 1 批四点——pipelineStatus token（Task 1/2）、dagMeta 类型色引用（Task 3）、StatusTag 统一映射（现状已走 tokens.colors，经核实无需改动，计划头注明）、卡片规范收敛（Task 4）。无缺口。
- **占位符**：无 TBD/TODO；所有代码步骤含完整代码。
- **类型一致性**：`NodeStatusVisual.softBg` 在 Task 2 定义、Task 4 的 RunNode `status.softBg` 消费；`nodeCardShell(color, selected, opts)` 签名与 Task 4 两处调用一致；`NODE_CARD_RADIUS` 导出与 StageNode/测试引用一致。
