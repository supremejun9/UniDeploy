# 生产就绪首批阻断项实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 消除非法部署清单、错误发布收敛、WS 权限旁路、DAG 恢复/并发缺陷和制品流重读造成的上线阻断。

**Architecture:** 保留现有 Go service/repository/pipeline 分层；发布状态使用目标镜像与 CAS 收敛，DAG 使用不可变运行快照和持久化所有权。先做局部可验证修复，再进入需要接口评审的分布式执行单元，不一次性重构全引擎。

**Tech Stack:** Go、Gin、GORM、PostgreSQL、Redis、ArgoCD、Kustomize、kubeconform、现有 Go 集成测试。

**Spec:** `docs/PRODUCTION_READINESS_PLAN.md` 第 3 节 A1～A8，以及第 23 项严格清单校验。

## Global Constraints

- 本计划不授权提交、推送、部署、访问生产数据库或调整生产权限；这些动作分别确认。
- 每个单元先写失败测试并证实失败，再实现、回归和独立审查。
- 新迁移必须先确认当前最大序号；规划时最新为 0049，不能在执行时盲用 0050。
- SQL 迁移保留现有中文头与对称回滚说明；CONCURRENTLY 索引独立文件。
- 全量后端暂用 `go test -p 1 ./... -count=1`，不把共享 test_db 污染当成功能失败绕过。
- 不放宽既有镜像校验、审批、终态 CAS、取消资源回收和鉴权边界。
- 涉及 UI 才启动前端并做浏览器验证；本批不主动改 UI。
- 依赖外部工具/镜像的验证先检查可用性，不静默安装系统依赖；未执行的验证如实记录。
- 本文件是首批执行顺序与测试契约；T6 的租约协议必须先完成设计门，不把未经确认的 SQL 契约当成既定实现。

## 文件与交付边界

| 单元 | 修改范围 | 独立产物 |
|---|---|---|
| T1 | deploy/k8s/backend-deployment.yaml、postgres-statefulset.yaml、.github/workflows/ci.yml | 合法清单和严格 schema 门禁 |
| T2 | backend/internal/service/deployment_service.go 及现有部署测试 | 正确轮询与幂等恢复 |
| T3 | middleware/auth.go、ws_ticket.go、redis_ticket_store.go、WSTicket handler 及测试 | 无 scope 提权的即时校验 ticket |
| T4 | model/pipeline.go、repository/pipeline_dag_store.go、迁移和测试 | 完整运行定义快照 |
| T5 | pipeline 执行契约、engine_impl.go、executors/argocd.go、部署创建幂等边界和测试 | 复用发布的节点恢复 |
| T6 | pipeline RunStore/engine、DAG repository/service、model、main 启动恢复、迁移和测试 | 单执行者与可恢复取消 |
| T7 | service/artifact_service.go、现有制品覆盖测试 | 物理流单次写入 |

执行者先用 Glob/Grep 定位当前文件、接口及测试 helper，不根据历史行号直接修改。优先扩展已有测试文件，确有独立行为边界才新增测试文件。

## Task T1：清单修复与严格 schema 门禁（A1、A2、D23 部分）

**Consumes:** 当前 Kustomize overlays 和 postgres:15 容器配置。
**Produces:** 所有 overlay 可严格校验；目标 PostgreSQL TLS 私钥权限可实际启动。

- [ ] **Step 1：记录负向基线。** 列出 `deploy/k8s` 下全部 kustomization 入口，逐个 `kubectl kustomize <入口>` 并交给已安装 kubeconform 的 `-strict -summary` 校验；保存未知字段错误。如果工具不可用，先记录阻塞并请求允许使用现有 Go 环境运行指定版本，不直接声称验证通过。
- [ ] **Step 2：最小清单修改。** 将下面字段放在 Deployment 的 `spec.template.spec`，不是 containers 元素中：

```yaml
terminationGracePeriodSeconds: 40
```

容器生命周期改为：

```yaml
lifecycle:
  preStop:
    exec:
      command: ["sleep", "6"]
```

为 Secret 的 tls.key item 配置：

```yaml
mode: 0640
```

- [ ] **Step 3：验证镜像身份。** 核对 PostgreSQL 实际 runAsUser/fsGroup、私钥属主和权限；只有满足 root 属主且数据库组可读等 PostgreSQL 要求时保留 0640。核对后端镜像提供 sleep，否则选择该镜像可执行的等价退出等待，不提交无法运行的 hook。
- [ ] **Step 4：CI 加严格校验。** 在现有 kubeconform 调用追加 `-strict`，覆盖所有 overlay；为负向样例确认未知字段失败。E2E 的镜像发布依赖放在 D23 后续任务，不顺手扩大本提交。
- [ ] **Step 5：正向验证。** 重跑所有渲染与严格校验；在隔离容器用目标版本 PostgreSQL 和测试证书验证启动、正确 CA 成功、错误 CA/主机名失败。不可使用真实私钥作测试素材。
- [ ] **Step 6：独立审查。** 检查字段层级、权限和关停预算；记录未执行的集群滚动验证，暂不提交，等待用户确认。

## Task T2：部署轮询与恢复（A3）

**Files:** `backend/internal/service/deployment_service.go`；现有 deployment Webhook/恢复测试及 testsupport_test.go。
**Consumes:** `recordReachedTargetImage`、重建 spec 的现有方法、终态 CAS。
**Produces:** 普通部署与 GitOps 部署一致的目标校验；幂等 apply-and-track 内部边界。

- [ ] **Step 1：写失败回归。** 使用现有 fake ArgoCD 保留 POST/PUT spec 的方式，新增以下测试行为：

```text
TestDeploymentPolling_OldHealthyDoesNotSucceed
  记录目标 v2；fake 返回 current + Healthy；推进一次轮询；记录仍 running。
  fake 改为 v2 + Healthy；再次推进；记录 success，终态事件只出现一次。
TestDeploymentPolling_OldDegradedDoesNotFailTarget
  current + Degraded 不应归因于尚未落地的 v2。
TestDeploymentRecovery_StartedBeforeApply
  started_at 已有但目标未写入；恢复补执行并收敛。
TestDeploymentRecovery_AppliedBeforeTracking
  目标已写入；恢复不创建第二条记录、不覆盖终态。
```

- [ ] **Step 2：运行并确认失败。** 在 backend 目录执行 `go test ./internal/service -run 'TestDeployment(Polling|Recovery)_' -count=1`；确认失败来自目标断言，不是数据库不可用。
- [ ] **Step 3：最小实现。** startPolling 复用 recordReachedTargetImage；目标未到达时不按旧健康状态判终态。将首次启动 CAS 与后续 pull secret → EnsureApplicationSafe → 事件 → startPolling 拆开；恢复通过 rebuildSpecForRecord 调用同一幂等链路。事件重复以既有幂等机制约束，不能重复发成功事件。
- [ ] **Step 4：中断窗口回归。** 覆盖写入前、写入后、跟踪前；确保审批中不提前执行、终态不复活、reconciler/Webhook 不倒退。
- [ ] **Step 5：运行部署相关测试与 service 包测试，独立 Go 审查后等待提交确认。**

## Task T3：WS ticket 鉴权边界（A4）

**Files:** `backend/internal/middleware/{auth,ws_ticket,redis_ticket_store}.go`、对应测试，以及实际 WSTicket handler。
**Consumes:** `UserValidator.ValidateTokenUser(context.Context, string, int)`。
**Produces:** TicketStore 全部实现携带 token version；ticket 消费重新鉴权。

计划接口统一为：

```go
Issue(userID, username, role string, tokenVersion int) (string, error)
Consume(ticket string) (userID, username, role string, tokenVersion int, ok bool)
```

- [ ] **Step 1：先写失败测试。** read/deploy API Token 获取 ws-ticket 返回 403；签票后禁用、删除、改 token version，WS 握手拒绝；用户改角色后使用最新角色。内存与 Redis 测试均覆盖 version 往返、过期和一次消费。
- [ ] **Step 2：运行。** 在 backend 执行 `go test ./internal/middleware ./internal/handler -run 'Ticket|AuthWS|TokenScope' -count=1`，确认出现行为失败。
- [ ] **Step 3：实现。** `/api/v1/ws-ticket` 加入 sensitiveReadPrefixes，handler 再检查 CtxTokenScopes；setAuthContext 写 token version；payload 增 `v` 字段；同步更新 Redis、内存、fake 与调用者。AuthWS 消费后调用 validator，禁止继续信任票据里的旧角色。
- [ ] **Step 4：验证。** 新旧票据跨版本问题按 60 秒短 TTL 明确处理；不得将缺 v 默认为当前合法版本而绕过校验。测试 validator 不可用/失败时拒绝，保持 Redis 故障 fail-closed。
- [ ] **Step 5：完整 middleware/handler 测试与安全审查，通过后等待提交确认。**

## Task T4：DAG 不可变运行快照（A5）

**Files:** model/pipeline.go、repository/pipeline_dag_store.go、现有 repository/engine 测试、下一个空闲 SQL 迁移。
**Consumes:** 首次运行定义与合并后的 run.Parameters。
**Produces:** 恢复不再依赖可变 pipeline_nodes；可区分 NULL 历史快照与空依赖。

- [ ] **Step 1：写失败测试。** 首次加载后修改节点 config/type/depends_on/timeout，归档或删除定义，再 LoadRunGraph；断言原始图、超时、配置不变。图级变量修改也不能改变已触发运行。
- [ ] **Step 2：运行 repository 和 pipeline 定向测试，确认当前实现会漂移。**
- [ ] **Step 3：迁移与模型。** 新增 nullable depends_on JSONB、timeout_seconds INT；根据当前字段语义选择对应 Go 类型，不能用空数组判断“无快照”。在同一初始化事务保存完整快照；检查运行创建与首次调度之间是否仍可漂移，优先在触发事务冻结。
- [ ] **Step 4：恢复读取。** 已有快照从 run_nodes 重建 defs；历史 NULL 才读旧定义。历史定义已删除时明确失败并记录可处置原因，禁止默默构造空图成功。冻结图级变量合并结果，不再每次读最新 pipeline.variables。
- [ ] **Step 5：验证迁移。** 空库、现用 schema 副本、二次启动、历史 NULL 与合法空 depends_on；运行 repository/engine 测试并独立数据库和 Go 审查。

## Task T5：ArgoCD 节点恢复与创建幂等（A6）

**Files:** pipeline 执行接口与 TaskContext 定义、engine_impl.go、executors/argocd.go、argocd_wait_test.go，以及部署创建相关服务/迁移（仅需要持久化幂等键时）。
**Consumes:** T4 的稳定 node/run 标识、现有 ExternalRef 和部署记录。
**Produces:** 可恢复执行器契约、TaskContext.ResumeRef，以及同一节点发布创建幂等。

- [ ] **Step 1：写失败测试。** 已有 ExternalRef 的 running argocd_deploy 恢复后 CreateDeployment 调用次数为 0，等待原记录并输出原 DEPLOYMENT_ID；成功/失败/拒绝/审批中四种状态分别覆盖。Job 执行器仍先回收再重跑。
- [ ] **Step 2：补崩溃窗口测试。** 模拟创建部署成功、SetExternalRef 持久化前崩溃；再次启动同一节点只能找到原部署，不能新增。
- [ ] **Step 3：运行。** 在 backend 执行 `go test ./internal/pipeline/... -run 'Resume|Restor|Argo' -count=1`，连同服务幂等测试确认失败。
- [ ] **Step 4：实现。** 用明确的可恢复能力标记接口分流；恢复节点携带 ResumeRef，排除于 cancelRestoredExternal。argocd_deploy 复用原记录并验证目标 app/env 归属；无引用路径用 NodeRunID 关联的唯一幂等键创建/查回部署。是否显式重试允许新发布必须和重试代次一起定义，不能永久复用失败部署。
- [ ] **Step 5：验证。** 等待取消不等于回滚已发生的业务部署；节点超时、审批等待、进程重启语义一致。跨节点不得复用他人引用。运行 pipeline/service 回归，独立审查后等待提交确认。

## Task T6：DAG 单执行者与跨副本取消（A7）

**Files:** engine_impl.go、实际 RunStore 接口、repository/pipeline_dag_store.go、service/pipeline_dag_ops.go、恢复任务启动位置、model/pipeline.go、迁移与测试。
**Consumes:** T4/T5 的快照和恢复语义。
**Produces:** 原子重试、租约代次约束、自动接管与跨副本取消。

### 设计门：先评审再编码

- [ ] 定义 owner_id、heartbeat_at、单调增长 lease generation；owner 必须区分进程启动实例，不能仅用可能重复的主机名。
- [ ] 认领、续租与过期判断使用数据库时间；明确 heartbeat 间隔、过期阈值、数据库短故障预算，测试中可注入短周期，生产值按演练确认。
- [ ] 明确失租者停止调度、取消 ctx，并以 generation 限制节点/主记录落库。外部副作用不能只靠数据库 fencing 宣称 exactly-once，必须结合 T5 幂等和 Job 唯一身份。
- [ ] 明确重试由哪一层唯一执行 PrepareRunRetry，API 与 engine 不得重复重置；成功认领和重试代次如何原子关联。
- [ ] 明确持久化取消请求和最终 aborted 的区别，避免取消请求被节点成功竞态覆盖；恢复扫描周期与接管规则写入测试。

### 测试与实施

- [ ] **Step 1：先写并发失败测试。**

```text
TestPrepareRunRetry_ConcurrentWinnerOnly
  两事务并发；仅一方 true，失败方不重置 winner 已运行节点。
TestEngineRun_DuplicateLocalRejected
  同 run 重入；第二次拒绝，不能覆盖 cancels 或删除第一方 cancel。
TestRunLease_TwoOwnersOneWinner
  两实例认领；仅一方可调度。
TestRunLease_StaleOwnerCannotPersist
  A 停顿→B 接管→A 恢复；A 的节点/终态更新被拒。
TestDAGCancel_CrossReplica
  B 收取消→A 观察请求并停止任务→最终 aborted。
TestRunRecovery_PeriodicTakeover
  owner 崩溃但 leader 未重启；过期 run 仍会被周期扫描接管。
```

- [ ] **Step 2：运行 service/repository/pipeline 定向测试，证实竞态；不依赖固定 sleep 碰运气，用 barrier 控制事务交错。**
- [ ] **Step 3：实现局部 CAS。** PrepareRunRetry 事务先更新主行且 RowsAffected 必须为 1，失败不改节点；上层 false 返回冲突；本机注册 cancels 在副作用前占位并仅由当前注册者释放。
- [ ] **Step 4：实现评审后的租约契约。** 认领、续租、代次写校验、持久化取消和周期恢复一起交付，禁止只加 owner 字段却没有过期接管/失租 fencing。
- [ ] **Step 5：验证。** 两真实数据库连接及两个 engine 实例验证并发，补 `go test -race ./internal/pipeline/... -count=1`；数据库不可用不能绕过所有权继续启动外部任务。
- [ ] **Step 6：独立架构、Go 与数据库审查；记录真实双副本演练仍待执行，等待提交确认。**

## Task T7：制品物理内容只写一次（A8，可独立支线）

**Files:** service/artifact_service.go、现有覆盖上传测试及 storage fake。
**Consumes:** 不支持 seek 的 io.Reader、每次上传独立 storage key。
**Produces:** Save 一次，数据库事务可重试，旧内容只在事务提交后清理。

- [ ] **Step 1：写失败测试。** 首传 Exists 返回 false，但 CreateArtifact 遇到唯一冲突且 Overwrite=true；强制进入覆盖事务。断言最终字节、size、SHA-256 与原输入一致，Save 次数恰好 1。
- [ ] **Step 2：覆盖事务唯一冲突强制重试。** 第一次事务回滚、第二次成功；使用非 seek Reader，校验仅消费一次；失败事务收集的 oldKeys 不得在成功后错误删除。
- [ ] **Step 3：运行。** 在 backend 执行 `go test ./internal/service -run 'Artifact.*(Upload|Overwrite)' -count=1`，确认能复现空内容或多次 Save。
- [ ] **Step 4：最小实现。** 校验输入后 Save 唯一 key 一次，记录 size/hash；覆盖函数接收已存储元数据而非重读 Reader；事务只做加锁、查旧、软删、插入。重试重建必要的 model 状态，避免失败事务留下 ID/时间戳污染；仅提交成功事务的 oldKeys 可清理。
- [ ] **Step 5：失败路径。** 超限、仓库被删、最终 DB 失败只清理本次 key；旧行仍有效时不删旧物理文件；存储 Save 失败的部分对象清理由实际 storage 契约验证。
- [ ] **Step 6：完整制品测试与并发多轮验证，独立 Go 审查后等待提交确认。**

## 首批整体完成门槛

- [x] T1～T7 每项有失败复现和修复后通过证据，没有未解决高优先级审查发现。（各项 RED→GREEN 证据与审查结论见 PRODUCTION_READINESS_PLAN.md 批次 A 落地状态及 SDD 台账；A8 由 ecc:go-reviewer 通过，0 Critical/Important）
- [ ] 所有 overlay 严格 schema 校验通过；目标 PostgreSQL 镜像权限验证通过。（overlay kubeconform -strict dev/prod/base 19/19 通过、已入 CI；目标镜像实际启动验证属真实环境门槛，未执行）
- [x] 在 backend 执行 `go test -p 1 ./... -count=1`、`go vet ./...`、`go build ./...`；race 至少覆盖修改的引擎代码。（2026-11-14 全过；首轮全量曾红：契约漂移测试拦截 A6 新增 idempotency_key 未同步前端类型，修复后 integration 全包复跑通过；-race pipeline/repository/executors 全绿）
- [x] 检查 git diff，只有授权范围内变更；不自动 git add、commit 或 push。（工作区干净，批次提交 fd6f7a19…9d5b32e5 + 契约漂移修复待确认）
- [x] 更新总路线图时分别记录”实现/审查/测试/演练/部署”，不提前勾掉真实环境门槛。（批次 A 第 1～8 项各加落地状态行 + 整体门槛核查小节）

## 执行方式建议

推荐子代理分单元实施：先 T1，经测试与审查后再继续；T2/T3/T7 可以在隔离工作区并行，T4→T5→T6 串行。也可在本会话按相同关卡顺序执行。无论哪种方式，生产操作与提交仍需单独授权。
