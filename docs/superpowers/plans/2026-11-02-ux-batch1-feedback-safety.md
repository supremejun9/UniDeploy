# 体验提升批次 1 · 操作安全与反馈 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 消除批次 1 的 7 类交互短板：角色变更防误操作、错误/空态全覆盖、审批全局可见、命令面板可执行动作、筛选不丢、确认按钮防连点。

**Architecture:** 全部为前端改动（`frontend/src`），复用既有 EmptyState/StatusTag/react-query 基础设施，不新增依赖，不改 API 语义。测试用 vitest + @testing-library/react（项目既有模式，参考 `CommandPalette.test.tsx`、`Artifacts.test.tsx`）。

**Tech Stack:** React 18 + antd 5 + @tanstack/react-query + react-router v6（useSearchParams）+ vitest。

**Spec:** `docs/superpowers/specs/2026-11-02-platform-ux-overhaul-design.md` 批次 1。

**验证基线命令**（每任务后跑相关测试，最后全量）：
```bash
cd frontend && npx vitest run <相关测试文件> && npx tsc --noEmit && npx eslint src --max-warnings 2
```

---

### Task 1: 用户角色变更加确认与清空校验

**Files:**
- Modify: `frontend/src/pages/settings/UserManagement.tsx:143-161`（角色 Select 渲染）
- Test: `frontend/src/pages/settings/UserManagement.test.tsx`（新建）

- [ ] **Step 1: 写失败测试**

```tsx
// UserManagement.test.tsx
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import UserManagementPage from './UserManagement'
import { useAuthStore } from '../../stores/authStore'
import * as usersApi from '../../api/users'

vi.mock('../../api/users', () => ({
  listUsers: vi.fn().mockResolvedValue({
    items: [{ id: 'u1', username: 'alice', email: 'a@x.com', role: 'developer', roles: ['developer'], created_at: '2026-01-01T00:00:00Z' }],
    total: 1,
  }),
  inviteUser: vi.fn(),
  deleteUser: vi.fn(),
  setUserRoles: vi.fn().mockResolvedValue({}),
}))
vi.mock('../../api/settings', () => ({ listRoles: vi.fn().mockResolvedValue([]) }))

const renderPage = () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <UserManagementPage />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  useAuthStore.setState({ user: { username: 'admin', role: 'admin' } as never, permissions: null })
  vi.mocked(usersApi.setUserRoles).mockClear()
})

describe('用户角色变更', () => {
  it('变更角色先弹确认，确认后才提交', async () => {
    renderPage()
    await screen.findByText('alice')
    // 打开角色下拉并选择“运维”
    fireEvent.mouseDown(screen.getByRole('combobox'))
    const opt = await screen.findByText('运维（部署/审批/环境）')
    fireEvent.click(opt)
    // 出现确认弹窗，且未立即提交
    expect(await screen.findByText('确认变更角色？')).toBeInTheDocument()
    expect(usersApi.setUserRoles).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: '确认变更' }))
    await waitFor(() => expect(usersApi.setUserRoles).toHaveBeenCalledWith('u1', ['ops']))
  })

  it('清空全部角色被拦截并提示，不提交', async () => {
    renderPage()
    await screen.findByText('alice')
    fireEvent.mouseDown(screen.getByRole('combobox'))
    // 删除已有 developer 标签（多选 Tag 的清除按钮）
    const clearIcons = document.querySelectorAll('.ant-select-selection-item-remove')
    fireEvent.click(clearIcons[0])
    expect(await screen.findByText('至少保留一个角色')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '确认变更' })).toBeDisabled()
    expect(usersApi.setUserRoles).not.toHaveBeenCalled()
  })
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/pages/settings/UserManagement.test.tsx`
Expected: FAIL（无确认弹窗，mutation 直接调用）

- [ ] **Step 3: 实现**

`UserManagement.tsx` 顶部加状态与待确认记录：

```tsx
// 组件内新增：
const [roleDraft, setRoleDraft] = useState<{ record: User; roles: string[] } | null>(null)

// 角色列 Select 的 onChange 改为（不再直接 mutate）：
onChange={(value) => {
  if (!value.length) {
    message.warning('至少保留一个角色')
    return
  }
  setRoleDraft({ record, roles: value })
}}
```

表格下方新增确认 Modal：

```tsx
<Modal
  title="确认变更角色？"
  open={!!roleDraft}
  onCancel={() => setRoleDraft(null)}
  onOk={() => {
    if (!roleDraft) return
    roleMutation.mutate({ id: roleDraft.record.id, roles: roleDraft.roles })
    setRoleDraft(null)
  }}
  confirmLoading={roleMutation.isPending}
  okText="确认变更"
  cancelText="取消"
>
  <Typography.Paragraph>
    将把 <Typography.Text strong>{roleDraft?.record.username}</Typography.Text> 的角色变更为：
  </Typography.Paragraph>
  <Space size={4} wrap>
    {(roleDraft?.roles ?? []).map((r) => (
      <Tag key={r} color={roleMeta[r as UserRole]?.color ?? 'purple'}>
        {roleMeta[r as UserRole]?.text ?? r}
      </Tag>
    ))}
  </Space>
</Modal>
```

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/pages/settings/UserManagement.test.tsx`
Expected: PASS（2 个用例）

- [ ] **Step 5: Commit**

```bash
git add frontend/src/pages/settings/UserManagement.tsx frontend/src/pages/settings/UserManagement.test.tsx
git commit -m "fix(ux): 用户角色变更加确认弹窗，清空角色行内拦截"
```

---

### Task 2: PipelinePanel 加载/错误/空三分支

**Files:**
- Modify: `frontend/src/components/pipeline/PipelinePanel.tsx:363`（渲染分支）与 imports
- Test: `frontend/src/components/pipeline/PipelinePanel.test.tsx`（追加用例）

- [ ] **Step 1: 追加失败测试**

在 `PipelinePanel.test.tsx` 追加（沿用该文件既有 mock 结构；`getApplicationPipeline` mock 为可变引用）：

```tsx
it('接口报错时显示错误与重试，不误报“尚未配置”', async () => {
  vi.mocked(pipelinesApi.getApplicationPipeline).mockRejectedValueOnce(new Error('boom'))
  render(<PipelinePanel applicationId="app-1" />)
  expect(await screen.findByText('流水线加载失败')).toBeInTheDocument()
  expect(screen.queryByText(/尚未配置流水线/)).not.toBeInTheDocument()
  // 重试成功后恢复正常
  vi.mocked(pipelinesApi.getApplicationPipeline).mockResolvedValueOnce(makePipeline())
  fireEvent.click(screen.getByRole('button', { name: /重试/ }))
  expect(await screen.findByText('流水线')).toBeInTheDocument()
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/pipeline/PipelinePanel.test.tsx`
Expected: FAIL（报错时落到「尚未配置流水线」文案）

- [ ] **Step 3: 实现三分支**

`PipelinePanel.tsx`：imports 加 `import { Alert, Skeleton } from 'antd'` 与 `import EmptyState from '../EmptyState'`，渲染改为：

```tsx
{pipelineQuery.isLoading ? (
  <Skeleton active paragraph={{ rows: 4 }} />
) : pipelineQuery.isError ? (
  <Alert
    type="error"
    showIcon
    message="流水线加载失败"
    description={extractErrorMessage(pipelineQuery.error)}
    action={
      <Button size="small" onClick={() => void pipelineQuery.refetch()}>
        重试
      </Button>
    }
  />
) : pipeline ? (
  /* ……原 pipeline 内容不动…… */
) : (
  <EmptyState
    description={canManage ? '该应用尚未配置流水线，点击右上角「配置流水线」关联 Jenkins Job 或编排 DAG' : '该应用尚未配置流水线，请联系管理员配置'}
  />
)}
```

同时把构建历史空态 `locale={{ emptyText: '暂无构建记录' }}`（403 行）改为：

```tsx
locale={{ emptyText: <EmptyState description="暂无构建记录，点击右上角「立即构建」触发第一次构建" /> }}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/pipeline/PipelinePanel.test.tsx`
Expected: PASS（含既有用例）

- [ ] **Step 5: Commit**

```bash
git add frontend/src/components/pipeline/PipelinePanel.tsx frontend/src/components/pipeline/PipelinePanel.test.tsx
git commit -m "fix(ux): PipelinePanel 错误态三分支——骨架/报错重试/空态引导"
```

---

### Task 3: 空态补齐（8 处）与 EmptyState 跳转 navigate 化

**Files:**
- Modify: `frontend/src/pages/applications/ApplicationListPage.tsx:255-262`
- Modify: `frontend/src/pages/Environments.tsx:319-326`
- Modify: `frontend/src/pages/Artifacts.tsx:339-348`（仓库表）与 `460-477`（制品表）
- Modify: `frontend/src/pages/settings/UserManagement.tsx:217-223`、`frontend/src/pages/settings/RoleManagement.tsx:232-236`
- Modify: `frontend/src/pages/DeploymentConsole.tsx:543`
- Modify: `frontend/src/pages/DeploymentHistory.tsx:373`、`frontend/src/pages/PendingApprovals.tsx:319`（window.location.assign → navigate）

- [ ] **Step 1: 各表接入 EmptyState（统一模式）**

每页：imports 加 `import EmptyState from '.../EmptyState'`（按相对层级），Table 加 `locale={{ emptyText: <EmptyState description="…" action={{ label: '…', onClick: () => … }} /> }}`。文案与动作：

| 位置 | description | action |
|---|---|---|
| ApplicationListPage | `还没有应用，从新建第一个应用开始` | `新建应用` → `() => setCreateOpen(true)` |
| Environments | `还没有环境，先接入一个 K8s 集群才能部署` | `新建环境` → `() => setCreateOpen(true)`（canManage 为 false 时省略 action） |
| Artifacts 仓库表 | `还没有制品仓库，先创建一个仓库再上传制品` | `新建仓库` → `() => setRepoModalOpen(true)`（有权限时） |
| Artifacts 制品表（展开行内） | `该仓库还没有制品，点击上传制品或触发一次构建` | 无 |
| UserManagement | `还没有用户，邀请第一位成员加入` | `邀请用户` → 打开邀请 Modal（复用既有 `setInviteOpen(true)` 前的 resetFields 逻辑） |
| RoleManagement | `还没有自定义角色，系统角色已覆盖常用场景` | 无 |
| DeploymentConsole 资源树 | `该部署暂无资源树，部署开始后自动出现` | 无 |

- [ ] **Step 2: 整页刷新跳转改 navigate**

`DeploymentHistory.tsx:373` 与 `PendingApprovals.tsx:319`：EmptyState 的 `action.onClick` 由 `window.location.assign('…')` 改为 `navigate('…')`（两文件均已引入或可引入 `useNavigate`；DeploymentHistory 已有 `navigate`，PendingApprovals 需补 `const navigate = useNavigate()`）。

- [ ] **Step 3: 验证**

Run: `cd frontend && npx vitest run src/pages/Environments.test.tsx src/pages/Artifacts.test.tsx && npx tsc --noEmit`
Expected: PASS（既有页面测试的表格断言不受 locale 变更影响；若有用例断言「暂无数据」文案需同步更新为 EmptyState 文案）
手动验收：`npm run dev` 后将任一列表清空场景（如新建账户无角色）确认空态出现 CTA。

- [ ] **Step 4: Commit**

```bash
git add frontend/src/pages/applications/ApplicationListPage.tsx frontend/src/pages/Environments.tsx frontend/src/pages/Artifacts.tsx frontend/src/pages/settings/UserManagement.tsx frontend/src/pages/settings/RoleManagement.tsx frontend/src/pages/DeploymentConsole.tsx frontend/src/pages/DeploymentHistory.tsx frontend/src/pages/PendingApprovals.tsx
git commit -m "feat(ux): 8 处列表接入引导空态；空态跳转改 SPA navigate"
```

---

### Task 4: 待审批全局角标

**Files:**
- Modify: `frontend/src/layouts/MainLayout.tsx`（imports、buildMenuItems、Badge 数据源）
- Test: `frontend/src/layouts/MainLayout.test.tsx`（新建）

- [ ] **Step 1: 写失败测试**

```tsx
// MainLayout.test.tsx（核心用例；router/auth/api 按 CommandPalette.test.tsx 既有 mock 模式）
vi.mock('../api/auth', () => ({ logout: vi.fn().mockResolvedValue(undefined) }))
vi.mock('../api/deployments', () => ({
  listDeployments: vi.fn().mockResolvedValue({ items: [], total: 3, page: 1, page_size: 1 }),
}))

it('有待审批单时侧栏菜单显示角标数字', async () => {
  renderWithProviders(<MainLayout />, { user: { role: 'ops', username: 'ops1' } })
  expect(await screen.findByText('3')).toBeInTheDocument()
  // 角标挂在“待审批”菜单项内
  const menuItem = screen.getByText('待审批').closest('li')
  expect(menuItem).toContainElement(screen.getByText('3'))
})
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/layouts/MainLayout.test.tsx`
Expected: FAIL（无角标）

- [ ] **Step 3: 实现**

`MainLayout.tsx`：

```tsx
import { Badge } from 'antd'
import { useQuery } from '@tanstack/react-query'
import { listDeployments } from '../api/deployments'
// SSE 失效映射（useSSEInvalidation）不含本 key，60s 轮询即为兜底；审批动作后 PendingApprovals 页
// 的既有 invalidateQueries({ queryKey: ['pending-approvals'] }) 不影响本 key，由轮询在 ≤60s 内收敛。

// 组件内（仅当有 ApprovalsView 权限时启用轮询，60s）：
const canApprove = can({ user, permissions }, PERM.ApprovalsView)
const pendingCount = useQuery({
  queryKey: ['pending-approvals-count'],
  queryFn: async () => {
    const res = await listDeployments({ status: 'pending_approval', page: 1, page_size: 1 })
    return res.total
  },
  enabled: canApprove,
  refetchInterval: 60_000,
})

// buildMenuItems 的待审批项改为接收 count：
items.push({
  key: '/deployments/pending-approvals',
  icon: <AuditOutlined />,
  label: (pendingCount.data ?? 0) > 0 ? (
    <Badge count={pendingCount.data} size="small" offset={[8, 0]}>
      <span>待审批</span>
    </Badge>
  ) : (
    '待审批'
  ),
})
```

注意：`buildMenuItems` 是模块级函数，需把 `pendingCount.data` 作为参数传入（`buildMenuItems(menuCtx, pendingApprovalCount)`），避免闭包过期。

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/layouts/MainLayout.test.tsx`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add frontend/src/layouts/MainLayout.tsx frontend/src/layouts/MainLayout.test.tsx
git commit -m "feat(ux): 待审批侧栏角标——60s 轮询 total，SSE 失效联动"
```

---

### Task 5: CommandPalette 动作化

**Files:**
- Modify: `frontend/src/components/CommandPalette.tsx`
- Test: `frontend/src/components/CommandPalette.test.tsx`（追加用例）

- [ ] **Step 1: 追加失败测试**

```tsx
it('支持发起部署/待审批/设置子分区动作项', async () => {
  const { navigateMock } = renderPalette({ permissions: ['deployments:create', 'approvals:view', 'settings:manage'] })
  fireEvent.change(screen.getByRole('textbox'), { target: { value: '发起部署' } })
  fireEvent.click(screen.getByTestId('command-label'))
  expect(navigateMock).toHaveBeenCalledWith('/deployments')
  // 设置子分区直达
  fireEvent.change(screen.getByRole('textbox'), { target: { value: '用户管理' } })
  fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Enter' })
  expect(navigateMock).toHaveBeenCalledWith('/settings?tab=users')
})
```

（沿用该测试文件既有的 renderPalette/navigateMock 工具；若无则补充。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd frontend && npx vitest run src/components/CommandPalette.test.tsx`
Expected: FAIL（无「发起部署」项；环境外动作不存在）

- [ ] **Step 3: 实现**

`CommandPalette.tsx`：

```tsx
// PAGE_ITEMS 增加动作项（权限对齐 MainLayout/SettingsPage）：
{ key: 'act-deploy', group: '动作', icon: <RocketOutlined />, label: '发起部署', path: '/deployments', permAny: [PERM.DeploymentsCreate] },
{ key: 'act-build', group: '动作', icon: <CaretRightOutlined />, label: '触发构建', path: '/pipelines', permAny: [PERM.PipelinesTrigger] },
// 设置子分区（permAny 与 SettingsPage tabs 的 canManage/canUsers 对齐）：
{ key: 'set-users', group: '设置', icon: <UserOutlined />, label: '用户管理', path: '/settings?tab=users', permAny: [PERM.UsersManage] },
{ key: 'set-roles', group: '设置', icon: <TeamOutlined />, label: '角色管理', path: '/settings?tab=roles', permAny: [PERM.SettingsManage] },
{ key: 'set-ldap', group: '设置', icon: <CloudOutlined />, label: 'LDAP 配置', path: '/settings?tab=ldap', permAny: [PERM.SettingsManage] },
{ key: 'set-jenkins', group: '设置', icon: <ToolOutlined />, label: 'Jenkins 配置', path: '/settings?tab=jenkins', permAny: [PERM.SettingsManage] },
{ key: 'set-gitlab', group: '设置', icon: <BranchesOutlined />, label: 'GitLab 仓库', path: '/settings?tab=gitlab', permAny: [PERM.SettingsManage] },
{ key: 'set-credentials', group: '设置', icon: <KeyOutlined />, label: '镜像凭证', path: '/settings?tab=credentials', permAny: [PERM.SettingsManage] },
{ key: 'set-build-cred', group: '设置', icon: <SafetyOutlined />, label: '构建凭证', path: '/settings?tab=build-credentials', permAny: [PERM.SettingsManage] },
{ key: 'set-base-images', group: '设置', icon: <BlockOutlined />, label: '基础镜像', path: '/settings?tab=base-images', permAny: [PERM.SettingsManage] },
{ key: 'set-takeover', group: '设置', icon: <ImportOutlined />, label: '接管存量应用', path: '/settings?tab=takeover', permAny: [PERM.DeploymentsCreate] },
```

- `GROUP_ORDER` 改为 `['动作', '页面', '应用', '环境', '设置']`；「页面」组中原「系统设置」项保留（无 tab 时进首 tab）。
- `run()` 无需改动：`navigate('/settings?tab=users')` 本就生效（react-router 接受 path+query 字符串）。
- 环境项带定位：`envItems` 的 `path` 改 `/environments?highlight=${e.id}`（Environments 页本期不强处理高亮，参数先行，属向后兼容增量）。
- placeholder 改 `搜索动作、页面、应用、环境…（↑↓ 选择，Enter 跳转）`。

- [ ] **Step 4: 跑测试确认通过**

Run: `cd frontend && npx vitest run src/components/CommandPalette.test.tsx`
Expected: PASS（既有用例 + 新用例）

- [ ] **Step 5: Commit**

```bash
git add frontend/src/components/CommandPalette.tsx frontend/src/components/CommandPalette.test.tsx
git commit -m "feat(ux): 命令面板动作化——发起部署/触发构建/设置子分区直达"
```

---

### Task 6: 筛选状态 URL 化 + 搜索清除联动 + 构建历史按应用过滤

**Files:**
- Modify: `frontend/src/pages/applications/ApplicationListPage.tsx:31-38,215-222`
- Modify: `frontend/src/pages/PipelineConsole.tsx:35-38,199-213,226`
- Modify: `frontend/src/pages/DeploymentHistory.tsx:62-72`（app/env/page 补进 URL）
- Modify: `frontend/src/pages/Artifacts.tsx:451-459`（搜索清除联动）
- Test: 各页既有测试文件追加用例（无测试文件的页面以 tsc + 手动验收为主）

- [ ] **Step 1: ApplicationListPage URL 化 + 清除联动**

```tsx
import { useSearchParams } from 'react-router-dom'

// 替换 params useState：
const [searchParams, setSearchParams] = useSearchParams()
const params = {
  q: searchParams.get('q') ?? '',
  environment_id: searchParams.get('environment_id') ?? undefined,
  namespace: searchParams.get('namespace') ?? undefined,
  page: Number(searchParams.get('page') ?? 1),
  page_size: Number(searchParams.get('page_size') ?? 10),
}
const setParams = (updater: (p: typeof params) => typeof params) => {
  const next = updater(params)
  const sp = new URLSearchParams(searchParams)
  const entries: Record<string, string | undefined> = {
    q: next.q || undefined,
    environment_id: next.environment_id,
    namespace: next.namespace,
    page: next.page === 1 ? undefined : String(next.page),
    page_size: next.page_size === 10 ? undefined : String(next.page_size),
  }
  for (const [k, v] of Object.entries(entries)) {
    if (v) sp.set(k, v)
    else sp.delete(k)
  }
  setSearchParams(sp, { replace: true })
}

// 搜索框清除联动（onChange 空串时立即清 q 并回第 1 页）：
onChange={(e) => {
  setSearchText(e.target.value)
  if (!e.target.value) setParams((p) => ({ ...p, q: '', page: 1 }))
}}
```

- [ ] **Step 2: Artifacts 制品搜索清除联动**

```tsx
// ArtifactList 组件（451 行区域）Input.Search 加受控 value 与 onChange：
const [searchInput, setSearchInput] = useState('')
<Input.Search
  allowClear
  placeholder="搜索文件名/版本"
  value={searchInput}
  onChange={(e) => {
    setSearchInput(e.target.value)
    if (!e.target.value) {
      setPage(1)
      setSearch('')
    }
  }}
  onSearch={(v) => {
    setPage(1)
    setSearch(v.trim())
  }}
/>
```

- [ ] **Step 3: DeploymentHistory app/env/page 补进 URL**

把 `applicationId/environmentId/page/pageSize` 四个 useState 改为从 `searchParams` 读取（`application_id/environment_id/page/page_size`），写入口统一走既有 `updateFilters`（已支持任意 key），Select onChange 改调 `updateFilters({ application_id: v, page: undefined })`（清筛选时同步回第 1 页：`page: undefined`）。分页 onChange 同样走 `updateFilters`。

- [ ] **Step 4: PipelineConsole 应用选择联动构建历史 + page 进 URL**

```tsx
// applicationId 与 page 从 URL 读取（application_id/page 参数），与 status/created_after 同一模式
import { getApplicationPipeline } from '../api/pipelines'

// 应用选中时解析对应 pipeline id（queryKey 与 PipelinePanel 的 ['pipeline', applicationId] 完全一致，天然共享缓存）：
const pipelineForFilter = useQuery({
  queryKey: ['pipeline', applicationId],
  queryFn: () => getApplicationPipeline(applicationId!),
  enabled: !!applicationId,
  retry: false,
})

// 历史查询加 pipeline_id（后端 PipelineRunListFilter 已支持）：
queryKey: ['pipeline-runs-all', { statusParam, createdAfterParam, endTimeParam, pipelineId: pipelineForFilter.data?.id, page }],
queryFn: () =>
  listPipelineRuns({
    status: statusParam,
    created_after: createdAfterParam,
    pipeline_id: pipelineForFilter.data?.id, // 未解析完成时先不过滤（undefined 即全量）
    page,
    page_size: pageSize,
  }),

// 历史卡标题同步：「构建历史（全部应用）」→ applicationId ? `构建历史 · ${应用名}` : '构建历史（全部应用）'
// 「按应用操作」Select 的 onChange 同时 setSearchParams 写回 application_id
```

注意：`getApplicationPipeline` 对无流水线应用会 404——`retry: false` 且 `pipelineForFilter.data` 为 undefined 时历史表不过滤（与现状一致），PipelinePanel 自己的错误分支（Task 2）已处理展示。

- [ ] **Step 5: 验证**

Run: `cd frontend && npx vitest run && npx tsc --noEmit`
Expected: PASS（DeploymentHistory.test 既有用例若依赖 app/env 为 state 的行为需同步调整断言）
手动验收：筛选后刷新页面条件保留；浏览器后退恢复上一筛选。

- [ ] **Step 6: Commit**

```bash
git add frontend/src/pages/applications/ApplicationListPage.tsx frontend/src/pages/PipelineConsole.tsx frontend/src/pages/DeploymentHistory.tsx frontend/src/pages/Artifacts.tsx
git commit -m "feat(ux): 列表筛选 URL 化、搜索清除联动、构建历史按应用过滤"
```

---

### Task 7: 确认弹窗 loading 统一

**Files:**
- Modify: `frontend/src/pages/Environments.tsx:263-273`
- Modify: `frontend/src/components/pipeline/editor/PipelineEditor.tsx:381-394`

- [ ] **Step 1: 实现**

Environments 删除 Popconfirm：

```tsx
okButtonProps={{ danger: true, loading: deleteMutation.isPending }}
```

PipelineEditor 保存 Popconfirm：

```tsx
<Popconfirm
  title="以画布当前内容全量保存编排？"
  description="阶段名写入节点配置；空阶段不会被保存；删除的节点若已被运行引用将归档保留"
  okButtonProps={{ loading: saveMutation.isPending }}
  onConfirm={() => saveMutation.mutate()}
>
```

- [ ] **Step 2: 验证**

Run: `cd frontend && npx vitest run src/components/pipeline/editor/PipelineEditor.test.tsx && npx tsc --noEmit && npx eslint src --max-warnings 2`
Expected: PASS

- [ ] **Step 3: Commit**

```bash
git add frontend/src/pages/Environments.tsx frontend/src/components/pipeline/editor/PipelineEditor.tsx
git commit -m "fix(ux): 破坏性确认按钮补 loading，防慢网连点"
```

---

### Task 8: 批次回归与收尾

- [ ] **Step 1: 全量前端回归**

Run: `cd frontend && npx tsc --noEmit && npx vitest run && npx eslint src --max-warnings 2`
Expected: tsc 0 错误；vitest 全过（≥401 + 新增用例）；eslint ≤2 既有 react-refresh warning

- [ ] **Step 2: 手动冒烟（npm run dev）**

- 改角色 → 确认弹窗出现 → 确认生效
- 断网/停后端 → PipelineConsole 选应用 → PipelinePanel 显示错误+重试
- ⌘K → 「发起部署」「用户管理」可直达
- 空库环境 → 各列表空态 CTA
- 待审批造 1 条 → 侧栏出现角标

- [ ] **Step 3: 汇报批次完成**

无 commit（各任务已独立提交）。

---

## 执行记录（2026-11-02 完成）

15 commits（3662d9de..affb7c7f），全部通过双阶段审查 + 整批终审 READY。
验证：vitest 411/411（两次全量稳定）、tsc 0 错、eslint 0 error / 3 既有 warning。

### 超 plan 的正确增强
- PipelinePanel 404（未配置流水线）走 EmptyState 引导而非错误告警（9b655033）
- 角色确认弹窗改 onSuccess 异步关闭——失败保持上下文可重试（2e801cff）
- 确认气泡 mutateAsync 化——loading 真实生效（8d5a8a20）
- 审批角标接 SSE 即时失效（8ba8173b）；URL 分页参数守卫 utils/params.ts（3049be48）

### 遗留（非阻塞，供批次 4 或后续处理）
1. 登出未 queryClient.clear()：跨账号缓存残留（审批角标/主列表同病，属全局行为改动）
2. eslint warning 基线实为 3 个（RunTimeline.tsx:49 为历史漏计，非本批引入）
3. pageParam 只守下限，page_size 无上限守卫
4. DeploymentHistory status/startTime/endTime useState+URL 双源冗余，浏览器后退 UI 与 URL 脱节
5. spec 1.5「发起部署携带 application 参数」裁剪为纯导航（应用项本就直达详情页）；环境 highlight 参数先行、页面本期不消费
