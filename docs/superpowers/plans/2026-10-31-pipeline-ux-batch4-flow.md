# 流水线 UX 第 4 批：端到端流程 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 压缩「创建→编排→触发→看结果→重试」链路：空画布引导、保存警告点击定位、编排页直触运行、运行页回跳编排、失败提示条内嵌重试。

**Architecture:** 改动集中在 `PipelineEditor.tsx`（空态/警告定位/触发按钮/查看最近运行）、`PipelineRunView.tsx`（查看编排入口 + 失败提示条）、`PipelineDagRunPage.tsx`。复用已有 `EmptyState`、`listPipelineRuns({pipeline_id})`、`triggerPipelineBuild`、`retryPipelineRun`。

**Tech Stack:** React 18 + antd 5 + react-router 6 + vitest/RTL（无新增依赖）

**现状事实（已核实）：**
- 触发链路：DAG 触发参数基底 = `pipeline.variables`（pipeline_service.go:522-529），空参数触发合法；编排未配节点/成环/幽灵依赖在后端报 400（:514-520），前端 `extractErrorMessage` 展示
- `listPipelineRuns({ pipeline_id, page_size })` 支持按流水线过滤（api/pipelines.ts:73）
- 后端 warning 文本格式固定：`节点 %s 引用了不可达变量 ${%s}（可来自：…）`（pipeline_dag_nodes.go:149-150），节点名可正则提取
- 现状空态吸收：PipelinePanel 构建记录空态已有引导文案「暂无构建记录，选择上方应用触发第一次构建」（PipelinePanel.tsx:254）——设计「流水线列表空态引导」砍除（回写 spec）
- `fitView({ nodes: [{ id }], duration, maxZoom })` 为 xyflow v12 官方 API，可定位单节点（避免手动算绝对坐标）
- 路由：编辑页 `/pipelines/dag/:pipelineId/edit`、运行页 `/pipelines/dag-runs/:runId`（router/index.tsx:44,49）
- PipelineRunView 已有 canRetry 按钮（标题行，testid `run-retry`）——第 4 点是「迁移到提示条」而非新增

---

### Task 1: 空画布引导（EmptyState 覆盖层）

**Files:**
- Modify: `frontend/src/components/pipeline/editor/PipelineEditor.tsx`
- Test: `frontend/src/components/pipeline/editor/PipelineEditor.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
  it('空编排画布显示拖入引导且不阻断交互层', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([])
    show()
    await screen.findByTestId('dag-canvas')
    expect(screen.getByTestId('canvas-empty-guide')).toBeTruthy()
    expect(screen.getByText(/从左侧面板拖入第一个节点/)).toBeTruthy()
  })

  it('非空编排不显示引导', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    show()
    await screen.findAllByTestId('dag-editor-node')
    expect(screen.queryByTestId('canvas-empty-guide')).toBeNull()
  })
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/editor/PipelineEditor.test.tsx`
Expected: 第一用例 FAIL（无 testid）；第二用例护栏 PASS

- [ ] **Step 3: 实现**

`PipelineEditor.tsx`：import `EmptyState from '../../EmptyState'`（核对相对路径：editor/ → components 根）。画布条件渲染处（`defsQuery.isLoading ? … : <StagedFlowProvider>…`）改包裹：

```tsx
            <StagedFlowProvider value={flow}>
              <div style={{ position: 'relative', height: '100%' }}>
                {stages.length === 0 && (
                  <div
                    data-testid="canvas-empty-guide"
                    style={{ position: 'absolute', inset: 0, display: 'flex', alignItems: 'center', justifyContent: 'center', pointerEvents: 'none', zIndex: 5 }}
                  >
                    <EmptyState description="从左侧面板拖入第一个节点，或在「添加阶段」后于阶段列内添加节点" />
                  </div>
                )}
                <ReactFlow …原样…>
```

（`stages` 已在作用域：`const { stages, nodes } = flow.model`。覆盖层 `pointerEvents: 'none'` 保证拖拽/双击仍落画布。EmptyState 的外层 padding 在绝对定位容器中可接受。）

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline && npx tsc --noEmit`
Expected: 全绿（既有用例均有节点数据，不受覆盖层影响）

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/pipeline/editor/PipelineEditor.tsx frontend/src/components/pipeline/editor/PipelineEditor.test.tsx
git commit -m "feat(ui): 空编排画布拖入引导（不阻断交互层）"
```

---

### Task 2: 保存警告条与点击定位

**Files:**
- Modify: `frontend/src/components/pipeline/editor/PipelineEditor.tsx`
- Test: `frontend/src/components/pipeline/editor/PipelineEditor.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
  it('保存 warnings 聚合为警告条：逐条列出并可点击定位到节点', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([
      def({ node_name: 'a-1', config: { stage_name: '构建' }, position_x: 0, position_y: 40 }),
    ])
    vi.mocked(savePipelineNodes).mockResolvedValue({
      nodes: [],
      updated_at: 'ver-9',
      warnings: ['节点 a-1 引用了不可达变量 ${GHOST}（可来自：全局变量、触发参数、上游节点产出）'],
    })
    show()
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('save-pipeline'))
    const confirm = await screen.findByText('以画布当前内容全量保存编排？')
    expect(confirm).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: /确 *定|保 *存|OK/i }))
    const warningBar = await screen.findByTestId('save-warnings')
    expect(warningBar.textContent).toContain('${GHOST}')
    fireEvent.click(screen.getByTestId('warning-locate-a-1'))
    // 定位后节点仍渲染（fitView 行为 jsdom 不可观测，断言无异常 + 节点选中态可后续人工验证）
    expect(screen.getAllByTestId('dag-editor-node').length).toBeGreaterThan(0)
  })
```

（如既有保存测试已有「确认 Popconfirm」helper 写法，复用其模式——先 Read 测试文件现有保存用例的确认步骤。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/editor/PipelineEditor.test.tsx`
Expected: FAIL（无 save-warnings testid）

- [ ] **Step 3: 实现**

`PipelineEditor.tsx`：

1) 状态与解析：

```tsx
  // 保存返回的变量引用警告：逐条可点击定位（后端文本格式：节点 %s 引用了不可达变量 ${%s}…）
  const [saveWarnings, setSaveWarnings] = useState<string[]>([])
  const extractNodeFromWarning = useCallback((w: string): string | null => {
    const m = /节点 (\S+?) 引用了不可达变量/.exec(w)
    return m ? m[1] : null
  }, [])
```

2) focusNode（定位单节点，xyflow fitView 支持 nodes 过滤）：

```tsx
  const focusNode = useCallback(
    (nodeName: string) => {
      flow.select(nodeName)
      void fitView({ nodes: [{ id: nodeName }], duration: 300, maxZoom: 1.2, padding: 0.4 })
    },
    [flow, fitView],
  )
```

3) `saveMutation.onSuccess`：`for (const w of result.warnings ?? []) messageApi.warning(w)` 替换为：

```tsx
      setSaveWarnings(result.warnings ?? [])
      if ((result.warnings ?? []).length > 0) {
        messageApi.warning(`编排已保存，存在 ${result.warnings.length} 条变量引用警告，可在保存按钮下方逐条定位`)
      } else {
        messageApi.success('编排已保存')
      }
```

（保留空阶段提示与 savedVersion 逻辑。）

4) 工具栏 Space 之后、画布 div 之前插入警告条（有内容才渲染）：

```tsx
      {saveWarnings.length > 0 && (
        <Alert
          type="warning"
          showIcon
          closable
          data-testid="save-warnings"
          message="变量引用警告：以下引用在编排内不可达，运行时将解析为空"
          description={
            <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
              {saveWarnings.map((w, i) => {
                const nodeName = extractNodeFromWarning(w)
                return (
                  <div key={i} style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <span style={{ fontSize: 12 }}>{w}</span>
                    {nodeName && (
                      <Button
                        type="link"
                        size="small"
                        data-testid={`warning-locate-${nodeName}`}
                        style={{ padding: 0, height: 'auto' }}
                        onClick={() => focusNode(nodeName)}
                      >
                        定位节点
                      </Button>
                    )}
                  </div>
                )
              })}
            </div>
          }
        />
      )}
```

（import `Alert` 并入 antd import。关闭后再次保存会重新出现——`closable` 只影响本地显示，`setSaveWarnings` 在下次保存时重置，可接受。）

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline && npx tsc --noEmit`
Expected: 全绿（既有保存用例的 warnings 为空走 success 分支不破坏）

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/pipeline/editor/PipelineEditor.tsx frontend/src/components/pipeline/editor/PipelineEditor.test.tsx
git commit -m "feat(ui): 保存警告条逐条列出并可点击定位节点"
```

---

### Task 3: 页面互通与触发（触发构建按钮 / 查看最近运行 / 查看编排）

**Files:**
- Modify: `frontend/src/components/pipeline/editor/PipelineEditor.tsx`
- Modify: `frontend/src/components/pipeline/view/PipelineRunView.tsx`
- Modify: `frontend/src/components/pipeline/editor/PipelineEditorProps`（如需新增 prop）
- Test: `frontend/src/components/pipeline/editor/PipelineEditor.test.tsx`、`frontend/src/components/pipeline/view/PipelineRunView.test.tsx`

**前置决策（写进实现）**：编辑器 Props 增加可选 `onTriggered?: (runId: string) => void` 由宿主页注入跳转（编辑器组件保持路由无关，测试免 Router mock）；`PipelineDagEditorPage` 注入 `onTriggered={(runId) => navigate(\`/pipelines/dag-runs/${runId}\`)}`。「查看最近运行」用同机制：新增可选 prop `onOpenRuns?: (runId: string | null) => void`？——不，查看最近运行需要数据查询，放编辑器内（有 useQuery 习惯）而跳转回调复用 `onTriggered` 不语义化。拆两 prop：`onTriggered?(runId)` 与 `onOpenRun?(runId)`（宿主都导航到运行页）。

- [ ] **Step 1: 写失败测试**

`PipelineEditor.test.tsx` 追加：

```tsx
  it('工具栏触发构建：调用 triggerPipelineBuild 并以返回 run 回调宿主', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    vi.mocked(triggerPipelineBuild).mockResolvedValue({ id: 'run-77' } as PipelineRun)
    const onTriggered = vi.fn()
    show({ onTriggered })
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('trigger-build'))
    await waitFor(() => expect(triggerPipelineBuild).toHaveBeenCalledWith('p-1'))
    expect(onTriggered).toHaveBeenCalledWith('run-77')
  })

  it('触发失败展示错误信息不回调', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    vi.mocked(triggerPipelineBuild).mockRejectedValue(new Error('流水线尚未配置编排节点，无法触发'))
    const onTriggered = vi.fn()
    show({ onTriggered })
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('trigger-build'))
    await waitFor(() => expect(screen.getByTestId('trigger-error').textContent).toContain('尚未配置编排节点'))
    expect(onTriggered).not.toHaveBeenCalled()
  })

  it('查看最近运行：有记录回调宿主，无记录提示', async () => {
    vi.mocked(listPipelineNodes).mockResolvedValue([def({ node_name: 'a-1', position_x: 0, position_y: 40 })])
    vi.mocked(listPipelineRuns).mockResolvedValue({ items: [{ id: 'run-9' }], total: 1, page: 1, page_size: 1 } as never)
    const onOpenRun = vi.fn()
    show({ onOpenRun })
    await screen.findAllByTestId('dag-editor-node')
    fireEvent.click(screen.getByTestId('open-last-run'))
    await waitFor(() => expect(onOpenRun).toHaveBeenCalledWith('run-9'))
  })
```

（`show()` helper 需扩展接收 props——改造 helper 签名 `show(props?: Partial<PipelineEditorProps>)` 并传入组件；`triggerPipelineBuild`/`listPipelineRuns` 需加入文件顶部 vi.mock 清单与 import；`'p-1'` 为测试 pipelineId 常量——以现有 helper 实际值为准。）

`PipelineRunView.test.tsx` 追加：

```tsx
  it('运行视图提供查看编排入口（dag 运行）', async () => {
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ id: 'rn-1', status: 'success', node_name: 'build-1' })])
    show()
    await screen.findByTestId('dag-run-canvas')
    expect(screen.getByTestId('open-editor')).toBeTruthy()
  })
```

（入口按钮渲染即可；跳转由宿主页注入回调 `onOpenEditor?: () => void`，测试断言按钮存在。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline`
Expected: 新用例 FAIL（无 trigger-build 等元素）

- [ ] **Step 3: 实现**

`PipelineEditor.tsx`：

1) Props 接口加两项：

```tsx
  /** 触发成功回调（宿主跳转运行详情页） */
  onTriggered?: (runId: string) => void
  /** 查看某次运行回调（宿主跳转运行详情页） */
  onOpenRun?: (runId: string) => void
```

2) import `triggerPipelineBuild, listPipelineRuns`（并入 api import）与 `RocketOutlined, HistoryOutlined`（icons）、`Alert`（Task 2 已加）。

3) 查看最近运行 query（无 token 浪费——手动触发而非 useQuery 自动拉：用 `useQuery({ enabled: false })` 不合适；直接在点击 handler 里调 API + 局部 state 保存错误）：

```tsx
  const [lastRunError, setLastRunError] = useState<string | null>(null)
  const openLastRun = useCallback(async () => {
    setLastRunError(null)
    try {
      const res = await listPipelineRuns({ pipeline_id: pipelineId, page_size: 1 })
      const latest = res.items[0]
      if (!latest) {
        messageApi.info('该流水线还没有运行记录，先触发一次构建吧')
        return
      }
      onOpenRun?.(latest.id)
    } catch (err) {
      setLastRunError(extractErrorMessage(err))
    }
  }, [pipelineId, onOpenRun, messageApi])
```

4) 触发构建 mutation：

```tsx
  const [triggerError, setTriggerError] = useState<string | null>(null)
  const triggerMutation = useMutation({
    mutationFn: () => triggerPipelineBuild(pipelineId),
    onSuccess: (run) => {
      setTriggerError(null)
      messageApi.success('已触发运行，即将打开运行视图')
      onTriggered?.(run.id)
    },
    onError: (err) => setTriggerError(extractErrorMessage(err)),
  })
```

5) 工具栏（保存按钮之前）插入：

```tsx
          <Button
            icon={<RocketOutlined />}
            data-testid="trigger-build"
            loading={triggerMutation.isPending}
            onClick={() => triggerMutation.mutate()}
          >
            触发构建
          </Button>
          <Button icon={<HistoryOutlined />} data-testid="open-last-run" onClick={() => void openLastRun()}>
            最近运行
          </Button>
```

6) 错误展示（警告条 Alert 之后）：`{triggerError && <Alert type="error" showIcon data-testid="trigger-error" message={triggerError} closable onClose={() => setTriggerError(null)} />}`，`{lastRunError && <Alert type="error" showIcon message={lastRunError} closable onClose={() => setLastRunError(null)} />}`。

`PipelineDagEditorPage.tsx` 注入：

```tsx
      <PipelineEditor
        pipelineId={pipelineId}
        onDirtyChange={setDirty}
        onBack={() => navigate(-1)}
        onTriggered={(runId) => navigate(`/pipelines/dag-runs/${runId}`)}
        onOpenRun={(runId) => navigate(`/pipelines/dag-runs/${runId}`)}
      />
```

`PipelineRunView.tsx`：

1) Props 加 `onOpenEditor?: () => void`；`PipelineDagRunPage` 传 `onOpenEditor={() => navigate(`/pipelines/dag/${run.pipeline_id}/edit`)}`——run 数据在 PipelineRunView 内部 query，宿主页没有。方案：入口按钮放 PipelineRunView 内部，Props 传 `editorPath?: string`？宿主也不知道 pipeline_id（只有 runId）。
   最终：PipelineRunView 已有 `run` 对象（runQuery.data 含 pipeline_id），按钮直接在 PipelineRunView 内渲染并自持导航会引入 react-router 依赖（组件当前无）。用回调 `onOpenEditor?: (pipelineId: string) => void`，由 PipelineRunView 传入 `run.pipeline_id`；宿主页组装路径。测试只断按钮存在。

```tsx
  // PipelineRunView Props:
  onOpenEditor?: (pipelineId: string) => void
  // Space 内（返回按钮之后）：
        {run && onOpenEditor && (
          <Button size="small" data-testid="open-editor" onClick={() => onOpenEditor(run.pipeline_id)}>
            查看编排
          </Button>
        )}
```

`PipelineDagRunPage.tsx`：

```tsx
      <PipelineRunView
        runId={runId}
        onBack={() => navigate(-1)}
        onOpenEditor={(pid) => navigate(`/pipelines/dag/${pid}/edit`)}
      />
```

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline && npx tsc --noEmit`
Expected: 全绿

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/pipeline/editor/PipelineEditor.tsx frontend/src/components/pipeline/editor/PipelineEditor.test.tsx frontend/src/components/pipeline/view/PipelineRunView.tsx frontend/src/components/pipeline/view/PipelineRunView.test.tsx frontend/src/pages/PipelineDagEditorPage.tsx frontend/src/pages/PipelineDagRunPage.tsx
git commit -m "feat(ui): 编排页触发构建直达运行视图，运行页回跳编排，查看最近运行"
```

---

### Task 4: 失败提示条内嵌重试

**Files:**
- Modify: `frontend/src/components/pipeline/view/PipelineRunView.tsx`
- Test: `frontend/src/components/pipeline/view/PipelineRunView.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
  it('failed 运行顶部提示条内嵌重试按钮（原标题行按钮迁移）', async () => {
    vi.mocked(getPipelineRunStatus).mockResolvedValue(runRow('failed'))
    vi.mocked(getPipelineRunNodes).mockResolvedValue([view({ id: 'rn-1', status: 'failed', node_name: 'build-1' })])
    show()
    await screen.findByTestId('dag-run-canvas')
    const alert = screen.getByTestId('retry-alert')
    expect(alert.textContent).toContain('断点续跑')
    fireEvent.click(screen.getByTestId('run-retry'))
    await waitFor(() => expect(retryPipelineRun).toHaveBeenCalled())
  })
```

（既有「failed 运行显示重试按钮：点击后调用 retryPipelineRun」用例迁移后仍应通过——testid `run-retry` 保留在提示条按钮上。若该既有用例断言按钮在标题行位置则按新结构调整断言。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/view/PipelineRunView.test.tsx`
Expected: FAIL（无 retry-alert）

- [ ] **Step 3: 实现**

`PipelineRunView.tsx`：

1) import `Alert`（antd）。

2) canRetry 的按钮从标题 Space 迁出——Space 内原 canRetry 块删除；状态行（Space 结束）之后、GlassCard 之前插入：

```tsx
      {canRetry && (
        <Alert
          type="warning"
          showIcon
          data-testid="retry-alert"
          message={`该运行已${run?.status === 'aborted' ? '中止' : '失败'}`}
          description="重试将断点续跑：已成功节点复用产出跳过，仅重跑失败/中止节点及其下游"
          action={
            <Button
              size="small"
              icon={<RedoOutlined />}
              loading={retryMutation.isPending}
              data-testid="run-retry"
              onClick={() => retryMutation.mutate()}
            >
              重试
            </Button>
          }
        />
      )}
```

（Alert action 按钮保留原 testid `run-retry`；既有取消按钮位置不动。）

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline && npx tsc --noEmit && npx eslint src/components/pipeline`
Expected: 全绿

- [ ] **Step 5: 提交**

```bash
git add frontend/src/components/pipeline/view/PipelineRunView.tsx frontend/src/components/pipeline/view/PipelineRunView.test.tsx
git commit -m "feat(ui): 失败/中止运行顶部提示条内嵌重试"
```

---

### Task 5: 第 4 批全量验证与 spec 回写

**Files:**
- Modify: `docs/superpowers/specs/2026-10-30-pipeline-ux-design.md`（偏差回写）

- [ ] **Step 1: 全量验证**

Run: `cd frontend && npx vitest run src/components/pipeline && npx vitest run && npx tsc --noEmit && npx eslint src/components/pipeline src/pages`
Expected: 全绿 0 error

- [ ] **Step 2: spec 回写**

第 4 批节追加实现偏差：
- 「流水线列表空态引导」砍除（PipelinePanel.tsx:254 已有引导文案，现状吸收）
- 「保存 toast 立即触发」改为工具栏「触发构建」按钮（更可发现），触发成功后宿主跳转运行视图
- 「运行页查看编排」以按钮回调查询 run.pipeline_id 由宿主组装路径

- [ ] **Step 3: 提交**

```bash
git add docs/superpowers/specs/2026-10-30-pipeline-ux-design.md
git commit -m "docs(spec): 回写第 4 批实现偏差"
```

---

## 自审记录

- **Spec 覆盖**：空态引导（Task 1 画布；列表空态现状吸收砍除）、保存反馈闭环（Task 2 警告条+定位）、页面互通（Task 3 三入口+触发闭环）、重试提示条（Task 4）。全部覆盖或显式砍除。
- **占位符**：无；核心代码完整。
- **类型一致性**：`onTriggered?(runId)` / `onOpenRun?(runId)` / `onOpenEditor?(pipelineId)` 三个回调签名各 Task 内一致；`fitView({nodes:[{id}]})` 为 xyflow v12 API；warning 正则与后端 pipeline_dag_nodes.go:150 文本逐字对应。
- **测试注意**：既有保存用例的 Popconfirm 确认模式以测试文件现状为准；`show()` helper 扩展不破坏既有 27 个用例。
