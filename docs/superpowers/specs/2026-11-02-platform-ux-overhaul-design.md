# 全平台体验提升设计（前端 + 后端）

日期：2026-11-02
状态：已确认批次方案，待用户审阅明细
前置：三路并行体检（前端交互 17 项 / 前端性能 11 项 / 后端接口 12 项），共 40 项发现

## 背景与目标

- 平台已有完整功能与安全基线（危险操作确认、权限禁用提示、SSE 退避、服务端分页、retention），本轮不补功能，专注**体验**。
- 用户画像：开发者自助部署为主 + 运维管理，混合均衡；观感与流畅度要求高。
- 视觉方向已确认：**A · 亮色精修**——保留现有亮色玻璃底座（`frontend/src/theme/tokens.ts` 蓝色系 + `motion.css`），不推翻，靠精致度与一致性提升。
- 改动尺度：大改不限（页面结构可调），但本轮所有项均不需要推翻性重构。

## 非目标

- 不做深色主题 / 双主题（复检触发条件：出现明确的深色需求）。
- 不做新功能模块，不改 API 业务语义（仅性能与响应形状优化）。
- 不动 DAG 引擎调度逻辑、审批流逻辑、加密/迁移/leader 等上轮评审已修复项。

---

## 批次 1 · 操作安全与反馈（前端交互）

### 1.1 角色变更加确认与清空校验（P0）
- 位置：`frontend/src/pages/settings/UserManagement.tsx:143-159`
- 现状：表格内 Select 改角色 `onChange` 直接 mutate，无确认；清空全部角色被 `value.length ? value : [record.role]` 静默回填。
- 方案：变更改为确认 Modal（展示用户名 + 前后角色 diff）后提交；清空时行内校验提示「至少保留一个角色」并禁止提交。
- 验收：改角色必见确认弹窗；清空提交被拦截且有提示；单测覆盖两路径。

### 1.2 PipelinePanel 错误/加载/空三分支
- 位置：`frontend/src/components/pipeline/PipelinePanel.tsx:363,406-409`
- 现状：`isLoading → null`，error 时落到「尚未配置流水线」误导文案。
- 方案：`isLoading → Skeleton`；`isError → Alert + 重试(refetch)`；空 → 引导文案。
- 验收：mock 接口 500 时显示错误与重试按钮，文案不再误导。

### 1.3 空态补齐（8 处）
- 位置：`pages/applications/ApplicationListPage.tsx:255`、`pages/Environments.tsx:319`、`pages/Artifacts.tsx:339,460`、`pages/settings/UserManagement.tsx:217`（及 RoleManagement/CredentialSettings/GitLabRepoSettings/BaseImageSettings/BuildCredentialSettings 同模式）、`components/pipeline/PipelinePanel.tsx:403`、`pages/DeploymentConsole.tsx:543`
- 方案：接入既有 `EmptyState` 组件，每处写「为什么空 + 下一步动作」（环境空→接入集群；应用空→新建应用 CTA；制品空→触发一次构建等）。EmptyState 的 action 改传 `navigate`（消灭 `window.location.assign` 整页刷新：`DeploymentHistory.tsx:373`、`PendingApprovals.tsx:319`）。
- 验收：上述页面空数据时统一呈现引导空态；无整页刷新跳转。

### 1.4 待审批全局角标
- 位置：`frontend/src/layouts/MainLayout.tsx:59-87`（Sider 菜单）、`48-57`（Header）
- 方案：菜单「待审批」项加 Badge；数据用 react-query 轮询 `listDeployments({status:'pending_approval'}, page_size:1)` 取 total；SSE `deployment.updated` 已有失效机制复用。
- 验收：有待审批单时侧栏出现数字角标；审批后消失。

### 1.5 CommandPalette 动作化
- 位置：`frontend/src/components/CommandPalette.tsx:35-51,105-137`
- 方案：CommandItem 增加 `action` 类型；新增「发起部署（携带 application 参数跳 `/deployments?application=<id>`）」「触发构建」「待审批」「设置子分区（`/settings?tab=…` 按权限注入）」；环境项携带定位参数而非一律跳列表。
- 验收：⌘K 可直接进入发起部署/待审批/设置指定 tab；环境搜索直达该环境上下文。

### 1.6 筛选状态进 URL + 搜索清除联动 + 构建历史按应用过滤
- 位置：`pages/applications/ApplicationListPage.tsx:31-37,215-222`、`pages/PipelineConsole.tsx:37,199-213`、`pages/DeploymentHistory.tsx:62-72`（该页 app/env/page 仍是 state，status/时间在 URL，两套行为）、`pages/Artifacts.tsx:451-459`
- 方案：筛选统一 `useSearchParams` 化（复制 `DeploymentHistory.updateFilters` 模式）；Input.Search 清空（onChange 为空串）即同步清过滤并回第 1 页；PipelineConsole 应用 Select 同时作为下方构建历史的过滤条件。
- 验收：筛选后刷新/前进后退/跳详情返回均保留；点 × 立即清过滤；选应用后历史表只显示该应用的构建。

### 1.7 确认弹窗 loading 统一
- 位置：`pages/Environments.tsx:263-273`、`components/pipeline/editor/PipelineEditor.tsx:381-394`（对照正确示范 `Artifacts.tsx:220`）
- 方案：Popconfirm/Modal 确认按钮统一 `okButtonProps={{ loading: mutation.isPending, danger: true }}`。
- 验收：慢请求下确认按钮进入 loading 且不可连点。

---

## 批次 2 · 流畅度（前端性能）

### 2.1 LogViewer 虚拟化 + ANSI 解析缓存 + 增量渲染（P0）
- 位置：`frontend/src/components/LogViewer.tsx:169-209`（全量 DOM、逐行重解析、强制滚动）、`src/utils/ansi.ts:34-82`、调用方 `BuildLogDrawer.tsx:171`（WS 每帧 `[...prev, c]` 全表重渲）、`NodeLogDrawer.tsx:56`、`BuildLogDrawer.tsx:110-113`（2s 轮询全量替换）
- 方案：
  - 引入轻量虚拟滚动（自实现 windowing 或 `virtua`，避免重依赖）；
  - `parseAnsiLine` 结果按行缓存（行内容不可变）；
  - 追加帧仅渲染新增行；全量替换路径（轮询）做行 diff 或仅在该模式保留全量但走缓存；
  - 搜索 200ms debounce，`lines.join`/`scrollTop=scrollHeight` 移出渲染路径（仅在追加且位于底部时滚动）。
- 验收：3 万行日志滚动 60fps（手动验证）；实时流期间输入搜索不冻结；既有 LogViewer 测试全过 + 新增虚拟化行为测试。

### 2.2 PipelineRunView 引用保持 + 节点 memo（P0）
- 位置：`frontend/src/components/pipeline/view/PipelineRunView.tsx:196-213`（models useMemo 依赖 statusOverride/selectedId）、`:60-143`（toFlowModels 全量新建）、`RunNode.tsx:19`（未 memo）
- 方案：状态 merge 时保留未变化节点的对象与 `data` 引用（仅替换状态变化节点）；选中态改用 xyflow 内置 `selected`；`RunNode`/`StageNode` 加 `React.memo`。
- 验收：单节点状态推送时其余节点不重渲染（用 React Profiler 或渲染计数断言）；点击选中不再触发全画布重算。

### 2.3 编辑器拖拽引用稳定
- 位置：`frontend/src/components/pipeline/editor/useStagedFlow.ts:127-136`（onNodesChange 仅 bumpDrag）、`:86-119`（flowNodes memo 依赖 dragTick，每 tick 重建全部节点与 data）
- 方案：拖动中仅替换被拖节点 position 引用，其余节点复用旧对象；`data` 引用与 config 绑定（config 不变则稳定）；CanvasNode 加 memo。
- 验收：拖动时仅被拖节点重渲染；undo/redo 与保存行为不变（既有测试通过）。

### 2.4 nowTick 下沉叶子组件
- 位置：`frontend/src/components/pipeline/view/PipelineRunView.tsx:229-234,252-259,360`
- 方案：耗时文本抽成自 tick 的叶子组件 `<ElapsedTicker>`；RunTimeline 内部按秒刷新可见行；顶层不再每秒 setState。
- 验收：运行中页面顶层每秒不再全树渲染（渲染计数断言）。

### 2.5 Dashboard 失效去抖
- 位置：`frontend/src/api/useSSEInvalidation.ts:17-35`（每条 deployment 事件失效 dashboard-overview/activity/trends/dora）
- 方案：dashboard-* 聚合 key 失效加 5-10s 去抖窗口（窗口内多事件合并一次 refetch）。
- 验收：单次部署生命周期（5-8 事件）内 dashboard 聚合接口至多重拉 1-2 次（网络计数断言）。

### 2.6 轮询降频与条件化
- 位置：`pages/DeploymentHistory.tsx:112-122`、`pages/PipelineConsole.tsx:54-58`（active 时 3s）、`components/pipeline/BuildLogDrawer.tsx:140-144`（2s）、`components/pipeline/PipelineStages.tsx:37,45`、`pages/takeover/TakeoverHistory.tsx:20`（无条件 15s）
- 方案：SSE 连接健康（近 N 秒有心跳/事件，`sse.ts` 已有状态）时轮询降为 15-30s；TakeoverHistory 按 `tasks.some(running)` 条件轮询。
- 验收：SSE 正常时网络面板无 3s 高频轮询；断连时兜底轮询仍生效。

---

## 批次 3 · 后端响应速度

### 3.1 部署触发异步化（P0）
- 位置：`backend/internal/service/deployment_service.go:374`（K8s Secret）、`:404-406` + `deployment_gitops.go:282-311`（ArgoCD EnsureApplicationSafe，15s 超时）、`deployment_gitops.go:324-379`（接管首部署 dryRun 链）
- 方案：复用「先落库 pending 再调外部 + `finish()` 补偿」既有结构（同审批通过路径 `ExecuteApprovedDeployment`），把 `ensureRegistryPullSecret + EnsureApplicationSafe` 移入后台 goroutine，接口立即返回 record；失败走既有补偿与事件。
- 验收：mock ArgoCD 慢响应时触发接口 <500ms 返回；失败状态正确落库并推送事件；既有集成测试全过。

### 3.2 部署状态 ArgoCD 调用加缓存
- 位置：`backend/internal/service/deployment_service.go:778-807`（GetDeploymentStatus → 实时双调）
- 方案：live status 加 3-5s TTL + singleflight（参照 `internal/dashboard/service.go:20` externalCacheTTL 模式）。ResourceTree 不拆接口（工作负载 diff 确认流程 40901 依赖它），同样纳入 TTL 缓存。
- 验收：3s 内重复请求只打一次 ArgoCD（mock 计数）；ArgoCD 抖动时详情页仍能返回缓存状态。

### 3.3 Jenkins 触发快返回 + GitRefs 缓存
- 位置：`backend/internal/service/pipeline_service.go:445`（请求路径同步等待队列）+ `internal/jenkins/client.go:248-275`（resolveQueue 10s）；`pipeline_service.go:283-290`（ListBranches+ListTags 无缓存，对照 `application_service.go:551-566` imageTagCache 30s）
- 方案：TriggerBuild 拿到 queue URL 即返回 run（构建号由既有轮询回填 `UpdateRunStatusIfActive` 承担）；分支/Tag 复用 imageTagCache 模式加 30-60s TTL。
- 验收：Jenkins 排队时触发接口 <1s 返回 run 记录且最终构建号正确回填；连续两次打开分支下拉只打一次 GitLab。

### 3.4 SSE 跨副本 + 断线补偿
- 位置：`backend/internal/eventbus/sse.go:17-18`（仅 leader）、`backend/internal/handler/sse_handler.go:20-21`（60s 兜底）、`:100-115`（未处理 Last-Event-ID）
- 方案：SSE hub 接 Redis Pub/Sub 跨副本广播（注释已预留）；Last-Event-ID 重放：按 `platform_events` 时间窗补发 deployment/pipeline 主题事件（幂等，前端 react-query 失效兜底）。
- 验收：双副本下连非 leader 副本实时收到事件；断线 30s 重连后补发期间事件（前端列表自动刷新）。

### 3.5 部署全局并发上限 + 排队反馈
- 位置：`backend/internal/service/deployment_service.go:267-272`（仅 app+env 互斥）
- 方案：全局信号量（默认 max 10 in-flight，可配）；超出进入 pending 队列，响应/列表暴露排队位次；前端部署列表展示「排队中 #N」（批次 1 的 Badge 基础设施可复用）。
- 验收：并发 15 个触发时 10 个执行 5 个排队；队列按序执行；列表可见排队位次。

### 3.6 索引补充（2 个）
- `(status, created_at)` 于 platform_events（`repository/platform_event_repository.go:106-112` 清理子查询；migration 新增）
- `(application_id, environment_id, created_at DESC)` 于 deployment_records（`repository/deployment_repository.go:83-127` 列表主查询）
- 验收：migration up/down 对称；`EXPLAIN` 确认走索引（集成测试断言或手动验证记录在 PR）。

### 3.7 Dashboard 环境健康并行化
- 位置：`backend/internal/dashboard/service.go:271-291`（环境间串行外部调用，最坏 N×6s）
- 方案：环境间并行（限流 4，参照 `application_runtime.go:47`）+ singleflight 防击穿。
- 验收：10 环境 + mock 慢 K8s 时接口 <8s 返回（原最坏 60s）；TTL 内重复请求不触发刷新。

### 3.8 应用下拉轻量化
- 位置：后端补 `GET /applications/options`（仅 id+name，大 page_size，按权限过滤）；前端 `src/api/applications.ts:37-48` 串行分页遍历（5 处调用方）改用 options 接口。
- 验收：应用 >100 时各页下拉首屏无串行瀑布；权限过滤与列表接口一致。

### 3.9 ApplicationArtifacts 后端过滤
- 位置：`frontend/src/components/artifact/ApplicationArtifacts.tsx:34-44`（全仓库全量拉取后前端 filter，无上限）
- 方案：制品列表接口支持 `application_id` 过滤参数；前端改服务端过滤 + 保留页数上限保护。
- 验收：应用详情制品页请求数与数据量显著下降；空态/错误态走批次 1 统一组件。

---

## 批次 4 · 精修打磨（P2 打包）

前端：
1. `<RelativeTime>` 统一组件：相对时间 + Tooltip 绝对值 + 自动刷新；替换 `DeploymentHistory.tsx:181`、`PipelineConsole.tsx:83`、`ApplicationListPage.tsx:166` 等裸 format 与 `Dashboard.tsx:582,785` 无 Tooltip 的 fromNow（正确示范：`PendingApprovals.tsx:284-287`）。
2. 状态语义统一：`BuildLogDrawer.tsx:19-25` 本地映射删除，复用 `StatusTag`/`BUILD_STATUS_TEXT`（pending 恢复蓝色脉冲语义）。
3. 表格客户端排序：部署时间/耗时列加 `sorter`（`DeploymentHistory`、`PipelineConsole` 先做两处）。
4. ApplicationDetail tab 进 `?tab=` + 错误态加返回/重试（`pages/applications/ApplicationDetail.tsx:31,54-55`）。
5. 环境新建 Modal 按「集群连接 / ArgoCD / 镜像仓库 / 审批策略」Divider 分组 + 失败 `scrollToField`（`pages/Environments.tsx:577-663`）。
6. ⌘K 按平台显示（Windows 显 Ctrl）+ 面板已开时再按关闭（`MainLayout.tsx:249`、`CommandPalette.tsx:71-80`）。
7. 登录表单 `autoComplete="username/current-password"`（`LoginPage.tsx:150`）。
8. 审批剩余时间倒计时（`PendingApprovals.tsx:49-55` → `Statistic.Countdown` 或 30s ticker）。
9. mutation loading 行级隔离（`TakeoverTaskPage.tsx:278,209` → `variables` 对比行 id，示范 `Artifacts.tsx:208-210`）。
10. Header 未收录路由补 pageTitles（`MainLayout.tsx:92-100`）。
11. 焦点样式改专用 class，去掉内联 style 字符串匹配（`theme/motion.css:481`）。
12. LogViewer 搜索 Enter 跳转下一匹配（`LogViewer.tsx:151-215`）。

后端：
13. takeover 任务列表套统一 ListResult 信封（`service/takeover_service.go:506-530`）。
14. SSE 事件透传既有 payload 字段（image_tag/operator/namespace/environment_name，`handler/sse_handler.go:108-113`），前端列表行内直接更新省一次 RTT。
15. 权限缓存过期项清理（`service/permission_service.go:74-76` 懒清理或 sweep）。
16. takeover 列表读路径移出 `RecoverStaleItemSync` 写操作（`service/takeover_service.go:507` → leader 周期扫描）+ `takeover_items` 补 `(sync_status, updated_at)` 索引。
17. 环境列表 counts 装配加 60s 缓存（`service/environment_service.go:146-176`）。

---

## 验证策略

- 每批次完成即跑：前端 `tsc --noEmit` + `vitest run` + `eslint`；后端 `go build/vet/test ./internal/...`；涉及后端的批次跑集成测试（`TEST_DB` 本地可用）。
- 批次 2 的性能项用渲染计数/网络计数断言写进测试；日志虚拟化做一次 3 万行手动验证。
- 批次 3 的异步化/排队/SSE 补偿以集成测试为主（mock 外部系统慢响应）。
- 全部完成后 Docker 镜像重建 + compose 部署回归（`localhost:8081/healthz`、`localhost:80`）。
- 契约漂移门禁（`contract_drift_test.go`）在批次 3 改响应形状时同步更新前端 types。

## 风险与对策

- **3.1 部署触发异步化**是行为变更（同步失败 → 异步补偿）：复用已验证的审批路径结构，事件文案补充「部署已提交」语义；前端触发后的跳转逻辑不变（已有 run 详情页）。
- **3.4 SSE Redis Pub/Sub**：Redis 不可用时退化为现行为（leader-only + 60s 轮询），不引入硬依赖。
- **2.1 虚拟滚动**改 LogViewer 核心渲染：保留旧渲染路径的类名/DOM 结构约定（测试与样式依赖），新旧行为用 feature 内部开关便于回退。
- **3.5 并发上限**默认值保守（10），配置化，不开启也保持现状可用。

## 批次间依赖

- 3.9 依赖 1.3（制品空态组件先落）。
- 3.5 的前端排队展示依赖 1.4 的轮询/失效基础设施。
- 其余项互相独立，批次内可并行。
