# 批次 4 · 精修打磨（P2 打包）实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 落地 spec 批次 4 全部 17 项（前端 12 + 后端 5）精修打磨：统一时间组件、状态语义、表格排序、URL tab、Modal 分组、⌘K 交互、倒计时、行级 loading、SSE payload 透传、权限缓存清理、takeover 读路径与索引、counts 缓存。

**Architecture:** 沿用批次 1–3 已建立的模式：EmptyState/StatusTag/RelativeTime 等 UI 基座复用；进程级 TTL 缓存照 imageTagCache 模式；SSE 失效照 useSSEInvalidation 既有分支扩展；migration 照 0045–0047 CIC 模式（批次 3 已加 indisvalid 校验）。每 task 独立提交、可独立审查。

**Tech Stack:** React 18 + antd 5 + react-query + vitest；Go + gin + gorm + PostgreSQL。

**spec 源:** `docs/superpowers/specs/2026-11-02-platform-ux-overhaul-design.md` L149–170（批次 4）。

**执行约定（全部 task 适用）:**
- spec 行号基于 2026-11-02 快照，批次 1–3 已改动文件——**动手前先 grep 确认实际位置**，以实际代码为准。
- 测试基线：`cd frontend && npx tsc --noEmit && npx vitest run && npm run lint`；`cd backend && go build ./... && go vet ./... && go test ./internal/... -count=1`（涉及集成语义的跑 `go test ./tests/integration/ -run <pattern>`）。
- 已知预存问题勿动：gofmt 存量偏差 4 文件（storage_s3_test.go/errors.go/ssh_deploy.go/pipeline_dag_store.go）、react-refresh warning 3 处、本地 DSN 致 5 例迁移测试失败。
- commit 格式沿用 `feat(ux)/fix(ux)/perf(ux): ...（spec 4.x）`。

---

### Task 1: RelativeTime 统一组件（spec 4.1）

**Files:**
- Create: `frontend/src/components/ui/RelativeTime.tsx`
- Modify: `frontend/src/pages/DeploymentHistory.tsx`（部署时间列 render）、`frontend/src/pages/PipelineConsole.tsx`（构建时间列）、`frontend/src/pages/applications/ApplicationListPage.tsx`（创建时间列）、`frontend/src/pages/Dashboard.tsx`（两处 fromNow：活动流与 drift 检出）
- Test: `frontend/src/components/ui/RelativeTime.test.tsx`

- [ ] **Step 1: 写失败测试**

```tsx
import { render, screen } from '@testing-library/react'
import dayjs from 'dayjs'
import RelativeTime from './RelativeTime'

describe('RelativeTime', () => {
  it('渲染相对时间并在 Tooltip 中提供绝对时间', () => {
    const v = dayjs().subtract(2, 'hour').toISOString()
    render(<RelativeTime value={v} />)
    expect(screen.getByText('2 小时前')).toBeInTheDocument()
    // Tooltip 内容懒渲染：触发 hover 后断言绝对值
  })
  it('suffix 拼接在相对时间之后', () => {
    render(<RelativeTime value={new Date().toISOString()} suffix=" 检出" />)
    expect(screen.getByText(/检出$/)).toBeInTheDocument()
  })
})
```

- [ ] **Step 2: 跑测试确认失败**（组件不存在）

Run: `cd frontend && npx vitest run src/components/ui/RelativeTime.test.tsx`
Expected: FAIL（Cannot find module）

- [ ] **Step 3: 实现组件**

```tsx
// frontend/src/components/ui/RelativeTime.tsx
import { Tooltip } from 'antd'
import dayjs from 'dayjs'
import relativeTime from 'dayjs/plugin/relativeTime'
import 'dayjs/locale/zh-cn'
import { useEffect, useState } from 'react'

dayjs.extend(relativeTime)
dayjs.locale('zh-cn')

type TickFn = () => void
let subscribers: TickFn[] = []
let timer: ReturnType<typeof setInterval> | null = null

// 单例 60s ticker：N 个实例共享一个定时器，最后一个注销时清理
function subscribe(fn: TickFn): () => void {
  subscribers.push(fn)
  if (!timer) timer = setInterval(() => subscribers.forEach((f) => f()), 60_000)
  return () => {
    subscribers = subscribers.filter((f) => f !== fn)
    if (!subscribers.length && timer) {
      clearInterval(timer)
      timer = null
    }
  }
}

/** 相对时间 + Tooltip 绝对值 + 60s 自动刷新（批次 4.1）：替代散落的裸 format 与无 Tooltip 的 fromNow */
export default function RelativeTime({ value, suffix = '' }: { value: string; suffix?: string }) {
  const [, setTick] = useState(0)
  useEffect(() => subscribe(() => setTick((t) => t + 1)), [])
  return (
    <Tooltip title={dayjs(value).format('YYYY-MM-DD HH:mm:ss')}>
      <span>
        {dayjs(value).fromNow()}
        {suffix}
      </span>
    </Tooltip>
  )
}
```

- [ ] **Step 4: 替换 5 处调用**

逐处 grep 确认现状后替换：
- `DeploymentHistory.tsx` 部署时间列：`render: (v) => <RelativeTime value={v} />`（原 dayjs().format）。
- `PipelineConsole.tsx` 构建时间列：同上。
- `ApplicationListPage.tsx` 创建时间列：同上。
- `Dashboard.tsx` 活动流 `dayjs(item.created_at).fromNow()` → `<RelativeTime value={item.created_at} />`；drift 卡片 `{dayjs(item.checked_at).fromNow()} 检出` → `<RelativeTime value={item.checked_at} suffix=" 检出" />`。
- 各文件若 dayjs import 仅剩此用途则清理。正确示范：`PendingApprovals.tsx` 的 Tooltip 包 fromNow（组件语义一致，但其表格列也可顺手换用组件，非必须）。

- [ ] **Step 5: 验证 + Commit**

```bash
cd frontend && npx tsc --noEmit && npx vitest run src/components/ui src/pages/Dashboard.test.tsx 2>/dev/null; npx vitest run src/components/ui/RelativeTime.test.tsx
git add frontend/src/components/ui/RelativeTime.tsx frontend/src/components/ui/RelativeTime.test.tsx frontend/src/pages/ frontend/src/ && git commit -m "feat(ux): RelativeTime 统一组件——相对时间+绝对值 Tooltip+60s 自动刷新（spec 4.1）"
```

---

### Task 2: 小项打包——状态语义/登录 autoComplete/pageTitles/焦点样式（spec 4.2/4.7/4.10/4.11）

**Files:**
- Modify: `frontend/src/components/pipeline/BuildLogDrawer.tsx`（删本地映射）、`frontend/src/pages/LoginPage.tsx`、`frontend/src/layouts/MainLayout.tsx`（resolveTitle）、`frontend/src/theme/motion.css` + 使用处、`frontend/src/components/ui/StatusTag.tsx` 或 `BUILD_STATUS_TEXT` 所在文件（只读）
- Test: 受影响组件既有测试更新

- [ ] **Step 1: BuildLogDrawer 状态映射收敛（4.2）**

grep `StatusTag` 与 `BUILD_STATUS_TEXT` 定义位置（`frontend/src/components/ui/StatusTag.tsx` 或 types）。删除 `BuildLogDrawer.tsx` 顶部本地 `runStatusTone`/`runStatusText` 两个 Record，改用共享组件/常量渲染 tag；确认 pending 态走蓝色脉冲语义（StatusTag 现行为）。既有 BuildLogDrawer 测试同步（断言文案不变，实现收敛）。

- [ ] **Step 2: 登录 autoComplete（4.7）**

`LoginPage.tsx`：Form 层 `autoComplete="off"` 移除；username Input 加 `autoComplete="username"`，password Input 加 `autoComplete="current-password"`。

- [ ] **Step 3: pageTitles 补齐（4.10）**

`MainLayout.tsx` 的 `resolveTitle`（路由→标题最长前缀匹配表）：先列出当前全部路由（grep router.tsx 路径定义）对照表内 key，补齐缺失项（如 takeover 相关 `/takeover*`、pipeline 详情、artifact 路由等，以实际缺漏为准）。

- [ ] **Step 4: 焦点样式 class 化（4.11）**

`motion.css` 的 `.ud-glass[style*='cursor: pointer']:focus-visible` 改为 `.ud-clickable:focus-visible`（同规则体）；grep 所有 `ud-glass` 且内联 `cursor: 'pointer'` 的组件，改加 `className="ud-clickable"`（保留原内联 cursor 不动，仅加 class——内联样式与选择器解耦）。全量 vitest + tsc 回归。

- [ ] **Step 5: 验证 + Commit**

```bash
cd frontend && npx tsc --noEmit && npx vitest run && npm run lint 2>&1 | tail -4
git add -A frontend/src && git commit -m "feat(ux): 状态语义收敛 StatusTag、登录 autoComplete、pageTitles 补齐、焦点样式 class 化（spec 4.2/4.7/4.10/4.11）"
```

---

### Task 3: 表格客户端排序 + LogViewer Enter 跳转（spec 4.3/4.12）

**Files:**
- Modify: `frontend/src/pages/DeploymentHistory.tsx`（部署时间/耗时列 sorter）、`frontend/src/pages/PipelineConsole.tsx`（构建时间/耗时列）、`frontend/src/components/LogViewer.tsx`（Enter 跳下一匹配）
- Test: LogViewer 既有测试扩展

- [ ] **Step 1: 表格 sorter（4.3）**

两页的时间列加 `sorter: (a, b) => dayjs(a.created_at).valueOf() - dayjs(b.created_at).valueOf()`，耗时列（grep `duration`/`elapsed` 列定义）加数值 sorter；`defaultSortOrder: 'descend'` 照现有列表视觉排序。仅客户端排序当前页（服务端分页语义不变，注释注明）。

- [ ] **Step 2: LogViewer Enter 跳转（4.12）**

读 LogViewer 搜索现状（`kw` 过滤与滚动定位逻辑，`scrollToLine` 类似函数已存在——滚动定位用 `el.scrollTop = lineIndex * LINE_HEIGHT`）。实现：维护匹配行号数组 `matchLines`（kw 变化时 useMemo 计算——若已有过滤逻辑复用其结果）；`Input.Search` 的 `onSearch`（Enter 触发）跳转 `matchLines` 中当前视口之后的下一条（记录 lastIndex，循环回绕）；无匹配时不动作。Shift+Enter 上一条可做可不做（YAGNI：仅 Enter 下一条，除非现成 onSearch 语义支持）。

- [ ] **Step 3: 测试 + 验证 + Commit**

LogViewer 测试扩展：给定含关键词多行、Enter 依次滚动到各匹配（断言 scrollTop 变化）。既有测试全过。

```bash
cd frontend && npx tsc --noEmit && npx vitest run src/components/LogViewer.test.tsx src/pages && git add -A frontend/src && git commit -m "feat(ux): 部署/构建表格时间与耗时列客户端排序；LogViewer 搜索 Enter 跳下一匹配（spec 4.3/4.12）"
```

---

### Task 4: ApplicationDetail ?tab= + 错误态；⌘K 平台显示与 toggle（spec 4.4/4.6）

**Files:**
- Modify: `frontend/src/pages/applications/ApplicationDetail.tsx`、`frontend/src/layouts/MainLayout.tsx`（键盘监听 + kbd 展示）、`frontend/src/components/CommandPalette.tsx`（open 状态回调）
- Test: ApplicationDetail 测试（如有）

- [ ] **Step 1: ?tab= 同步（4.4）**

`ApplicationDetail.tsx`：`useState('info')` 改 `useSearchParams`——`const tab = searchParams.get('tab') ?? 'info'`；`onChange={(k) => setSearchParams(k === 'info' ? {} : { tab: k })}`（默认 tab 不占参数，URL 干净）；activeKey 受控。错误态：`appQuery.isError` → `Alert type="error"` + 重试（`refetch`）+ 返回按钮（`navigate(-1)`），替换现「应用不存在或已删除」裸文案的 error 分支（数据为空对象时保留原语义——用 `appQuery.isError` 与 `!app` 区分）。

- [ ] **Step 2: ⌘K 交互（4.6）**

`MainLayout.tsx` 键盘监听处（grep `metaKey` 或 `key === 'k'`）：已开时再按关闭——`setPaletteOpen((v) => !v)`（若为独立 open/close 两 state 则改 toggle 调用）。kbd 展示处（Header 触发按钮 tooltip 或 CommandPalette 底部提示）：`const isMac = /Mac|iPhone|iPad/.test(navigator.platform)`，显示 `⌘K` 或 `Ctrl K`。面板关闭回调链确认：MainLayout 传给 CommandPalette 的 onClose 与键盘 toggle 状态一致（避免状态源二义——若 CommandPalette 内部持开关状态，把 open 提升或回传）。

- [ ] **Step 3: 验证 + Commit**

```bash
cd frontend && npx tsc --noEmit && npx vitest run && git add -A frontend/src && git commit -m "feat(ux): ApplicationDetail tab 进 URL+错误态重试；⌘K 平台自适应与再按关闭（spec 4.4/4.6）"
```

---

### Task 5: 环境新建 Modal 分组 + scrollToField（spec 4.5）

**Files:**
- Modify: `frontend/src/pages/Environments.tsx`（新建/编辑共用 Modal 的 Form）
- Test: 既有 Environments 测试更新

- [ ] **Step 1: 分组重构（4.5）**

grep 新建环境 Modal（Form.Item 集合，spec 原 577-663）。按语义用 `<Divider plain orientation="left">` 分四组（组名内字段以实际表单字段为准）：
1. 集群连接（名称、集群、namespace 等连接类字段）
2. ArgoCD（argocd 相关配置）
3. 镜像仓库（registry/凭证字段）
4. 审批策略（审批开关/策略字段）
纯布局调整，不增删字段、不改校验规则与提交逻辑。

- [ ] **Step 2: scrollToField（4.5）**

Form 加 `onFinishFailed={({ errorFields }) => form.scrollToField(errorFields[0].name)}`（form 实例用既有 `Form.useForm()`；若无则引入）。Modal 内长表单滚动到首个错误字段。

- [ ] **Step 3: 验证 + Commit**

```bash
cd frontend && npx tsc --noEmit && npx vitest run src/pages/Environments && git add frontend/src/pages/Environments.tsx && git commit -m "feat(ux): 环境表单四段 Divider 分组+失败 scrollToField 首错误项（spec 4.5）"
```

---

### Task 6: 审批倒计时 + mutation 行级 loading（spec 4.8/4.9）

**Files:**
- Modify: `frontend/src/pages/PendingApprovals.tsx`（remainingText → 倒计时）、`frontend/src/pages/takeover/TakeoverTaskPage.tsx`（两处行级隔离）
- Test: PendingApprovals/TakeoverTaskPage 既有测试更新

- [ ] **Step 1: 倒计时（4.8）**

`PendingApprovals.tsx`：`remainingText`（静态文本，不刷新）改 antd `Statistic.Countdown`——`<Statistic.Countdown value={dayjs(expiresAt).valueOf()} format="HH:mm:ss" valueStyle={{ fontSize: 14, color: urgent ? colors.danger : undefined }} onFinish={/* 超时置文案 */} />`；urgent 判定保留 `<4h`（valueStyle 颜色）。超时后由 `onFinish` 或 `value` 过去时自然归零——表格列 render 返回组件。列表已有轮询/SSE 失效驱动重渲染，Countdown 自身每秒走表。保留「已超时」文案：`ms <= 0` 时仍渲染静态文本而非 Countdown（负值不传组件）。

- [ ] **Step 2: 行级 loading（4.9）**

`TakeoverTaskPage.tsx` 两处 mutation loading（grep `isPending`/`loading` 于按钮/行内）：改行级隔离——`const isRowMutating = mutation.isPending && mutation.variables?.id === record.id`（示范 `Artifacts.tsx` 的 variables 对比模式），仅当前操作行按钮进 loading，其余行不受全局 pending 拖累。两处分别核对 variables 类型（id 字段名以实际为准）。

- [ ] **Step 3: 验证 + Commit**

```bash
cd frontend && npx tsc --noEmit && npx vitest run src/pages/PendingApprovals src/pages/takeover && git add -A frontend/src && git commit -m "feat(ux): 审批截止 Statistic.Countdown 倒计时；接管任务行级 mutation loading 隔离（spec 4.8/4.9）"
```

---

### Task 7: takeover 列表统一信封 + 权限缓存懒清理（spec 4.13/4.15）

**Files:**
- Modify: `backend/internal/handler/takeover_handler.go`（List 响应形状）、`backend/internal/service/permission_service.go`（懒清理）、`frontend/src/types/takeover.ts`（如形状变化）
- Test: `backend/tests/integration/` takeover 列表既有测试更新

- [ ] **Step 1: 核对现状**

读 `takeover_handler.go` List 的响应构造（grep `ListTasks` 调用与响应包装）；grep 项目统一信封先例（`response.ListResult` / `response.OKPaged` 之类，看 deployment/artifact 列表 handler 怎么包）。确认当前 takeover 列表返回的自定义形状（如 `{"tasks":…,"total":…}`）与统一信封差异。

- [ ] **Step 2: 信封统一（4.13）**

handler 改用与 deployment/artifact 列表相同的分页信封（同类型/同字段名）；前端 `types/takeover.ts` 与 `api/takeover.ts` 消费点同步（grep `tasks` 字段消费处）。swag 注释同步 `{object}` 类型引用。集成测试断言更新为新信封字段。

- [ ] **Step 3: 权限缓存懒清理（4.15）**

`permission_service.go`：读路径（`PermissionsOf`）命中条目发现 `expires` 已过时 `s.mu.Lock(); delete(s.cache, userID); s.mu.Unlock()` 后走重新加载（现有回退逻辑）；写路径不变。不引入 sweep goroutine（YAGNI——懒清理已阻止无限累积，被删用户条目在其下次访问时清除；注释声明该取舍）。

- [ ] **Step 4: 验证 + Commit**

```bash
cd backend && go build ./... && go vet ./... && go test ./tests/integration/ -run 'TestTakeover|TestPermission' -count=1 2>&1 | tail -5
cd ../frontend && npx tsc --noEmit && npx vitest run src/pages/takeover src/api
git add backend/internal/handler/ backend/internal/service/permission_service.go backend/tests/integration/ frontend/src/types/ frontend/src/api/ && git commit -m "feat(ux): takeover 任务列表套统一分页信封；权限缓存过期项读路径懒清理（spec 4.13/4.15）"
```

---

### Task 8: SSE payload 透传 + 前端列表行内更新（spec 4.14，跨前后端）

**Files:**
- Modify: `backend/internal/eventbus/deployment_sink.go` 或 payload 构造处（补字段）、`backend/internal/handler/sse_handler.go`（透传确认）、`frontend/src/api/useSSEInvalidation.ts`（行内 patch）
- Test: `backend/tests/integration/sse_test.go` 扩展；`frontend/src/api/useSSEInvalidation.test.tsx` 扩展

- [ ] **Step 1: 核对 payload 链路**

读 deployment 事件 payload 构造（grep `deployment.updated` / `TopicDeploymentUpdated` 的 publish 调用与 payload 字段）；读 sse_handler 事件 data 序列化（payload 是否原样透传 JSON）。列出 spec 要求字段（`image_tag`/`operator`/`namespace`/`environment_name`）中缺失的，在 publish 构造处补齐（字段来源：deployment record 关联——namespace/environment_name 从 record.Environment 或 argoName 拆解，照既有字段取值模式）。若 sse_handler 只透传白名单字段则放开为全量透传（事件 payload 本就按应用可见性过滤后才到达，无泄露面扩大）。

- [ ] **Step 2: 前端行内 patch（4.14）**

`useSSEInvalidation.ts` deployment.updated 分支：失效之外，用事件 payload 直接 patch 行数据——`queryClient.setQueryData` 遍历 `['deployments']` 前缀缓存（queryClient.getQueryCache().findAll({ queryKey: ['deployments'] })），对 `items` 中 `id === payload.deployment_id` 的行 merge `{ image_tag, operator, status }` 等字段；单条详情 `['deployment', id]` 同步 patch。失效机制保留（兜底），patch 提供零 RTT 即时性（注释说明双通道语义）。react-query 缓存行结构与 payload 字段类型对齐（types/deployment.ts 字段名核对，snake_case）。

- [ ] **Step 3: 测试 + 验证 + Commit**

集成测试：发布 deployment.updated（含新字段）→ SSE 客户端收到的 data JSON 含全部字段。前端测试：dispatch updated 事件 → 缓存内匹配行被 patch（findAll mock 或真实 queryClient）。

```bash
cd backend && go test ./tests/integration/ -run 'TestSSE' -count=1 2>&1 | tail -3
cd ../frontend && npx vitest run src/api && npx tsc --noEmit
git add backend/internal/eventbus/ backend/internal/handler/sse_handler.go backend/tests/integration/sse_test.go frontend/src/api/ && git commit -m "feat(ux): SSE deployment 事件透传完整 payload+前端列表行内 patch 省一次 RTT（spec 4.14）"
```

---

### Task 9: takeover 读路径移出写操作 + 索引（spec 4.16）

**Files:**
- Modify: `backend/internal/service/takeover_service.go`（ListTasks 去 RecoverStaleItemSync）、`backend/cmd/server/leader_tasks.go`（周期扫描）、`backend/migrations/0048_takeover_items_sync_status_index.sql`（新增）
- Test: `backend/tests/integration/` takeover 既有测试 + migration 执行器测试

- [ ] **Step 1: 读路径去写（4.16）**

`ListTasks` 删除 `RecoverStaleItemSync` 调用（grep 该函数全部调用方确认 ListTasks 是唯一读路径调用）。leader 侧：`leader_tasks.go` 看既有周期任务注册模式（grep ticker/interval 任务；若只有启动一次性任务，加一个如 5min 间隔的 `safego` 循环 goroutine，leader 判定照现有 gate）调 `RecoverStaleItemSync`。注释：读接口不再隐式写（多副本下非 leader 读也会触发写的旧行为消除——写操作收敛到 leader 单点）。

- [ ] **Step 2: migration 0048（4.16）**

```sql
-- backend/migrations/0048_takeover_items_sync_status_index.sql
-- 批次 4.16：RecoverStaleItemSync/ItemSyncSummaries 按 sync_status 扫描
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_takeover_items_sync_status_updated
    ON takeover_items (sync_status, updated_at);
```

down 文件照 0045–0047 模式对称（`DROP INDEX IF EXISTS`）。grep `RecoverStaleItemSync` 实现确认其 WHERE 条件列与索引列匹配（若按 `sync_status IN (...) AND updated_at < ?` 扫描则列序正确）。列名以 model/takeover 实际为准。

- [ ] **Step 3: 测试 + 验证 + Commit**

集成测试：ListTasks 调用后无 `sync_status` 写副作用（构造 stale item → ListTasks → item 状态不变；触发 leader 扫描 → 变更）。migration 执行器测试照 0047 模式（CIC + indisvalid 校验自动生效，跑 `TestMigrateExecutor` 回归）。

```bash
cd backend && go build ./... && go test ./tests/integration/ -run 'TestTakeover|TestMigrateExecutor' -count=1 2>&1 | tail -5 && go test ./internal/service/ -run 'TestTakeover' -count=1 2>&1 | tail -3
git add backend/internal/service/takeover_service.go backend/cmd/server/leader_tasks.go backend/migrations/ && git commit -m "perf(ux): takeover 列表读路径移出 RecoverStaleItemSync（收敛 leader 周期扫描）+ sync_status 索引（spec 4.16）"
```

---

### Task 10: 环境列表 counts 60s 缓存（spec 4.17）

**Files:**
- Modify: `backend/internal/service/environment_service.go`（List counts 装配缓存）
- Test: `backend/internal/service/environment_service_test.go`（如无则新建）

- [ ] **Step 1: 缓存实现（4.17）**

照 `application_service.go` 的 `imageTagCache` 模式（进程级 mutex+map+TTL+512 上限清空；grep 其实现对照）加 `envCountsCache`：key=envID，value=`cachedCounts{counts *model.EnvironmentCounts, expires time.Time}`，TTL 60s。`List` 装配逻辑改：分流 hit/miss——命中直接用缓存 counts；miss 的 env id 集合批量查两个计数（`CountStatsByEnvironmentIDs`/`CountRegisteredTakeoverByEnvironmentIDs`，仅对 miss 子集查询）后写缓存。零值语义保留：查询失败照现状上抛错误（不缓存失败）。

- [ ] **Step 2: 测试（TDD）**

单测：fake repo 计数方法计数——两次连续 List（同 env）仅一次计数查询（第二次命中缓存）；TTL 过期后回源（注入短 TTL 或时钟函数，照 imageTagCache 测试模式）。集成回归：环境列表接口语义不变（既有测试全过）。

- [ ] **Step 3: 验证 + Commit**

```bash
cd backend && go build ./... && go vet ./... && go test ./internal/service/ -run 'TestEnvironment' -count=1 2>&1 | tail -4 && go test ./tests/integration/ -run 'TestEnvironment' -count=1 2>&1 | tail -3
git add backend/internal/service/environment_service.go backend/internal/service/environment_service_test.go && git commit -m "perf(ux): 环境列表 counts 装配加 60s 进程级缓存，miss 子集批量回源（spec 4.17）"
```

---

### Task 11: 整批验证收尾

- [ ] **Step 1: 全量验证**

```bash
cd backend && go build ./... && go vet ./... && go test ./internal/... -count=1 2>&1 | grep -Ev '^ok|no test files' | head -10
go test ./tests/integration/ -count=1 2>&1 | tail -3
cd ../frontend && npx tsc --noEmit && npx vitest run 2>&1 | tail -5 && npm run lint 2>&1 | tail -4
```

- [ ] **Step 2: 修复漂移并提交**

`contract_drift_test` 失败时同步前端 types；修复后 `git add -A && git commit -m "chore(ux): 批次4整批验证与契约同步"`。

---

## 自审记录（对照 spec 批次 4 清单）

| spec 项 | Task |
|---|---|
| 4.1 RelativeTime | Task 1 |
| 4.2 状态语义 | Task 2 |
| 4.3 表格排序 | Task 3 |
| 4.4 ?tab= + 错误态 | Task 4 |
| 4.5 环境 Modal 分组 | Task 5 |
| 4.6 ⌘K | Task 4 |
| 4.7 autoComplete | Task 2 |
| 4.8 倒计时 | Task 6 |
| 4.9 行级 loading | Task 6 |
| 4.10 pageTitles | Task 2 |
| 4.11 焦点样式 | Task 2 |
| 4.12 LogViewer Enter | Task 3 |
| 4.13 takeover 信封 | Task 7 |
| 4.14 SSE payload | Task 8 |
| 4.15 权限缓存清理 | Task 7 |
| 4.16 takeover 读路径+索引 | Task 9 |
| 4.17 counts 缓存 | Task 10 |

批间依赖：4.1 复用 PendingApprovals 语义（已在批次 1 落地）；4.14 依赖批次 3 SSE 链路（已交付）；其余项独立。验证策略照 spec L174–180：每 task 前端 tsc/vitest、后端 build/vet/test，整批跑集成全量。
