# 批次 3 · 后端响应速度 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 按 spec（`docs/superpowers/specs/2026-11-02-platform-ux-overhaul-design.md` 批次 3）落 9 项后端响应速度优化：部署触发异步化、ArgoCD 状态缓存、Jenkins 快返回、SSE 跨副本与断线补偿、部署全局并发上限、索引、Dashboard 并行化、应用下拉轻量化、制品后端过滤。

**Architecture:** 全部沿用既有结构——3.1/3.5 复用「先落库 pending 再调外部 + finish() 补偿」与 `StartedAt=nil` 标记未开始执行（排队推导依据）；3.2/3.3/3.7 复用进程级 TTL 缓存模式（`imageTagCache`/dashboard `cachedValue`）+ `golang.org/x/sync/singleflight`；3.4 复用 Redis 装配（`redisClient`）与 `platform_events` 落库事件做重放源。后端 Go/gorm/gin，前端 react-query + antd。

**Tech Stack:** Go 1.x + gorm + gin + go-redis/v9 + golang.org/x/sync；React + react-query + antd + vitest。

**验证基线（每 Task 收尾必跑）：** `cd backend && go build ./... && go vet ./... && go test ./internal/...`；涉及前端的 Task 加 `cd frontend && npx tsc --noEmit && npx vitest run && npm run lint`。集成测试目录 `backend/tests/integration/`（TEST_DB 本地可用，spec 验证策略约定）。

**Spec 决策记录（执行前必读）：**
1. **3.1 行为变更**：无审批部署触发从「同步执行、失败返回错误」变为「受理返回 201 + 后台执行、失败收敛 failed 并推事件」。接管首部署 dryRun 40901 的**同步 diff 弹窗交互随之不可达**（spec 风险节已接受该行为变更）；用户改走「详情页见失败 → 表单勾选强制执行重发」。`WorkloadChangeConfirmModal` 组件保留不删（审批执行路径仍引用类型定义）。
2. **排队推导**：不新增状态机状态。`status=pending AND started_at IS NULL` = 排队中；`started_at` 在真正拿到执行权时写入。恢复路径（`RecoverActiveDeployments`）对 `StartedAt=nil` 的 pending 记录重新入队执行而非 `startPolling`（否则会把旧 ArgoCD 状态误收敛为 success）。
3. **3.5 并发上限是进程级信号量**（单副本语义，默认 10，`DEPLOYMENT_MAX_INFLIGHT` 可配）。多副本全局上限需 Redis 分布式信号量，超出本轮范围（注释声明）。
4. **migration up/down**：项目 migrator 为 up-only（`pkg/database/migrator.go` 无 down 通道）。对称性以文件内注释 DROP 语句交付。
5. **created 事件时机保持现状**（ArgoCD 写入成功后发布），排队记录靠列表轮询可见，不提前发布受理事件（避免通知/Webhook 订阅者语义变化）。

---

### Task 1: 索引补充（3.6）

**Files:**
- Create: `backend/migrations/0045_ux_batch3_indexes.sql`
- Test: `backend/tests/integration/migration_executor_test.go`（跑既有迁移执行器测试确认新文件被应用）

- [ ] **Step 1: 写 migration 文件**

```sql
-- Phase: 体验提升批次 3 · 索引补充（spec 3.6）
-- up/down 对称性：migrator 为 up-only，对称 DROP 语句以注释保留，回滚时手工执行。

-- platform_events 清理子查询（repository/platform_event_repository.go DeleteTerminalBefore）：
-- status IN (sent,failed) AND created_at < cutoff
CREATE INDEX IF NOT EXISTS idx_platform_events_status_created
    ON platform_events (status, created_at);

-- SSE Last-Event-ID 重放窗口查询（handler/sse_handler.go，Task 5 引入）：
-- topic LIKE 'deployment.%'/'pipeline.%' AND created_at > ?（窗口 ≤5min）
CREATE INDEX IF NOT EXISTS idx_platform_events_created
    ON platform_events (created_at);

-- 部署列表主查询（repository/deployment_repository.go List）：
-- application_id + environment_id 过滤 + created_at DESC 排序
-- 对称回滚: DROP INDEX IF EXISTS idx_deployments_app_env_created;
CREATE INDEX IF NOT EXISTS idx_deployments_app_env_created
    ON deployment_records (application_id, environment_id, created_at DESC);

-- 对称回滚: DROP INDEX IF EXISTS idx_platform_events_status_created;
-- 对称回滚: DROP INDEX IF EXISTS idx_platform_events_created;
```

- [ ] **Step 2: 跑迁移执行器测试**

Run: `cd backend && go test ./tests/integration/ -run TestMigrationExecutor -v`
Expected: PASS（新文件 0045 被执行并记入 schema_migrations）

- [ ] **Step 3: EXPLAIN 验证走索引（集成测试断言）**

在 `backend/tests/integration/migration_executor_test.go` 同目录新建 `indexes_batch3_test.go`：

```go
package integration

import (
	"testing"
)

// 批次 3 索引 EXPLAIN 验收（spec 3.6）：确认查询计划命中新索引
func TestBatch3IndexesUsed(t *testing.T) {
	db := newTestDB(t) // 参照同目录既有测试的 DB 装配方式
	var plan []struct {
		QueryPlan string `gorm:"column:QUERY PLAN"`
	}
	if err := db.Raw("EXPLAIN SELECT id FROM deployment_records WHERE application_id = 'x' AND environment_id = 'y' ORDER BY created_at DESC").Scan(&plan).Error; err != nil {
		t.Fatalf("EXPLAIN 失败: %v", err)
	}
	joined := ""
	for _, p := range plan {
		joined += p.QueryPlan
	}
	if !containsAny(joined, "idx_deployments_app_env_created") {
		t.Fatalf("部署列表查询未命中新索引, plan=%s", joined)
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
```

（`strings` 需 import；`newTestDB` 换成该目录实际使用的 DB helper——先读 `deployment_test.go` 开头确认装配函数名。）

Run: `cd backend && go test ./tests/integration/ -run TestBatch3IndexesUsed -v`
Expected: PASS

- [ ] **Step 4: Commit**

```bash
git add backend/migrations/0045_ux_batch3_indexes.sql backend/tests/integration/indexes_batch3_test.go
git commit -m "perf(ux): 批次3索引补充——platform_events 清理/重放与部署列表复合索引"
```

---

### Task 2: 部署触发异步化（3.1）

**Files:**
- Modify: `backend/internal/service/deployment_service.go:358-421`（CreateDeployment 无审批路径）
- Modify: `backend/internal/handler/deployment_handler.go:62-85`（swag 描述改「受理」语义）
- Test: `backend/tests/integration/deployment_test.go`（扩展）

- [ ] **Step 1: 写失败测试**

在 `deployment_test.go` 追加（装配方式照抄该文件既有用例；ArgoCD 用可注入 factory 指向 httptest 慢端点）：

```go
// 批次 3.1 验收：mock ArgoCD 慢响应（2s）时触发接口 <500ms 返回；
// 后台执行失败时记录收敛 failed 并发布 deployment.failed 事件
func TestCreateDeploymentAsyncSlowArgo(t *testing.T) {
	// 1. httptest server：Sleep 2s 后返回 200（ArgoCD /api/v1/applications/*）
	// 2. NewDeploymentService 传 factory 返回指向该 server 的 client
	// 3. CreateDeployment(ctx, in, adminUser) 计时：
	//    assert elapsed < 500ms
	//    assert 返回 record.Status == pending && record.StartedAt == nil
	// 4. 轮询等待（最长 5s，10ms 间隔）FindByID(record.ID)：
	//    最终 status == success（慢端点返回 Healthy/Synced 应用）
	// 5. 失败路径用例：server 返回 500 → 最终 status == failed，
	//    且 events 表存在 topic=deployment.failed 且 aggregate_id=record.ID
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./tests/integration/ -run TestCreateDeploymentAsyncSlowArgo -v`
Expected: FAIL（当前同步路径 elapsed ≥ 2s 或 StartedAt 非 nil）

- [ ] **Step 3: 实现异步执行链**

`deployment_service.go` CreateDeployment 无审批路径（现 358-421 行）改为：

```go
	spec := argocd.ApplicationSpec{ /* 现状不变：Name/Project/RepoURL/... */ }
	applyApplicationGitOpsSpec(app, &spec)

	// 批次 3.1 受理即返回：先落库 pending（StartedAt=nil 标记未开始执行，
	// 排队推导与重启恢复的判据），pull secret 下发 + ArgoCD 写入移入后台执行链。
	// 本地创建失败时后台链尚未启动，ArgoCD 侧未被变更，无孤儿；
	// 后台失败走既有 finish() 补偿收敛 failed + 终态事件
	now := time.Now()
	record := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ImageTag:              imageTag,
		Status:                model.DeploymentStatusPending,
		Description:           in.Description,
		Operator:              user.Username,
		StartedAt:             nil, // 异步执行链拿到执行权后写入
		ArgoCDApplicationName: argoName,
		Namespace:             namespace,
		TargetRevision:        &targetRevision,
		Path:                  &path,
		Force:                 in.Force,
	}
	if err := s.deploys.Create(ctx, record); err != nil {
		if repository.IsDuplicateActiveDeployment(err) {
			return nil, errx.Conflict("该应用在此环境已有进行中的部署，请等待其结束后再发起")
		}
		return nil, err
	}
	s.goExecuteDeployment(record.ID, app, env, spec)
	return record, nil
```

新增方法（放在 CreateDeployment 之后）：

```go
// goExecuteDeployment 受理后的后台执行链（批次 3.1）：脱离请求 ctx
//（请求返回后仍需继续执行），总预算 = 轮询超时 + 30s 余量。
// 顺序：acquire 执行权（Task 3 信号量，未装配时直通）→ 写 started_at →
// ensureRegistryPullSecret → EnsureApplicationSafe → 成功发布 created 事件
// 并启动轮询 / 失败 finish() 补偿收敛 failed。
// 40901（接管首部署工作负载差异确认）在异步路径无法同步弹窗：
// 收敛 failed 并在消息中指引「勾选强制执行后重新发起」
func (s *DeploymentService) goExecuteDeployment(recordID string, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec) {
	safego.Go("deployment.execute", func() {
		ctx, cancel := context.WithTimeout(context.Background(), s.pollTimeout+30*time.Second)
		defer cancel()
		if err := s.executeDeployment(ctx, recordID, app, env, spec); err != nil {
			s.finish(recordID, model.DeploymentStatusFailed, "部署执行失败: "+err.Error())
		}
	})
}

func (s *DeploymentService) executeDeployment(ctx context.Context, recordID string, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec) error {
	if err := s.acquireInflight(ctx); err != nil {
		return errx.Conflict("部署并发已达上限，排队超时，请稍后重试")
	}
	defer s.releaseInflight()
	now := time.Now()
	if err := s.deploys.UpdateStartedAt(ctx, recordID, now); err != nil {
		return err
	}
	pullSecret, err := s.ensureRegistryPullSecret(ctx, app, env, spec.DestinationNamespace)
	if err != nil {
		return err
	}
	spec.ImagePullSecret = pullSecret
	client := s.argo(env)
	if err := s.EnsureApplicationSafe(ctx, client, app, env, spec, false); err != nil {
		var appErr *errx.AppError
		if errors.As(err, &appErr) && appErr.Code == 40901 {
			return errx.Conflict("接管应用迁移首次部署会变更工作负载，请在部署页勾选强制执行后重新发起")
		}
		if !errors.As(err, &appErr) {
			return errx.ServiceUnavailableDetail("ArgoCD 调用失败: ", err)
		}
		return err
	}
	record, err := s.deploys.FindByID(ctx, recordID)
	if err != nil {
		return err
	}
	s.publishDeploymentEvent(ctx, model.TopicDeploymentCreated, record, app, env)
	s.startPolling(record.ID, record.ArgoCDApplicationName, env)
	logger.L.Info("部署已受理并开始执行", zap.String("deployment", recordID))
	return nil
}
```

说明：
- `errx.AppError.Code` 字段名先读 `pkg/errx` 确认（可能是 `Code int` 或方法）；40901 判定以实际字段为准。
- `force=true` 时 `EnsureApplicationSafe` 内部跳过 dryRun，重发路径可用。
- `RecoverActiveDeployments`（1152-1199 行）在 pending 分支前插入：

```go
		// 批次 3.1/3.5：StartedAt=nil 的 pending 是排队/待执行记录，
		// ArgoCD 尚未写入，startPolling 会拿旧状态误收敛——重新走执行链
		if record.Status == model.DeploymentStatusPending && record.StartedAt == nil {
			if app, appErr := s.apps.FindByID(ctx, record.ApplicationID); appErr != nil {
				s.finish(record.ID, model.DeploymentStatusFailed, "应用已删除，无法恢复执行")
			} else if spec, specErr := s.rebuildSpecForRecord(record, app, env); specErr != nil {
				s.finish(record.ID, model.DeploymentStatusFailed, specErr.Error())
			} else {
				s.goExecuteDeployment(record.ID, app, env, spec)
			}
			recovered++
			continue
		}
```

`rebuildSpecForRecord` 从 record 字段（TargetRevision/Path/ImageTag/ArgoCDApplicationName/Namespace/Force）+ `applyApplicationGitOpsSpec` 重建 spec（与 `ExecuteApprovedDeployment` 964-994 行同构，`Force` 取 `record.Force`）。

- [ ] **Step 4: 跑测试确认通过 + 既有测试修复**

Run: `cd backend && go test ./tests/integration/ -run 'TestCreateDeployment|TestDeployment' -v`
Expected: 新用例 PASS。既有同步失败断言用例（如 ordering_failpath_test.go / deployment_test.go 中「CreateDeployment 返回错误」类）逐个改为断言「受理成功 → 异步收敛 failed」。

- [ ] **Step 5: handler swag 语义更新 + go vet 全量**

`deployment_handler.go` Create 的 `@Description` 改为「受理部署请求：立即返回 pending 记录，后台执行 ArgoCD 写入；失败自动收敛 failed 并推送事件」。

Run: `cd backend && go build ./... && go vet ./...`
Expected: 无输出

- [ ] **Step 6: Commit**

```bash
git add backend/internal/service/deployment_service.go backend/internal/handler/deployment_handler.go backend/tests/integration/
git commit -m "perf(ux): 部署触发异步化——受理即返回，ArgoCD 写入转后台补偿链（spec 3.1）"
```

---

### Task 3: 全局并发上限 + 排队位次（3.5）

**Files:**
- Modify: `backend/internal/config/config.go:162-167`（DeploymentConfig 加 MaxInflight）
- Modify: `backend/internal/service/deployment_service.go`（信号量 + 位次）
- Modify: `backend/internal/model/deployment_record.go`（非持久化 QueuePosition 字段）
- Modify: `backend/internal/repository/deployment_repository.go`（QueuePositions 查询）
- Modify: `backend/internal/handler/deployment_handler.go`（Create 响应补位次）
- Modify: `backend/cmd/server/main.go`（装配 SetMaxInflight）
- Modify: `frontend/src/types/deployment.ts`、`frontend/src/pages/DeploymentHistory.tsx:226`
- Test: `backend/tests/integration/deployment_queue_test.go`（新建）

- [ ] **Step 1: 写失败测试**

```go
// 批次 3.5 验收：max_inflight=2 时并发触发 4 个部署，2 个执行 2 个排队；
// 排队记录 started_at 为空且位次按 created_at 递增；队列按序执行
func TestDeploymentGlobalQueue(t *testing.T) {
	// 1. factory 指向 httptest server：首个请求阻塞在 channel 直到测试放行
	// 2. deploySvc.SetMaxInflight(2)
	// 3. 并发 goroutine 触发 4 个 CreateDeployment（不同 app+env，避开互斥索引）
	// 4. assert 4 个全部 <500ms 受理（status=pending）
	// 5. 查 QueuePositions：前 2 个（先受理）started_at 非 nil（已执行），
	//    后 2 个 started_at nil 且位次为 1、2
	// 6. 放行阻塞 → 全部最终 success
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./tests/integration/ -run TestDeploymentGlobalQueue -v`
Expected: FAIL（SetMaxInflight 未定义）

- [ ] **Step 3: 实现信号量与位次**

`deployment_service.go` 结构体加字段与装配：

```go
	// inflight 全局执行信号量（批次 3.5）：并发执行上限，超出在后台链排队；
	// 进程级实现（单副本语义；多副本全局上限需 Redis，见 spec 风险对策）
	inflight chan struct{}
```

```go
// SetMaxInflight 装配全局并发上限（0 或负数 = 不限流，保持无信号量开销）
func (s *DeploymentService) SetMaxInflight(n int) {
	if n <= 0 {
		return
	}
	s.inflight = make(chan struct{}, n)
}

func (s *DeploymentService) acquireInflight(ctx context.Context) error {
	if s.inflight == nil {
		return nil
	}
	select {
	case s.inflight <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *DeploymentService) releaseInflight() {
	if s.inflight == nil {
		return
	}
	select {
	case <-s.inflight:
	default:
	}
}
```

`config.go` DeploymentConfig 加：

```go
	// MaxInflight 部署全局并发执行上限（DEPLOYMENT_MAX_INFLIGHT，默认 10）：
	// 超出的受理请求进入进程内排队（前端可见「排队中 #N」），0=不限
	MaxInflight int
```

`Load()` 内 Deployment 段加 `MaxInflight: getEnvInt("DEPLOYMENT_MAX_INFLIGHT", 10, release),`（getEnvInt 签名照抄同文件既有用法）。`main.go` deploySvc 创建后加 `deploySvc.SetMaxInflight(cfg.Deployment.MaxInflight)`。

`deployment_record.go` 加：

```go
	// QueuePosition 排队位次（批次 3.5，非持久化）：status=pending 且
	// started_at 为空时由列表/详情装配，1 起始；0=非排队记录
	QueuePosition int `gorm:"-" json:"queue_position,omitempty"`
```

`deployment_repository.go` 加：

```go
// QueuePositions 排队记录位次（批次 3.5）：全局 pending 且未开始执行的
// 记录按 created_at 升序给位次（1 起始）。排队量级 ≤ 并发上限+队列长度，
// 窗口查询一次取回
func (r *DeploymentRepository) QueuePositions(ctx context.Context) (map[string]int, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("status = ? AND started_at IS NULL", model.DeploymentStatusPending).
		Order("created_at ASC").
		Pluck("id", &ids).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(ids))
	for i, id := range ids {
		out[id] = i + 1
	}
	return out, nil
}
```

`List()` 返回前装配（`return &DeploymentListResult{...}` 前）：

```go
	positions, _ := r.QueuePositions(ctx)
	for i := range items {
		if items[i].StartedAt == nil && items[i].Status == model.DeploymentStatusPending {
			items[i].QueuePosition = positions[items[i].ID]
		}
	}
```

`GetDeploymentStatus`（deployment_service.go 778 行）`result := &DeploymentStatusResult{Record: record}` 后加同逻辑（仅 pending 且 StartedAt==nil 时查一次）。

- [ ] **Step 4: 前端排队展示**

`frontend/src/types/deployment.ts` 的 DeploymentRecord 加 `queue_position?: number`。
`DeploymentHistory.tsx:226` 状态列 render 改：

```tsx
render: (s: DeploymentStatus, record) => (
  <StatusTag
    status={s}
    text={s === 'pending' && record.started_at == null && record.queue_position
      ? `排队中 #${record.queue_position}`
      : undefined}
  />
)
```

（`text` prop 已存在于 StatusTag，见 `frontend/src/components/StatusTag.tsx:44` 覆盖文案注释；列 render 签名以现文件为准。）

- [ ] **Step 5: 跑全部相关测试**

Run: `cd backend && go test ./tests/integration/ -run 'TestDeployment' -v && go build ./...`
Run: `cd frontend && npx tsc --noEmit && npx vitest run src/pages/DeploymentHistory`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add backend/ frontend/src/types/deployment.ts frontend/src/pages/DeploymentHistory.tsx
git commit -m "perf(ux): 部署全局并发上限+排队位次——超限受理排队，列表可见「排队中 #N」（spec 3.5）"
```

---

### Task 4: 部署状态 ArgoCD 调用缓存（3.2）

**Files:**
- Modify: `backend/internal/service/deployment_service.go:778-807`（GetDeploymentStatus）
- Create: `backend/internal/service/deployment_status_cache.go`
- Test: `backend/internal/service/deployment_status_cache_test.go`、`backend/tests/integration/deployment_detail_test.go`（扩展计数断言）

先读 `internal/argocd` 的 `GetApplicationStatus`/`GetResourceTree` 返回类型，缓存结构以实际类型为准（下称 `StatusT`/`TreeT`）。

- [ ] **Step 1: 写失败测试（单测）**

```go
package service

// 批次 3.2：TTL 内重复读取只回源一次（fetch 计数 =1）；
// 过期后回源失败时返回 stale 值（保留期 30s 内）
func TestArgoStatusCacheSingleflightAndStale(t *testing.T) {
	c := newArgoStatusCache(50 * time.Millisecond)
	fetches := 0
	fetch := func() (*argoStatusSnapshot, error) {
		fetches++
		time.Sleep(20 * time.Millisecond) // 拉长窗口制造并发
		return &argoStatusSnapshot{}, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = c.get("app-1", fetch) }()
	}
	wg.Wait()
	if fetches != 1 {
		t.Fatalf("TTL 内并发 5 次读取应只回源一次，实际 %d", fetches)
	}
	// stale：过期后 fetch 报错，仍返回上次成功值
	time.Sleep(60 * time.Millisecond)
	v, err := c.get("app-1", func() (*argoStatusSnapshot, error) { return nil, errors.New("down") })
	if err != nil || v == nil {
		t.Fatalf("回源失败应返回 stale 缓存: %v", err)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./internal/service/ -run TestArgoStatusCache -v`
Expected: FAIL（类型未定义）

- [ ] **Step 3: 实现缓存**

新建 `deployment_status_cache.go`（参照 `application_service.go:44-86` imageTagCache 与 dashboard `cachedValue` 模式）：

```go
package service

import (
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// argoStatusSnapshot 部署详情页一次实时状态（health/sync + 资源树），
// 资源树随快照一并缓存（spec 3.2：40901 工作负载 diff 确认流程依赖，不拆接口）
type argoStatusSnapshot struct {
	live      *ArgoCDLiveStatus
	resources argocd.ResourceTree // 以 argocd 包实际返回类型为准
}

// argoStatusCache 部署状态短 TTL 缓存 + singleflight：详情页自动刷新与
// 多标签页并发读在 TTL 窗口内合并为一次 ArgoCD 双调；回源失败时在
// stale 保留期内返回上次成功值（ArgoCD 抖动时详情页仍可用）
type argoStatusCache struct {
	ttl       time.Duration
	staleTTL  time.Duration
	mu        sync.Mutex
	entries   map[string]argoStatusEntry
	group     singleflight.Group
}

type argoStatusEntry struct {
	snapshot *argoStatusSnapshot
	expires  time.Time
	staleAt  time.Time
}

func newArgoStatusCache(ttl time.Duration) *argoStatusCache {
	return &argoStatusCache{
		ttl:      ttl,
		staleTTL: 30 * time.Second,
		entries:  map[string]argoStatusEntry{},
	}
}

func (c *argoStatusCache) get(key string, fetch func() (*argoStatusSnapshot, error)) (*argoStatusSnapshot, error) {
	c.mu.Lock()
	e, ok := c.entries[key]
	c.mu.Unlock()
	now := time.Now()
	if ok && now.Before(e.expires) {
		return e.snapshot, nil
	}
	v, err, _ := c.group.Do(key, func() (any, error) {
		snap, ferr := fetch()
		if ferr != nil {
			// 回源失败：stale 保留期内返回旧值，否则透传错误
			c.mu.Lock()
			e, ok := c.entries[key]
			c.mu.Unlock()
			if ok && time.Now().Before(e.staleAt) {
				return e.snapshot, nil
			}
			return nil, ferr
		}
		c.mu.Lock()
		c.entries[key] = argoStatusEntry{
			snapshot: snap,
			expires:  time.Now().Add(c.ttl),
			staleAt:  time.Now().Add(c.ttl + c.staleTTL),
		}
		if len(c.entries) >= 512 { // 键空间 = 在途 ArgoCD 应用，量级小；超限整体清空
			c.entries = map[string]argoStatusEntry{}
		}
		c.mu.Unlock()
		return snap, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*argoStatusSnapshot), nil
}
```

`DeploymentService` 加字段 `statusCache *argoStatusCache`；`NewDeploymentService` 里初始化 `statusCache: newArgoStatusCache(4 * time.Second)`。

`GetDeploymentStatus`（778-807 行）外部双调改为：

```go
	client := s.argo(env)
	argoName := record.ArgoCDApplicationName
	snap, snapErr := s.statusCache.get(env.ID+"|"+argoName, func() (*argoStatusSnapshot, error) {
		live, err := client.GetApplicationStatus(ctx, argoName)
		if err != nil {
			return nil, errors.New(err.Error()) // singleflight 返回值需可比较透传
		}
		snap := &argoStatusSnapshot{live: &ArgoCDLiveStatus{Health: live.Health, Sync: live.Sync}}
		if resources, rerr := client.GetResourceTree(ctx, argoName); rerr == nil {
			snap.resources = resources
		}
		return snap, nil
	})
	if snapErr != nil {
		result.Error = "获取 ArgoCD 状态失败: " + snapErr.Error()
		return result, nil
	}
	result.Argocd = snap.live
	result.Resources = snap.resources
	return result, nil
```

- [ ] **Step 4: 集成测试计数断言**

`deployment_detail_test.go` 追加：httptest ArgoCD 计数器，4s 内连续两次 `GetDeploymentStatus` 断言后端收到的 `/applications/{name}` 请求数 == 1；停掉 server 后第 3 次调用（过期 + 回源失败）仍返回上次的 Health（stale）。

- [ ] **Step 5: 跑测试**

Run: `cd backend && go mod tidy && go build ./... && go test ./internal/service/ -run TestArgoStatusCache -v && go test ./tests/integration/ -run TestDeploymentDetail -v`
Expected: PASS（`golang.org/x/sync` 从 indirect 转 direct）

- [ ] **Step 6: Commit**

```bash
git add backend/go.mod backend/go.sum backend/internal/service/
git commit -m "perf(ux): 部署状态 ArgoCD 双调加 4s TTL+singleflight 缓存，抖动回 stale（spec 3.2）"
```

---

### Task 5: Jenkins 触发快返回 + GitRefs 缓存（3.3）

**Files:**
- Modify: `backend/internal/jenkins/client.go:243-276`（拆 SubmitBuild/ResolveQueue，BuildJob 保留组合）
- Modify: `backend/internal/service/pipeline_provider.go:99-106`（TriggerBuild 快返回 + 后台回填）
- Modify: `backend/internal/service/pipeline_service.go:283-306`（GitRefs 缓存）、新增 BackfillBuildID
- Modify: `backend/cmd/server/main.go:148`（装配回填回调）
- Test: `backend/internal/jenkins/client_test.go`、`backend/tests/integration/jenkins_test.go`（扩展）

- [ ] **Step 1: 写失败测试**

`client_test.go` 追加：

```go
// 批次 3.3：SubmitBuild 只提交不等待队列（httptest Location 返回 queue item，
// /queue/item/N/api/json 永不返回 executable）；BuildJob 兼容组合行为不变
func TestSubmitBuildReturnsQueueURLImmediately(t *testing.T) {
	// httptest：POST /job/x/build → 201 + Location: /queue/item/1/
	//           GET  /queue/item/1/api/json → {"executable":null}（慢 500ms）
	// SubmitBuild 计时 <100ms 且返回 queueURL 含 /queue/item/1
	// ResolveQueue(ctx, queueURL, 2s) 最终返回构建号（测试 server 500ms 后返回 executable.number=42）
}
```

`jenkins_test.go` 追加：

```go
// 批次 3.3 验收：Jenkins 排队（executable 永不返回）时触发接口 <1s 返回
// pending run；后台 resolveQueue 超时返回 0 → GetLastBuild 兜底回填构建号
func TestTriggerBuildFastReturnWithQueuedJenkins(t *testing.T) {
	// 1. httptest Jenkins：buildWithParameters → 201 + queue Location；
	//    queue api/json 恒 {"executable":null}；job/{job}/lastBuild/api/json → number=7
	// 2. TriggerBuild 计时 <1s，返回 run.Status==pending && run.JenkinsBuildID==0
	// 3. 轮询等待 ≤10s：FindByRunID → JenkinsBuildID==7（轮询 GetLastBuild 兜底回填）
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./internal/jenkins/ -run TestSubmitBuild -v && go test ./tests/integration/ -run TestTriggerBuildFastReturn -v`
Expected: FAIL（SubmitBuild 未定义）

- [ ] **Step 3: 拆分 jenkins client**

`client.go` 把 `BuildJob`（约 180-235 行）拆为：

```go
// SubmitBuild 提交构建并立即返回队列 URL（批次 3.3 快返回）：不等待
// queue→executable 解析，构建号由后台 ResolveQueue 或轮询 GetLastBuild 兜底回填
func (c *Client) SubmitBuild(ctx context.Context, jobName string, params map[string]string) (string, error) {
	// 现 BuildJob 的请求构造与响应校验原样搬入；
	// 末尾改为：queueURL := resp.Header.Get("Location"); if queueURL == "" { return "", nil }; return queueURL, nil
}

// BuildJob 兼容组合：提交 + 等待解析构建号（既有调用方/测试语义不变）
func (c *Client) BuildJob(ctx context.Context, jobName string, params map[string]string) (int, error) {
	queueURL, err := c.SubmitBuild(ctx, jobName, params)
	if err != nil || queueURL == "" {
		return 0, err
	}
	return c.resolveQueue(ctx, queueURL)
}
```

- [ ] **Step 4: provider 快返回 + 回调回填**

`pipeline_provider.go` JenkinsProvider 加字段与装配：

```go
	// onBuildResolved 构建号后台解析完成回调（批次 3.5 排队/Jenkins 排队场景
	// 的构建号回填线）：main 装配为 PipelineService.BackfillBuildID
	onBuildResolved func(runID string, buildID int)
```

```go
// SetBuildResolver 装配构建号异步回填回调（nil = 不回填，仅轮询兜底）
func (p *JenkinsProvider) SetBuildResolver(fn func(runID string, buildID int)) {
	p.onBuildResolved = fn
}
```

`TriggerBuild` 改：

```go
func (p *JenkinsProvider) TriggerBuild(ctx context.Context, pipeline *model.Pipeline, runID string, params map[string]string, sourceArchiveURL string) (*TriggerResult, error) {
	queueURL, err := p.client.SubmitBuild(ctx, pipeline.JenkinsJob, params)
	if err != nil {
		return nil, err
	}
	if queueURL != "" {
		// 批次 3.3：queue→executable 解析转后台（Jenkins 排队最长 10s），
		// 请求立即返回 pending run；解析成功经回调回填，
		// 失败/超时由既有轮询 GetLastBuild 兜底（refreshRun:753-761）
		resolved := p.onBuildResolved
		safego.Go("jenkins.resolveQueue", func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			buildID, rerr := p.client.BuildJob(bgCtx, pipeline.JenkinsJob, params) // 复用组合：重新提交？不行——见下
			_ = buildID
			_ = rerr
		})
	}
	return &TriggerResult{BuildID: 0}, nil
}
```

**修正（实现时注意）**：后台不能重新 BuildJob（会二次触发构建）。`resolveQueue` 是私有方法——在 client.go 给它加导出包装：

```go
// ResolveQueue 导出包装（批次 3.3）：对已提交构建的 queue URL 解析构建号，
// wait 上限沿用 client 配置的 queueWaitTimeout
func (c *Client) ResolveQueue(ctx context.Context, queueURL string) (int, error) {
	return c.resolveQueue(ctx, queueURL)
}
```

后台 goroutine 调 `p.client.ResolveQueue(bgCtx, queueURL)`；`buildID > 0 && resolved != nil` 时 `resolved(runID, buildID)`。

`pipeline_service.go` 加导出方法：

```go
// BackfillBuildID Jenkins 队列解析后台回填构建号（批次 3.3）：
// 仅 pending 且无构建号时写入（CAS 守卫防覆盖轮询/终态写入）
func (s *PipelineService) BackfillBuildID(runID string, buildID int) {
	if buildID <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.pipelines.UpdateRunStatusIfActive(ctx, runID, model.PipelineRunStatusPending, &buildID, nil, nil); err != nil {
		logger.L.Warn("后台回填构建号失败", zap.String("run", runID), zap.Error(err))
	}
}
```

`main.go:148` 后加：

```go
	jenkinsProvider := service.NewJenkinsProvider(jenkinsClient)
	pipelineSvc := service.NewPipelineService(appRepo, pipelineRepo, jenkinsProvider)
	jenkinsProvider.SetBuildResolver(pipelineSvc.BackfillBuildID)
```

（替换原单行构造。）

- [ ] **Step 5: GitRefs 缓存**

`pipeline_service.go` 照 `imageTagCache`（application_service.go:44-86）加：

```go
// gitRefsCache 分支/Tag 列表短 TTL 缓存（批次 3.3）：触发构建页与 DAG 编辑器
// 高频打开下拉，45s 内合并 GitLab 双调
type gitRefsCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]gitRefsCacheEntry
}

type gitRefsCacheEntry struct {
	refs      *GitRefs
	expiresAt time.Time
}

func newGitRefsCache(ttl time.Duration) *gitRefsCache { /* 照 newImageTagCache */ }
func (c *gitRefsCache) get(key string) (*GitRefs, bool) { /* 照 imageTagCache.get，nil 安全 */ }
func (c *gitRefsCache) put(key string, refs *GitRefs) { /* 照 imageTagCache.put，512 清空 */ }
```

`PipelineService` 加字段 `gitRefsCache *gitRefsCache`，构造函数初始化 `newGitRefsCache(45 * time.Second)`。`ListGitRefs`（283-306 行）在拿到 `projectID` 与 `client` 后、`ListBranches` 前查缓存；命中直接返回；miss 时拉取、组装 `out` 后 `put` 再返回。

- [ ] **Step 6: 跑测试**

Run: `cd backend && go build ./... && go test ./internal/jenkins/ ./tests/integration/ -run 'TestSubmitBuild|TestTriggerBuild|TestJenkins|TestGitRefs|TestListGitRefs' -v`
Expected: PASS（含分支下拉连续两次只打一次 GitLab 的计数断言——在 jenkins_test.go 或 pipeline 相关集成测试中补：两次 ListGitRefs，GitLab httptest 计数 ==1）

- [ ] **Step 7: Commit**

```bash
git add backend/internal/jenkins/ backend/internal/service/ backend/cmd/server/main.go backend/tests/integration/
git commit -m "perf(ux): Jenkins 触发快返回（queue 解析转后台）+ GitRefs 45s 缓存（spec 3.3）"
```

---

### Task 6: SSE 跨副本广播 + Last-Event-ID 断线补偿（3.4）

**Files:**
- Modify: `backend/internal/eventbus/sse.go`（LocalFanout/ReplayToConn/SetPublisher）
- Create: `backend/internal/eventbus/redis_bridge.go`
- Modify: `backend/internal/handler/sse_handler.go`（id: 行 + Last-Event-ID 重放）
- Modify: `backend/internal/repository/platform_event_repository.go`（重放查询）
- Modify: `backend/cmd/server/main.go`（装配 bridge）
- Test: `backend/internal/eventbus/redis_bridge_test.go`（miniredis）、`backend/tests/integration/sse_test.go`（扩展）

- [ ] **Step 1: 写失败测试（bridge 单测）**

```go
package eventbus

// 批次 3.4：Redis Pub/Sub 跨副本——副本 A hub 发布的事件经 miniredis
// 到达副本 B hub 的本地订阅者；origin 相同的事件不回环
func TestRedisSSEBridgeCrossReplica(t *testing.T) {
	mr := miniredis.RunT(t)
	hubA, hubB := NewSSEHub(), NewSSEHub()
	rdbA := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rdbB := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	bridgeA := NewRedisSSEBridge(hubA, rdbA, "replica-a")
	bridgeB := NewRedisSSEBridge(hubB, rdbB, "replica-b")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go bridgeA.Start(ctx)
	go bridgeB.Start(ctx)
	hubA.SetPublisher(bridgeA.Publish)
	time.Sleep(100 * time.Millisecond) // 订阅就绪

	connB, ch := hubB.Subscribe(nil)
	evt := Event{ID: "e1", Topic: "deployment.created", AggregateID: "d1", Payload: model.JSONValue{"application_id": "a1"}}
	require.NoError(t, hubA.OnEvent(ctx, evt))
	select {
	case got := <-ch:
		if got.ID != "e1" {
			t.Fatalf("跨副本事件内容不符: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("副本 B 未收到事件")
	}
	_ = connB
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./internal/eventbus/ -run TestRedisSSEBridge -v`
Expected: FAIL（NewRedisSSEBridge 未定义）

- [ ] **Step 3: 实现 hub 扩展与 bridge**

`sse.go`：`OnEvent` 拆出本地投递并接发布钩子：

```go
type SSEHub struct {
	mu       sync.RWMutex
	conns    map[*sseConn]struct{}
	publish  func(Event) // 跨副本发布钩子（批次 3.4，Redis bridge 装配；nil=单副本）
}

// SetPublisher 装配跨副本发布钩子：OnEvent 时本地 fanout 后同步发布到
// Redis（其他副本经 bridge 收到后本地 fanout）。发布失败仅记日志
//（Redis 不可用退化为现行为：leader-only 推送 + 前端 60s 兜底轮询）
func (h *SSEHub) SetPublisher(fn func(Event)) { h.publish = fn }
```

`OnEvent` 末尾（fanout 循环后）：

```go
	if h.publish != nil {
		h.publish(evt)
	}
```

新增本地投递与重放入口：

```go
// LocalFanout 仅本地 fanout（bridge 订阅端回调：远端事件不再转发回 Redis）
func (h *SSEHub) LocalFanout(evt Event) { h.onEventLocal(evt) }

// ReplayToConn 断线重放（批次 3.4）：按连接可见性过滤后非阻塞投递，
// 通道满按丢弃计数（重放事件与实时事件同一通道语义）
func (h *SSEHub) ReplayToConn(conn *sseConn, evt Event) bool {
	if !conn.visible(evt) {
		return false
	}
	select {
	case conn.ch <- evt:
		return true
	default:
		metrics.SSEEventsDroppedTotal.Inc()
		return false
	}
}
```

（现 `OnEvent` 的循环体抽为私有 `onEventLocal(evt Event)` 供 `OnEvent` 与 `LocalFanout` 复用。）

新建 `redis_bridge.go`：

```go
package eventbus

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// redisSSEChannel SSE 跨副本广播频道（批次 3.4）：事件由 leader 分发进
// leader 副本 hub，经 Pub/Sub 到达全部副本 hub 后本地 fanout
const redisSSEChannel = "unideploy:sse:events"

// RedisSSEBridge SSE 跨副本桥（spec 3.4）：发布端把事件 JSON 发布到 Redis；
// 订阅端收到后按 origin 去重（发布者已本地投递）并 LocalFanout。
// Redis 不可用时 Start 退出，行为退化 leader-only + 兜底轮询（无硬依赖）
type RedisSSEBridge struct {
	hub    *SSEHub
	rdb    *redis.Client
	origin string
}

func NewRedisSSEBridge(hub *SSEHub, rdb *redis.Client, origin string) *RedisSSEBridge {
	return &RedisSSEBridge{hub: hub, rdb: rdb, origin: origin}
}

type redisSSEMessage struct {
	Origin string `json:"origin"`
	Event  Event  `json:"event"`
}

// Publish hub 发布钩子（SetPublisher 注入）
func (b *RedisSSEBridge) Publish(evt Event) {
	data, err := json.Marshal(redisSSEMessage{Origin: b.origin, Event: evt})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := b.rdb.Publish(ctx, redisSSEChannel, data).Err(); err != nil {
		logger.L.Warn("SSE 跨副本发布失败", zap.Error(err))
	}
}

// Start 订阅广播频道（阻塞；调用方 go bridge.Start(ctx)）
func (b *RedisSSEBridge) Start(ctx context.Context) {
	sub := b.rdb.Subscribe(ctx, redisSSEChannel)
	defer sub.Close()
	for {
		msg, err := sub.ReceiveMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.L.Warn("SSE 跨副本订阅中断，5s 后重连", zap.Error(err))
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			sub = b.rdb.Subscribe(ctx, redisSSEChannel)
			continue
		}
		var m redisSSEMessage
		if json.Unmarshal([]byte(msg.Payload), &m) != nil || m.Origin == b.origin {
			continue
		}
		b.hub.LocalFanout(m.Event)
	}
}
```

`main.go`：`redisClient != nil` 分支（约 219-224 行 else 侧）加：

```go
		// SSE 跨副本桥（批次 3.4）：事件到达任一副本 hub 后广播至全部副本，
		// 连非 leader 副本的 SSE 客户端实时可收
		sseBridge := eventbus.NewRedisSSEBridge(sseHub, redisClient, identity)
		sseHub.SetPublisher(sseBridge.Publish)
		safego.Go("sse.redisBridge", func() { sseBridge.Start(rootCtx) })
```

（`rootCtx`/`identity` 作用域注意：bridge 装配须在 `rootCtx` 定义之后——实现时把该段放在 `rootCtx, rootCancel := context.Background()...` 行（约 392 行）之后、leader 装配之前；`identity` 仅多副本分支有，origin 用 `identity` 时需在该分支内装配或改用 hostname。以最小侵入为准：放在 leader if 分支内 `identity` 可用处，else 单实例分支不装配。）

- [ ] **Step 4: Last-Event-ID 重放**

`platform_event_repository.go` 加：

```go
// ListSSEReplayAfter SSE 断线重放窗口查询（批次 3.4）：返回指定事件之后、
// 时间窗内（默认 5min，防重放大范围补发）的 deployment/pipeline 主题事件。
// afterEventID 不存在（已清理/非法）返回空切片——重放尽力而为
func (r *PlatformEventRepository) ListSSEReplayAfter(ctx context.Context, afterEventID string, window time.Duration, limit int) ([]model.PlatformEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var anchor model.PlatformEvent
	if err := r.db.WithContext(ctx).Select("created_at").
		Where("id = ?", afterEventID).First(&anchor).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	since := anchor.CreatedAt
	floor := time.Now().Add(-window)
	if since.Before(floor) {
		since = floor
	}
	var rows []model.PlatformEvent
	err := r.db.WithContext(ctx).
		Where("(topic LIKE ? OR topic LIKE ?) AND created_at > ?",
			model.TopicDeploymentCreated[:len("deployment.")]+"%",
			model.TopicPipelineRunCreated[:len("pipeline.")]+"%",
			since).
		Order("created_at ASC").Limit(limit).Find(&rows).Error
	return rows, err
}
```

（topic 前缀字面量直接写 `"deployment.%"`/`"pipeline.%"` 更清晰；确认 `TopicPipelineRunCreated` 等常量名后选一稳定前缀。）

`sse_handler.go`：结构体加重放依赖、连接建立后重放、事件写 `id:` 行：

```go
// SSEEventReplayer 断线重放源（批次 3.4）：按 Last-Event-ID 补发窗口内
// deployment/pipeline 事件；实现方为 platform_events 仓储适配器
type SSEEventReplayer interface {
	ReplayAfter(ctx context.Context, afterEventID string, window time.Duration, limit int) ([]eventbus.Event, error)
}
```

`NewSSEHandler` 加第三参 `replayer SSEEventReplayer`（nil 安全：未装配跳过重放）。`main.go:528` 改为传适配器（handler 包内实现，包 `model.PlatformEvent` → `eventbus.Event` 转换）：

```go
// platformEventReplayer SSEEventReplayer 适配器（批次 3.4）
type platformEventReplayer struct{ repo *repository.PlatformEventRepository }

func (p platformEventReplayer) ReplayAfter(ctx context.Context, afterEventID string, window time.Duration, limit int) ([]eventbus.Event, error) {
	rows, err := p.repo.ListSSEReplayAfter(ctx, afterEventID, window, limit)
	if err != nil {
		return nil, err
	}
	out := make([]eventbus.Event, 0, len(rows))
	for _, r := range rows {
		out = append(out, eventbus.Event{
			ID: r.ID, Topic: r.Topic,
			AggregateType: r.AggregateType, AggregateID: r.AggregateID,
			Payload: r.Payload, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}
```

`Stream` 里订阅后、进入事件循环前：

```go
	// 断线补偿（批次 3.4）：EventSource 重连自动携带 Last-Event-ID（服务端
	// 每条事件写 id: 行）；按 platform_events 时间窗补发，幂等由前端
	// react-query 失效语义兜底（重复失效不产生错误状态）
	if h.replayer != nil {
		if lastID := c.GetHeader("Last-Event-ID"); lastID != "" {
			events, err := h.replayer.ReplayAfter(c.Request.Context(), lastID, sseReplayWindow, sseReplayLimit)
			if err != nil {
				logger.L.Warn("SSE 断线重放失败，跳过补发", zap.Error(err))
			}
			for _, evt := range events {
				h.hub.ReplayToConn(conn, evt)
			}
		}
	}
```

常量：

```go
	// sseReplayWindow/limit 断线重放窗口（批次 3.4）：仅补 5 分钟内最近 200 条，
	// 更长断线由前端 60s 兜底轮询覆盖
	sseReplayWindow = 5 * time.Minute
	sseReplayLimit  = 200
```

事件输出行（现 110-113 行）改写（追加 `id:` 行，data JSON 字段不动）：

```go
	case evt := <-events:
		name, data := sseEventOf(evt)
		if !write("id: %s\nevent: %s\ndata: {\"id\":%q,\"status\":%q,\"topic\":%q,\"application_id\":%q,\"run_id\":%q,\"node_run_id\":%q}\n\n",
			evt.ID, name, data.ID, data.Status, data.Topic, data.ApplicationID, data.RunID, data.NodeRunID) {
			return
		}
```

- [ ] **Step 5: 集成测试**

`sse_test.go` 追加：

```go
// 批次 3.4 验收：断线 30s（测试内模拟为窗口内事件）重连后携带 Last-Event-ID，
// 服务端补发期间事件（前端列表自动刷新的接口侧保障）
func TestSSELastEventIDReplay(t *testing.T) {
	// 1. 事件表写入 3 条 deployment.created（platform_events，时间递增）
	// 2. GET /api/v1/events/stream 携带 Last-Event-ID=<第 1 条 ID>
	//    （httptest + 读取响应体，读到 2 条补发事件后断开）
	// 3. assert 响应含 id: <第2条> 与 id: <第3条> 行
}
```

- [ ] **Step 6: 跑测试**

Run: `cd backend && go build ./... && go test ./internal/eventbus/ ./tests/integration/ -run 'TestRedisSSEBridge|TestSSE' -v`
Expected: PASS

- [ ] **Step 7: Commit**

```bash
git add backend/internal/eventbus/ backend/internal/handler/ backend/internal/repository/ backend/cmd/server/main.go backend/tests/integration/
git commit -m "perf(ux): SSE 跨副本 Redis Pub/Sub 广播 + Last-Event-ID 断线重放（spec 3.4）"
```

---

### Task 7: Dashboard 环境健康并行化（3.7）

**Files:**
- Modify: `backend/internal/dashboard/service.go:246-344`
- Test: `backend/internal/dashboard/service_test.go`（若无则新建；参照 `resources_test.go` 装配）

- [ ] **Step 1: 写失败测试**

```go
// 批次 3.7：10 环境 mock 慢 K8s（每调用 300ms）时 Environments 总耗时
// <1.2s（并行限流 4：ceil(10/4)*300ms=900ms 预算）；串行为 3s
func TestEnvironmentsParallelUnderSlowK8s(t *testing.T) {
	// httptest K8s fake（/api/v1/namespaces/x/pods 慢 300ms）构造 10 环境 kubeconfig
	// 同 leaf：TTL 内第二次调用不再触发外部请求（podCount/degradedApps 缓存命中）
}
```

（K8s fake 端点与 kubeconfig 构造参照 `internal/dashboard/resources_test.go` 或 `internal/k8s` 测试既有做法。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./internal/dashboard/ -run TestEnvironmentsParallel -v`
Expected: FAIL（耗时 ~3s 超预算）

- [ ] **Step 3: 实现并行 + singleflight**

`service.go`：import 加 `"golang.org/x/sync/singleflight"`；包级缓存变量区加：

```go
var (
	podGroup  singleflight.Group
	argoGroup singleflight.Group
)
```

`podCount`/`degradedApps` 改为缓存 + singleflight 组合（`podCount` 示范，`degradedApps` 同构）：

```go
func (s *Service) podCount(ctx context.Context, env *model.Environment) int {
	cacheKey := env.ID
	v, _, _ := podGroup.Do("pod|"+cacheKey, func() (any, error) {
		externalMu.Lock()
		if cached, ok := podCache[cacheKey]; ok && time.Now().Before(cached.expires) {
			externalMu.Unlock()
			return cached.value, nil
		}
		externalMu.Unlock()
		count := 0
		callCtx, cancel := context.WithTimeout(ctx, externalCallTimeout)
		defer cancel()
		if n, err := k8s.CountPods(callCtx, []byte(env.K8sKubeconfig)); err == nil && n >= 0 {
			count = n
		}
		externalMu.Lock()
		podCache[cacheKey] = cachedValue[int]{value: count, expires: time.Now().Add(externalCacheTTL)}
		externalMu.Unlock()
		return count, nil
	})
	return v.(int)
}
```

（`degradedApps` 同构：`argoGroup.Do("argo|"+env.ID, ...)`。失败不缓存负结果的语义保持现状——失败也写缓存 0，与现实现一致。）

`Environments` 装配循环（271-291 行）并行化（参照 `application_runtime.go:44-63` 限流模式）：

```go
	result := make([]EnvironmentHealth, len(envs))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 4)
	for i := range envs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			env := &envs[i]
			health := EnvironmentHealth{
				Environment:   env.Name,
				IsActive:      env.IsActive,
				ClusterStatus: env.LastConnectionStatus,
			}
			if health.ClusterStatus == "" {
				health.ClusterStatus = "unknown"
			}
			if st, ok := statByEnv[env.ID]; ok {
				health.DeploymentsLast24h = st.Total
				if st.Total > 0 {
					health.DeploymentSuccessRate = round1(float64(st.Success) / float64(st.Total) * 100)
				}
			}
			health.TotalPods = s.podCount(ctx, env)
			health.DegradedApps = s.degradedApps(ctx, env)
			result[i] = health
		}(i)
	}
	wg.Wait()
	return result, nil
```

- [ ] **Step 4: 跑测试**

Run: `cd backend && go build ./... && go test ./internal/dashboard/ -v`
Expected: PASS（并行耗时断言 + 既有 dashboard 测试不回归）

- [ ] **Step 5: Commit**

```bash
git add backend/internal/dashboard/
git commit -m "perf(ux): 环境健康并行装配（限流4）+ podCount/degradedApps singleflight 防击穿（spec 3.7）"
```

---

### Task 8: 应用下拉轻量化（3.8）

**Files:**
- Modify: `backend/internal/repository/application_repository.go`（ListOptions）
- Modify: `backend/internal/service/application_service.go`（ListOptions）
- Modify: `backend/internal/handler/application_handler.go`（Options + swag）
- Modify: `backend/internal/router/router.go:239-240`（注册路由）
- Modify: `frontend/src/api/applications.ts`、`frontend/src/types/application.ts`
- Modify: 调用方替换（见 Step 5）
- Test: `backend/tests/integration/application_test.go`（扩展）、`frontend` 相应测试更新

- [ ] **Step 1: 写失败测试（后端）**

`application_test.go` 追加：

```go
// 批次 3.8：options 接口仅返回 id+name、按权限过滤（非成员应用不可见）、
// 大页上限 1000 单请求返回（无分页瀑布）
func TestApplicationOptions(t *testing.T) {
	// admin：全量应用 {id,name}
	// member：仅参与应用
	// 软删应用不出现
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./tests/integration/ -run TestApplicationOptions -v`
Expected: FAIL（路由 404 / 方法未定义）

- [ ] **Step 3: 后端实现**

`application_repository.go` 加：

```go
// ApplicationOption 应用下拉选项（批次 3.8）：仅 id+name，避免详情页下拉
// 拉全量 Application（gitops/takeover JSONB 大字段）
type ApplicationOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ListOptions 应用选项列表（批次 3.8）：单请求返回（上限 1000，应用数超限时
// 前端回退搜索），归属过滤与 List 同口径（R01）
func (r *ApplicationRepository) ListOptions(ctx context.Context, memberUserID string, memberIsAdmin bool) ([]ApplicationOption, error) {
	query := r.db.WithContext(ctx).Model(&model.Application{}).
		Select("id", "name")
	if !memberIsAdmin {
		query = query.Joins(
			"JOIN application_members ON application_members.application_id = applications.id "+
				"AND application_members.user_id = ? AND application_members.deleted_at IS NULL",
			memberUserID,
		)
	}
	var out []ApplicationOption
	err := query.Order("name ASC").Limit(1000).Scan(&out).Error
	return out, err
}
```

`application_service.go` 加透传方法：

```go
// ListOptions 应用下拉选项（批次 3.8）：权限过滤与列表接口一致
func (s *ApplicationService) ListOptions(ctx context.Context, userID string, isAdmin bool) ([]repository.ApplicationOption, error) {
	return s.apps.ListOptions(ctx, userID, isAdmin)
}
```

`application_handler.go` 加（swag 照 `ListDeploymentLocations` 模板）：

```go
// Options
//
//	@Summary		应用下拉选项
//	@Description	返回 id+name 轻量应用列表（上限 1000），按用户归属过滤；供各页应用下拉数据源，替代客户端串行分页遍历
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]repository.ApplicationOption}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope									"未认证"
//	@Router			/api/v1/applications/options [get]
func (h *ApplicationHandler) Options(c *gin.Context) {
	user := middleware.GetUser(c)
	opts, err := h.svc.ListOptions(c.Request.Context(), user.ID, user.Role == model.RoleAdmin)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, opts)
}
```

`router.go` apps 组内（`deployment-locations` 行后）加：

```go
			apps.GET("/options", perm.Require(model.PermApplicationsView), h.Application.Options)
```

（gin 静态段 `/options` 与 `/:id` 共存：静态优先，`deployment-locations` 已有先例。）

- [ ] **Step 4: 前端 API 与类型**

`frontend/src/types/application.ts`：

```ts
export interface ApplicationOption {
  id: string
  name: string
}
```

`frontend/src/api/applications.ts`（替换 `listAllApplications`，37-48 行删除）：

```ts
/** 应用下拉选项（批次 3.8）：后端轻量接口，替代全量串行分页遍历 */
export async function listApplicationOptions(): Promise<ApplicationOption[]> {
  const res = await client.get<ApiEnvelope<ApplicationOption[]>, ApiEnvelope<ApplicationOption[]>>(
    '/v1/applications/options',
  )
  return res.data
}
```

- [ ] **Step 5: 调用方替换（逐处核对仅消费 id/name）**

grep 全部非测试调用方：`CommandPalette.tsx:105`、`TopologyCard.tsx:28`、`DeploymentConsole.tsx:138`、`DeploymentHistory.tsx:92`、`PipelineConsole.tsx:54`、`Artifacts.tsx:93`。
对每处：读使用代码，若仅用 `id`/`name` 字段 → queryKey/类型换 `ApplicationOption[]`；若消费其他字段（如 `git_repo`、`takeover`）→ 保留 `listAllApplications` 不替换并记录。全部替换则删除 `listAllApplications` 与其类型依赖；保留任一调用方则函数保留。
同步修 `CommandPalette.test.tsx`、`TopologyCard.test.tsx`、`DeploymentConsole.test.tsx`、`DeploymentHistory.test.tsx`、`Artifacts.test.tsx` 的 mock（`listAllApplications` → `listApplicationOptions`，返回值裁剪为 `{id,name}[]`）。

- [ ] **Step 6: 跑验证**

Run: `cd backend && go build ./... && go test ./tests/integration/ -run TestApplicationOptions -v`
Run: `cd frontend && npx tsc --noEmit && npx vitest run && npm run lint`
Expected: PASS

- [ ] **Step 7: Commit**

```bash
git add backend/ frontend/src/
git commit -m "perf(ux): 应用下拉轻量化——/applications/options 轻量接口替代串行分页遍历（spec 3.8）"
```

---

### Task 9: 制品后端过滤（3.9）

**Files:**
- Modify: `backend/internal/repository/artifact_repository.go:76-98`（ListArtifacts 加 applicationID）
- Modify: `backend/internal/service/artifact_service.go:124-132`
- Modify: `backend/internal/handler/artifact_handler.go`（List 加 query 参数 + swag）
- Modify: `frontend/src/api/artifacts.ts`、`frontend/src/components/artifact/ApplicationArtifacts.tsx:28-49`
- Test: `backend/tests/integration/artifact_pagination_test.go`（扩展）、前端组件测试（若有）

- [ ] **Step 1: 写失败测试**

`artifact_pagination_test.go` 追加：

```go
// 批次 3.9：application_id 过滤参数——仅返回关联制品；与其他仓库制品隔离；
// 分页 total 为过滤后计数
func TestListArtifactsApplicationFilter(t *testing.T) {
	// 两个仓库各上传 3 个制品（应用 A 关联 2 个、无关联 1 个、应用 B 1 个）
	// ListArtifacts(repo1, "", appA, 1, 20) → 2 条且全部 application_id==A
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./tests/integration/ -run TestListArtifactsApplicationFilter -v`
Expected: FAIL（编译错误：参数数不符）

- [ ] **Step 3: 后端实现**

`artifact_repository.go` 签名与过滤：

```go
// ListArtifacts 制品分页列表（批次 3.9 支持 application_id 过滤：应用详情
// 制品页服务端过滤，替代全量拉取后前端 filter）
func (r *ArtifactRepository) ListArtifacts(ctx context.Context, repositoryID string, search string, applicationID string, page int, pageSize int) (*ArtifactPage, error) {
	// ... 现有代码；search 过滤后加：
	if applicationID != "" {
		query = query.Where("application_id = ?", applicationID)
	}
```

`artifact_service.go:124` 透传新参数；`artifact_handler.go` List 加 `applicationID := c.Query("application_id")` 并传入，swag `@Param` 补 `application_id query string false "关联应用过滤"`。全仓调用方编译修配（grep `ListArtifacts(`）。

- [ ] **Step 4: 前端服务端过滤**

`frontend/src/api/artifacts.ts` 的 `listArtifacts` params 加 `application_id?: string`。

`ApplicationArtifacts.tsx` 28-49 行改为：

```tsx
  const artifactsQueries = useQuery({
    queryKey: ['application-artifacts', applicationId, reposQuery.data?.length ?? 0],
    queryFn: async () => {
      const repos = reposQuery.data ?? []
      // 批次 3.9：服务端按应用过滤，每仓库单页拉取（100 条保护上限），
      // 不再全仓库分页遍历后前端 filter
      const perRepo = await Promise.all(
        repos.map(async (repo) => {
          const res = await listArtifacts(repo.id, {
            page: 1,
            page_size: 100,
            application_id: applicationId,
          })
          return res.items
        }),
      )
      return perRepo.flat().sort((a, b) => (a.created_at < b.created_at ? 1 : -1))
    },
    enabled: !!reposQuery.data,
  })
```

错误/空态接入批次 1 组件（照 `PipelinePanel` 三分支模式）：

```tsx
  if (reposQuery.isError) {
    return <Alert type="error" showIcon message="制品仓库加载失败" action={<Button size="small" onClick={() => reposQuery.refetch()}>重试</Button>} />
  }
  // 表格上方或替换区域：
  // artifactsQueries.isError → Alert + 重试（refetch）
  // !artifactsQueries.isLoading && data.length === 0 →
  //   <EmptyState description="该应用暂无关联制品——上传制品时选择关联应用即可在此查看" />
```

（EmptyState props 以 `frontend/src/components/EmptyState.tsx` 实际签名为准，参考批次 1 在 PipelinePanel 的接入方式。）

- [ ] **Step 5: 跑验证**

Run: `cd backend && go build ./... && go test ./tests/integration/ -run TestListArtifacts -v`
Run: `cd frontend && npx tsc --noEmit && npx vitest run src/components/artifact src/pages/Artifacts`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add backend/internal/repository/artifact_repository.go backend/internal/service/artifact_service.go backend/internal/handler/artifact_handler.go backend/tests/integration/ frontend/src/api/artifacts.ts frontend/src/components/artifact/
git commit -m "perf(ux): 制品列表支持 application_id 服务端过滤——应用制品页不再全量拉取（spec 3.9）"
```

---

### Task 10: 契约同步与整批验证

**Files:**
- Modify: `backend/tests/integration/contract_drift_test.go`（如断言失败）
- Modify: `frontend/src/types/deployment.ts`、`frontend/src/types/application.ts`（如 Task 3/8 有遗漏）

- [ ] **Step 1: 后端全量**

Run: `cd backend && go build ./... && go vet ./... && go test ./internal/...`
Expected: 全 PASS

- [ ] **Step 2: 集成测试全量**

Run: `cd backend && go test ./tests/integration/`
Expected: 全 PASS。重点核对批次 3 触及的既有行为：`deployment_test`、`deployment_recovery_test`、`stale_deployment_test`、`ordering_failpath_test`、`sse_test`、`jenkins_test`、`eventbus_test`、`dashboard_test`、`artifact_pagination_test`、`contract_drift_test`。

- [ ] **Step 3: 前端全量**

Run: `cd frontend && npx tsc --noEmit && npx vitest run && npm run lint`
Expected: 全 PASS

- [ ] **Step 4: 修复漂移并提交**

`contract_drift_test` 失败时按其提示同步前端 types 或 swag 注释；修复后：

```bash
git add -A && git commit -m "chore(ux): 批次3整批验证——契约同步与测试修复"
```

---

## 自审记录（对照 spec）

1. **Spec 覆盖**：3.1→Task 2；3.2→Task 4；3.3→Task 5；3.4→Task 6；3.5→Task 3；3.6→Task 1；3.7→Task 7；3.8→Task 8；3.9→Task 9。批间依赖：3.9 依赖的空态组件（1.3）与 3.5 依赖的失效基础设施（1.4）均已随批次 1/2 交付。✅
2. **执行顺序约束**：Task 1 先行（Task 6 重放查询依赖 `idx_platform_events_created`）；Task 2 先于 Task 3（同文件信号量接入点）；Task 4-9 相互独立可任意排序；Task 10 收尾。✅
3. **验收对照**：每 Task 测试步骤对应 spec 验收句（<500ms 触发、3s 单次 ArgoCD、<1s Jenkins、双副本 SSE、15 触发 10 执行、EXPLAIN 走索引、<8s 环境、下拉无瀑布、服务端过滤）。✅
