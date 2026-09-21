# 任务包 08：多副本解锁（R08）

## 目标

消除三处单实例内存态约束，使 backend 可水平扩副本：WS 一次性票据、登录限流、恢复/轮询的副本互斥。

## 前置

任务包 03（依赖管理就绪）、任务包 07（poller 已抽包，租约加在 poller 调用方）。

## 任务

### WS 票据迁 Redis

1. `backend/internal/middleware/ws_ticket.go` 抽 `TicketStore` 接口，保留内存实现（`memoryTicketStore`，测试与单副本用）；新增 `redisTicketStore`（`SET ticket value EX 60 NX` + `GETDEL` 消费，保证一次性语义）。
2. 选型：`github.com/redis/go-redis/v9`（唯一允许的新依赖）。
3. 装配：`cmd/server/main.go` 按 `REDIS_ADDR` 非空选择实现；为空保持现状并打一条 Warn 日志（"单副本模式"）。

### 登录限流迁 Redis

1. `backend/internal/service/login_limiter.go` 同样抽接口：内存版保留；Redis 版用 `INCR`+`EXPIRE 15m`（键 `rl:{username}:{ip}`），命中上限后 `TTL` 返回剩余锁定时间；prune 逻辑不再需要（过期即清）。
2. Redis 不可用时降级内存实现并 Warn（不可用即放行是错误方向）。

### 恢复与后台任务的 leader election

1. 用 `k8s.io/client-go/tools/leaderelection`（已是间接依赖，无需新增）实现选主：lease 名 `unideploy-backend-leader`，namespace 从 `POD_NAMESPACE` 环境变量取，LeaseDuration/RenewDeadline/RetryPeriod 取 15s/10s/2s。
2. 仅 leader 执行：`RecoverActiveDeployments`、`RecoverActiveRuns`、审批扫描器、outbox_dispatcher、环境探活、retention 清理（任务包 05 的定时任务）。非 leader 的 backend 仍正常服务 HTTP/WS（读接口无状态）。
3. 非本包已列的后台 goroutine（如有新发现）一并纳入 leader-only 清单并在 main.go 集中装配处注释完整清单。
4. 非 K8s 形态（compose/本地）：`LEADER_ELECTION=auto` 默认在检测到 `POD_NAMESPACE` 时启用，否则单实例直跑，行为向后兼容。

### 部署清单

1. `deploy/k8s/backend-deployment.yaml`：replicas 1→2，加 `podAntiAffinity`（preferred，按 hostname）与 PDB（`deploy/k8s/backend-pdb.yaml`，minAvailable 1）；注入 `REDIS_ADDR`、`POD_NAMESPACE`。
2. `deploy/docker-compose.yml` 补 redis 服务；`deploy/k8s/` 加 redis-deployment+service（单副本+PVC 持久化可选，票据/限流数据可丢失故 emptyDir 即可，注释说明）。
3. `deploy/overlays/prod/kustomization.yaml` 的 replicas patch 同步改 2。

## 禁区

- 不改 outbox 的 SKIP LOCKED 领取逻辑（本就多副本安全）。
- 不做 Redis Cluster/哨兵配置（单实例 Redis，注释注明其不可用时的降级行为）。
- 轮询本身不做分布式（仍 leader 单点轮询，副本扩容是为 HTTP 可用性，注释写明该取舍）。

## 验收标准

1. 单测：redisTicketStore/login limiter Redis 版用 miniredis（`github.com/alicebob/miniredis/v2`，允许的新测试依赖）覆盖签发/消费/过期/并发消费一次成功；
2. 集成测试：双副本模拟（两个 service 实例共享测试 DB）仅 leader 执行恢复，kill leader 后 15s 内另一副本接管并完成恢复（写进 `tests/integration/leader_election_test.go`，非 K8s 环境用假锁实现注入）；
3. `kubectl apply --dry-run=client` 通过；compose 起两个 backend 副本 + redis，登录限流计数跨副本共享（A 副本错 4 次、B 副本第 5 次被锁）。
