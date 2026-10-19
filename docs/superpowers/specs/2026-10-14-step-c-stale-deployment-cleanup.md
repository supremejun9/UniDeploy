# 第二步 C 实施交接（在途记录清理）

> 日期：2026-10-14
> 前置：[第二步 B 交接](./2026-10-13-step-b-progress.md)
> 结论：**第二步 C 已完成，接管应用与平台应用部署链路统一化全部完成。**

## 1. 交付内容

### 1.1 核心链路

| 层 | 文件 | 内容 |
|:---|:---|:---|
| repository | `backend/internal/repository/deployment_repository.go` | `ListStaleActive(ctx, cutoff)`：查超期在途记录；`StaleActiveDeploymentStatuses()`：目标状态集合（pending/running/approved） |
| service | `backend/internal/service/deployment_service.go` | `FailStaleActiveDeployments(ctx, olderThan)`：逐条条件收敛 failed（`TransitionToFailed` CAS）+ 终态耗时观测 + `deployment.failed` 终态事件；`olderThan <= 0` 直接空转（配置关闭） |
| config | `backend/internal/config/config.go` | `DeploymentConfig.StaleActiveDays` ← `DEPLOYMENT_STALE_THRESHOLD_DAYS`（默认 7，0=关闭） |
| 扫描器 | `backend/cmd/server/leader_tasks.go` | 任务 9 `deployment.staleActiveCleaner`：启动立即一轮 + 每 1 小时一轮，单轮 5 分钟超时，纳入 leader 排空清单 |

### 1.2 关键决策（与任务书差异）

1. **超期基准用 `COALESCE(started_at, created_at)` 而非纯 `started_at`**：`started_at` 仅在真正开始执行后写入（`UpdateStartedAt`），审批中/待执行记录为 NULL，纯 `started_at` 判定会漏掉未开跑的悬挂记录。与 `RecoverActiveDeployments` 既有超时基准语义一致。
2. **通知走平台事件链路而非直调 Notifier**：`publishTerminalEvent` → `deployment.failed` → NotificationBridge 转写 outbox → dispatcher 投递（钉钉/飞书/Webhook/SSE），与正常部署终态完全同链路。项目无 `s.notifier.SendDeploymentStatus` 直调路径。
3. **逐条 CAS 而非批量 UPDATE**：先查列表再逐条 `TransitionToFailed`（条件写），扫描与并发轮询/Webhook 先到者生效，且拿到记录详情用于事件发布与日志。
4. **pending_approval 不在清理范围**：审批单由 `AutoExpire` 按 `APPROVAL_EXPIRE_HOURS` 收敛，7 天阈值不应覆盖审批流自身生命周期。
5. **扫描器在 leader_tasks.go 而非 main.go**：全部周期任务集中在 leader-only 装配（多副本仅 leader 执行），任务书中的 main.go ticker 是伪代码形态。
6. **`git_ops_image` 字段仍未删**：存量在途记录轮询兼容保留（`startPolling` 仅 `GitOpsImage != ""` 时做镜像匹配）。本任务落地后存量悬挂记录会在 7 天内被收敛，字段自然失去读者；删除字段需独立迁移（原计划 6 个月后）。

## 2. 测试

- 单元测试 `TestFailStaleActiveDeployments`（`deployment_service_test.go`）：超期 pending（无 started_at，验证 COALESCE）/running/approved 收敛 failed + finished_at + `deployment.failed` 事件各 1 条；最近在途、超期 success、超期 pending_approval 不受影响；阈值 0 空转。
- 集成测试 `TestFailStaleActiveDeploymentsFullChain`（`tests/integration/stale_deployment_test.go`）：完整扫描链路——收敛 → 事件落库 → 手动驱动 dispatcher → 通知 outbox 转写各 1 条。

## 3. 验收结果

- `go build ./... && go vet ./...` ✅
- `go test ./... -count=1` 全绿 ✅（含新增单元/集成测试）
- 超期在途被标记、最近/终态记录不受影响、通知发送、配置化 ✅

## 4. 统一化收尾状态

- 第二步 A：单 source 化 ✅
- 第二步 B：部署链路统一 + 安全校验 ✅
- 第二步 C：在途记录清理 ✅（本次）
- 待办（非阻塞）：`git_ops_image` 删除迁移（建议 6 个月观察期后）；README「在途记录清理策略」章节已就位，运维按 `DEPLOYMENT_STALE_THRESHOLD_DAYS` 调整阈值即可。
