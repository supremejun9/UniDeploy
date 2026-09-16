# 任务包 02：状态机集中与回滚改序（R05+R09，修复静默回滚 Blocker）

## 目标

1. 回滚路径当前"先调 ArgoCD 后写库"（`deployment_service.go:436-465` 附近）：SyncApplication 成功而后续 `Create` 失败时，生产已回滚但平台无记录。改为与部署主路径一致的"先落库 pending、失败补偿收敛"模式。
2. 部署状态准入判断散落 4 处、终态字符串两处独立判定，集中为单一状态机。

## 现状证据（先重新定位）

- 回滚顺序反例：`backend/internal/service/deployment_service.go` RollbackDeployment 中 `patchOrEnsureApplication`+`SyncApplication` 先于 `MarkLaterSuccessAsRolledBack` 与 `deploys.Create`。
- 准入判断散落：sync 白名单（deployment_repository.go）、approve 转换（deployment_service.go ExecuteApprovedDeployment）、轮询判定（deployment_service.go 轮询 switch）、恢复收敛（deployment_service.go RecoverActiveDeployments）。
- 终态字面量双份：`backend/internal/argocd/webhook.go` IsTerminalArgoStatus 与 deployment_service.go 轮询内联 switch 各自硬编码 "Healthy"/"Synced"/"Degraded"。

## 任务

1. 新建 `backend/internal/model/deployment_status.go`：
   - `type DeploymentStatus string` 与 8 个状态常量（替代 `model/deployment_record.go` 的无类型 string 常量，保留旧变量名做别名避免大范围改动）；
   - `func CanTransition(from, to DeploymentStatus) bool`：合法转移表唯一权威（pending_approval→approved/rejected、approved→pending/failed、pending→running/failed、running→success/failed/rollback、任意→failed 收敛等，以现有 4 处判断语义为准归并，不得私自放宽或收紧任何一条现有约束）。
2. 新建 `backend/internal/model/argocd_status.go`：`Healthy/Synced/Degraded/Progressing/Suspended/Missing/Unknown` 常量 + `IsTerminal(health, sync string) bool`，argocd/webhook.go 与 deployment_service.go 轮询两处全部改引此函数。
3. repository 的 CAS 原语（UpdateStatusIfActive/TransitionStatus）内部改用 CanTransition 校验，服务层 4 处散落判断改为引用状态机。
4. RollbackDeployment 改序：
   - 第一步：事务内创建回滚记录（status=pending，复用活跃互斥索引，冲突返回 409）+ 标记历史记录 rollback；
   - 第二步：调 ArgoCD patch+sync；
   - 第三步：失败则回滚记录置 failed 并发通知（走现有 outbox），成功则进入现有轮询。
5. 新增故障注入集成测试 `backend/tests/integration/rollback_failpath_test.go`：mock ArgoCD（参考 `testsupport_test.go` 的假客户端）分别注入 patch 失败、sync 失败、DB 写失败三场景，断言：平台始终存在可追溯记录、终态正确、活跃互斥被正确释放。

## 禁区

- 不改审批状态机（deployment_approvals 已有事务与行锁设计，保持）。
- 不改轮询间隔与超时常量。
- pipeline_service 的状态映射（syncFromCI）本包不动，留待任务包 07。

## 验收标准

`go test -race ./internal/...` 全绿；新增 rollback_failpath_test 三场景全过；`migration_drift_test` 无漂移（本包无新表，只改代码）；既有 deployment/rollback/approval 集成测试全过。
