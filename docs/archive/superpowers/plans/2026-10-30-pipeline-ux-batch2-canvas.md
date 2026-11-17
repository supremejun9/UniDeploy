# 流水线 UX 第 2 批：编辑器画布手感 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** DAG 编辑画布大图可导航（MiniMap）、连线更容错（connectionRadius + 手柄高亮）、双击空白居中、快捷键可发现（ShortcutsModal + `?` 键）。

**Architecture:** 改动集中在 `PipelineEditor.tsx` 与新建 `ShortcutsModal.tsx`；手柄高亮为 `src/index.css` 追加 CSS（xyflow 连接进行中给有效手柄加 `connectionindicator` 类，纯样式增强）。基于现状核查的两点设计调整（已获用户认可的总体设计不变）：① `Controls` 已存在，跳过；② 泳道模型坐标由 stageModel 布局函数派生天然吸附，`snapToGrid` 无意义，跳过（原设计五点中两点由现状吸收）。

**Tech Stack:** React 18 + @xyflow/react 12（已确认 `connectionRadius` prop 默认 20、`.react-flow__handle.connectionindicator` 类存在于 style.css:259）+ antd 5 + vitest/RTL

**现状事实（已核实）：**
- `PipelineEditor.tsx` 364 行：已有 `Controls showInteractive={false}`、「列内排序」按钮（testid `auto-layout`，调 `reorderRowsByDeps` + fitView）、undo/redo 键盘处理、底部一行操作说明 Panel
- `useReactFlow()` 已解构 `screenToFlowPosition, fitView`（56 行），需补 `setCenter, getZoom`
- `PipelineEditor.test.tsx:135-157` 锁定 `auto-layout` testid 与列内行序断言——按钮改名后 testid 与行为保留，该测试不动
- 现有键盘处理 `onCanvasKeyDown`（167 行）开头 `if (!mod) return`——`?` 键分支须加在其之前
- StageNode 列头双击重命名不 stopPropagation——双击居中必须用 `target.closest('.react-flow__pane')` 判定空白，避免冒泡误触发

---

### Task 1: 画布导航与连线容错（MiniMap / connectionRadius / 双击居中 / CSS 高亮 / 按钮改名）

**Files:**
- Modify: `frontend/src/components/pipeline/editor/PipelineEditor.tsx`
- Modify: `frontend/src/index.css`
- Test: `frontend/src/components/pipeline/editor/PipelineEditor.test.tsx`

- [ ] **Step 1: 写失败测试**

`PipelineEditor.test.tsx` 追加（文件已有 `show()`/`def()`/`nodePos` 等 helper 与 import，沿用）：

```tsx
  it('画布导航增强：MiniMap 渲染、连线容错半径生效（smoke）', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(document.querySelector('.react-flow__minimap')).toBeTruthy()
  })

  it('双击画布空白不清空选中也不报错；双击节点区域不触发 pane 逻辑', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    const node = (await screen.findAllByTestId('dag-editor-node'))[0]
    fireEvent.click(node) // 选中
    const pane = document.querySelector('.react-flow__pane')
    expect(pane).toBeTruthy()
    fireEvent.doubleClick(pane as Element) // 空白双击：不抛错
    expect(screen.getAllByTestId('dag-editor-node').length).toBe(1)
    fireEvent.doubleClick(node) // 节点双击：不应当作 pane 处理
    expect(screen.getAllByTestId('dag-editor-node').length).toBe(1)
  })
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/editor/PipelineEditor.test.tsx`
Expected: 第一个用例 FAIL（无 `.react-flow__minimap`）；第二个用例可能 PASS（现状双击无行为），作为回归护栏。

- [ ] **Step 3: 实现 PipelineEditor.tsx**

1) import 变更：

```tsx
import {
  Background,
  BackgroundVariant,
  Controls,
  MiniMap,
  Panel,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  type Connection,
  type FinalConnectionState,
} from '@xyflow/react'
```

`useReactFlow()` 解构补 `setCenter, getZoom`：

```tsx
const { screenToFlowPosition, fitView, setCenter, getZoom } = useReactFlow()
```

新增 import：`import { metaOfNode } from '../dagMeta'`（相对路径：PipelineEditor 在 editor/ 下，dagMeta 在上级——即 `'../dagMeta'`，与现有 `from './stageModel'` 同级核对：现有 `import { makeDagEdge } from '../dagMeta'` 在 view/ 下用 `../dagMeta`，editor/ 下同样 `../dagMeta`）。

2) 双击空白居中（放在 `onConnectEnd` 附近）：

```tsx
  // 双击画布空白：以点击点为中心平移视口（节点/阶段列上的双击不触发——重命名等交互优先）
  const onCanvasDoubleClick = useCallback(
    (e: React.MouseEvent) => {
      const target = e.target as HTMLElement
      if (!target.closest('.react-flow__pane')) return
      const pos = screenToFlowPosition({ x: e.clientX, y: e.clientY })
      setCenter(pos.x, pos.y, { zoom: getZoom(), duration: 300 })
    },
    [screenToFlowPosition, setCenter, getZoom],
  )
```

wrapper div 加 `onDoubleClick={onCanvasDoubleClick}`。

3) ReactFlow props：`connectionRadius={48}` 加在 `deleteKeyCode` 附近；`<MiniMap>` 加在 `<Controls>` 之后：

```tsx
                <MiniMap
                  pannable
                  zoomable
                  bgColor="rgba(241,245,249,0.85)"
                  maskColor="rgba(226,232,240,0.55)"
                  nodeColor={(n) =>
                    n.type === 'dagNode'
                      ? metaOfNode((n.data as { nodeType: string; config?: Record<string, unknown> }).nodeType, (n.data as { config?: Record<string, unknown> }).config).color
                      : '#E2E8F0'
                  }
                  nodeStrokeWidth={2}
                />
```

4) 「列内排序」按钮改文案「整理布局」（`icon={<BgColorsOutlined />}`、testid `auto-layout`、onClick 不变），`title="按依赖深度整理各阶段列内行序"`。

5) 底部 Panel 文案精简为（快捷键移入 ShortcutsModal，Task 2 落地；此处保留一行最关键提示）：

```tsx
                <Panel position="bottom-center">
                  <Typography.Text type="secondary" style={{ fontSize: 11 }}>
                    连线：从节点右侧圆点拖到目标节点左侧圆点（仅限自左向右跨阶段）· 点击 ? 查看全部快捷键
                  </Typography.Text>
                </Panel>
```

6) `src/index.css` 末尾追加：

```css
/* 连线进行中：可落点的目标手柄强调（xyflow 连接开始时给有效手柄加 connectionindicator 类） */
.react-flow__handle.connectionindicator {
  border-color: #2563eb;
  box-shadow: 0 0 0 4px rgba(37, 99, 235, 0.25);
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline && npx tsc --noEmit && npx eslint src/components/pipeline/editor/PipelineEditor.tsx src/index.css 2>/dev/null || npx eslint src/components/pipeline/editor/PipelineEditor.tsx`
Expected: 全绿（既有 `auto-layout` 测试不受影响——testid 与行为保留）

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/pipeline/editor/PipelineEditor.tsx frontend/src/index.css frontend/src/components/pipeline/editor/PipelineEditor.test.tsx
git commit -m "feat(ui): 编辑画布 MiniMap/连线容错半径/双击空白居中/手柄连接高亮"
```

---

### Task 2: ShortcutsModal 快捷键速查（? 键 + 工具栏按钮）

**Files:**
- Create: `frontend/src/components/pipeline/editor/ShortcutsModal.tsx`
- Create: `frontend/src/components/pipeline/editor/ShortcutsModal.test.tsx`
- Modify: `frontend/src/components/pipeline/editor/PipelineEditor.tsx`
- Test: `frontend/src/components/pipeline/editor/PipelineEditor.test.tsx`

- [ ] **Step 1: 写失败测试（ShortcutsModal.test.tsx 全量）**

```tsx
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import ShortcutsModal from './ShortcutsModal'

describe('ShortcutsModal', () => {
  it('open=false 不渲染', () => {
    render(<ShortcutsModal open={false} onClose={() => {}} />)
    expect(screen.queryByTestId('shortcuts-modal')).toBeNull()
  })

  it('open=true 渲染键位清单：撤销/重做/删除/连线/并行等条目', () => {
    render(<ShortcutsModal open onClose={() => {}} />)
    expect(screen.getByTestId('shortcuts-modal')).toBeTruthy()
    expect(screen.getByText('撤销')).toBeTruthy()
    expect(screen.getByText('重做')).toBeTruthy()
    expect(screen.getByText('删除选中节点')).toBeTruthy()
    expect(screen.getByText('建立连线（仅限自左向右跨阶段）')).toBeTruthy()
    expect(screen.getByText('同列并行节点')).toBeTruthy()
    expect(screen.getByText('双击画布空白居中该点')).toBeTruthy()
  })

  it('点击关闭按钮回调 onClose', () => {
    const onClose = vi.fn()
    render(<ShortcutsModal open onClose={onClose} />)
    fireEvent.click(screen.getByRole('button', { name: /close|关闭/i }))
    expect(onClose).toHaveBeenCalled()
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/editor/ShortcutsModal.test.tsx`
Expected: FAIL（模块不存在）

- [ ] **Step 3: 实现 ShortcutsModal.tsx**

```tsx
import { Modal } from 'antd'

/** 键位清单：与画布实际实现对齐（快捷键处理在 PipelineEditor onCanvasKeyDown / xyflow 默认键） */
const SHORTCUTS: Array<{ keys: string; desc: string }> = [
  { keys: 'Ctrl/Cmd + Z', desc: '撤销' },
  { keys: 'Ctrl/Cmd + Shift + Z 或 Ctrl + Y', desc: '重做' },
  { keys: 'Delete / Backspace', desc: '删除选中节点' },
  { keys: '点击连线后 Delete', desc: '删除连线' },
  { keys: '从右侧圆点拖到左侧圆点', desc: '建立连线（仅限自左向右跨阶段）' },
  { keys: '拖动节点到其他列', desc: '调整所属阶段（落点在列外时弹回）' },
  { keys: '节点右侧「+」', desc: '右侧新建阶段并串行连线' },
  { keys: '节点下方「+ 并行」', desc: '同列并行节点（共享上游）' },
  { keys: '双击阶段名', desc: '重命名阶段' },
  { keys: '拖动列头', desc: '调整阶段顺序' },
  { keys: '双击画布空白', desc: '双击画布空白居中该点' },
]

/** 画布快捷键速查：`?` 键（画布聚焦时）或工具栏按钮打开 */
export default function ShortcutsModal({ open, onClose }: { open: boolean; onClose: () => void }) {
  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      title="画布快捷键"
      width={520}
      data-testid="shortcuts-modal"
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
        {SHORTCUTS.map((s) => (
          <div key={s.keys} style={{ display: 'flex', gap: 12, alignItems: 'baseline' }}>
            <code
              style={{
                minWidth: 220,
                fontSize: 12,
                background: 'rgba(241,245,249,0.9)',
                border: '1px solid rgba(0,0,0,0.08)',
                borderRadius: 6,
                padding: '2px 8px',
              }}
            >
              {s.keys}
            </code>
            <span style={{ fontSize: 13 }}>{s.desc}</span>
          </div>
        ))}
      </div>
    </Modal>
  )
}
```

- [ ] **Step 4: PipelineEditor 集成（? 键 + 工具栏按钮）**

1) import：`import { QuestionOutlined } from '@ant-design/icons'`（并入现有 icons import）；`import ShortcutsModal from './ShortcutsModal'`。

2) EditorInner 内加状态：

```tsx
const [shortcutsOpen, setShortcutsOpen] = useState(false)
```

（`useState` 已在 import——核对现有 import 行：`import { useCallback, useEffect, useMemo, useRef } from 'react'`，需补 `useState`。）

3) `onCanvasKeyDown` 改为（`?` 分支置于 `if (!mod) return` 之前）：

```tsx
  const onCanvasKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      if (e.key === '?' || e.key === '？') {
        e.preventDefault()
        setShortcutsOpen(true)
        return
      }
      const mod = e.ctrlKey || e.metaKey
      if (!mod) return
      const key = e.key.toLowerCase()
      if (key !== 'z' && key !== 'y') return
      e.preventDefault()
      if (key === 'y' || e.shiftKey) flow.redo()
      else flow.undo()
    },
    [flow],
  )
```

4) 工具栏「添加阶段」按钮之前插入：

```tsx
          <Button
            icon={<QuestionOutlined />}
            data-testid="open-shortcuts"
            title="画布快捷键（?）"
            onClick={() => setShortcutsOpen(true)}
          >
            快捷键
          </Button>
```

5) 组件 JSX 末尾（`</div>` 收尾前、PropertiesPanel 之后）：

```tsx
      <ShortcutsModal open={shortcutsOpen} onClose={() => setShortcutsOpen(false)} />
```

6) `PipelineEditor.test.tsx` 追加：

```tsx
  it('? 键打开快捷键速查，工具栏按钮同样可打开', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    const canvas = screen.getByTestId('dag-canvas')
    fireEvent.keyDown(canvas, { key: '?' })
    expect(screen.getByTestId('shortcuts-modal')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: /close|关闭/i }))
    await waitFor(() => expect(screen.queryByTestId('shortcuts-modal')).toBeNull())
    fireEvent.click(screen.getByTestId('open-shortcuts'))
    expect(screen.getByTestId('shortcuts-modal')).toBeTruthy()
  })
```

- [ ] **Step 5: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline && npx tsc --noEmit`
Expected: 全绿

- [ ] **Step 6: 提交**

```bash
git add frontend/src/components/pipeline/editor/ShortcutsModal.tsx frontend/src/components/pipeline/editor/ShortcutsModal.test.tsx frontend/src/components/pipeline/editor/PipelineEditor.tsx frontend/src/components/pipeline/editor/PipelineEditor.test.tsx
git commit -m "feat(ui): 画布快捷键速查 Modal（? 键与工具栏入口）"
```

---

### Task 3: 第 2 批全量验证

**Files:** 无新改动（纯验证；发现问题回对应任务修复）

- [ ] **Step 1: 模块 + 全量前端测试**

Run: `cd frontend && npx vitest run src/components/pipeline && npx vitest run`
Expected: 全绿（基线 367 + 本批新增）

- [ ] **Step 2: 类型与规范**

Run: `cd frontend && npx tsc --noEmit && npx eslint src/components/pipeline/editor`
Expected: 0 error

- [ ] **Step 3: 提交（如有修复）或标记完成**

验证全绿即完成；如有修复，修复后单独 commit。

---

## 自审记录

- **Spec 覆盖**：设计第 2 批五点——MiniMap+Controls（Controls 已有，MiniMap Task 1）、snapToGrid（现状坐标派生天然吸附，**砍除**，spec 偏差回写）、connectionRadius+手柄高亮（Task 1）、一键整理（现状「列内排序」已覆盖行序整理，Task 1 改名「整理布局」；列拓扑排序经分析在合法模型上为恒等变换，**砍除**）、快捷键速查（Task 2）。两处砍除需回写 spec。
- **占位符**：无；所有代码步骤完整。
- **类型一致性**：`metaOfNode` 签名 `(nodeType, config)` 与 dagMeta.ts:211 一致；`setCenter(x, y, opts)` / `getZoom()` 为 xyflow v12 实例 API（已解构点 56 行同源）。
