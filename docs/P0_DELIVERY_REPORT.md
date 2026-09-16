# UniDeploy 平台 P0 修复交付报告

- **交付日期**：2026-09-11
- **交付范围**：P0-1 ~ P0-6 六项平台安全与可靠性修复 + 3 项既有缺陷修复
- **验证状态**：`go build` / `go vet` / `go test ./... -count=1` 全部通过
- **适用版本**：Go 1.21 + Gin + GORM + PostgreSQL 15（backend）；React 18 + TS + AntD 5（frontend，本次未触及）

---

## 1. 执行摘要

**一句话总结**：本次交付修复了部署恢复、回滚审批、生产判定、审计日志、可观测性与审批竞态六项 P0 级缺陷，使 UniDeploy 的部署生命周期在进程崩溃、审批并发、生产误操作三类风险场景下具备完整防护，并首次建立了业务级 Prometheus 可观测体系。

### P0 完成状态

| 任务 | 内容 | 状态 |
| :--- | :--- | :---: |
| P0-1 | approved 孤儿记录（进程重启后审批通过的部署永久悬挂） | ✅ |
| P0-2 | 回滚免审批不可配置（强管控环境回滚绕过审批） | ✅ |
| P0-3 | 生产环境判定依赖 `name == "prod"` 命名约定 | ✅ |
| P0-4 | 写操作无审计日志 | ✅ |
| P0-5 | 业务可观测指标缺失（5 个指标零打点、无 Prometheus 部署配置） | ✅ |
| P0-6 | `ExpireOverdue` 审批竞态（超时扫描覆盖已批准审批单） | ✅ |

### 额外修复的既有缺陷

| 缺陷 | 影响 |
| :--- | :--- |
| 迁移漂移（5 张表缺 `deleted_at` 列） | 生产 `DB_AUTO_MIGRATE=false` 路径下角色/设置/制品接口报 `column "deleted_at" does not exist` |
| `/profile` 响应结构变更后测试断言过时 | 集成测试误报，掩盖真实回归 |
| 通知密钥脱敏改造后测试断言过时 | 集成测试断言与安全设计冲突 |
| 竞态测试事务泄漏（开发过程中发现并修复） | 失败路径挂死测试进程 300s |

---

## 2. 逐项交付详情

### P0-1：approved 孤儿记录

**问题**：轮询 goroutine 存活于进程内存，重启后 `pending/running/approved` 记录永久悬挂；尤其 approved（审批已通过、执行丢失）会永久占用 app+env 在途部署互斥唯一索引，该应用该环境从此无法发起任何部署。

**修复方案**：
- `RecoverActiveDeployments` 纳入 `approved` 状态：未超窗则经幂等入口 `ExecuteApprovedDeployment` 重新执行，超过 `ApprovedExecuteTimeout` 收敛为 failed；
- 新增 30 分钟执行窗口常量 `ApprovedExecuteTimeout`；
- 扫描器兜底 `FailStaleApprovedDeployments` 随审批超时周期调用，覆盖无需重启的丢失场景（goroutine panic 漏网等）。

**涉及文件**：
- `backend/internal/service/deployment_service.go:33`（常量）
- `backend/internal/service/deployment_service.go:781`（RecoverActiveDeployments，approved 分支 :798-817）
- `backend/internal/service/deployment_service.go:839`（FailStaleApprovedDeployments）
- `backend/internal/service/approval_service.go:201`（扫描器周期调用）

**测试覆盖**：`backend/tests/integration/deployment_recovery_test.go`
- `TestRecoverApprovedOrphanRestart`（:74）：重启后 approved 记录必须重新执行至 success，而非悬挂；
- `TestRecoverStaleApprovedConverged`（:106）：滞留超窗的 approved 收敛为 failed 并释放互斥索引。

**验证结果**：✅ 两用例通过；全量回归通过。

### P0-2：回滚免审批不可配置

**问题**：回滚此前无条件免审批，强管控环境（如生产）的回滚完全绕过审批流。

**修复方案**：环境级独立开关 `rollback_require_approval`（默认 `false`，回滚是故障恢复动作，免审批保证 MTTR）；置 `true` 时回滚与部署同样走审批流，且经 `CreateWithDeploymentTx` 与回滚意图记录原子创建，防止孤儿 `pending_approval`。

**涉及文件**：
- `backend/migrations/0014_rollback_require_approval.sql`（DDL，DEFAULT false）
- `backend/internal/model/environment.go:24`、`environment_repository.go:65`、`environment_handler.go:33,49`
- `backend/internal/service/deployment_service.go:351-393`（审批分支）、`:369`（原子创建）

**测试覆盖**：`backend/tests/integration/rollback_approval_test.go`
- `TestRollbackWithoutApproval`（:55）：默认免审批——ops 直接 `pending` 执行且无审批单（:78-87），developer 对生产回滚仍被拒；
- `TestRollbackWithApproval`（:100）：开关打开后 developer/ops 回滚均进入 `pending_approval` 并产生 pending 审批单。

**验证结果**：✅ 两用例通过；开关双向行为均被断言。

### P0-3：生产环境判定

**问题**：生产判定依赖 `name == "prod"` 命名约定，环境改名或命名不规范即绕过生产限制（角色限制、Pod 生产操作开关）。

**修复方案**：`environments` 表新增显式 `is_production` 布尔列；存量数据一次性回填（`lower(name) LIKE '%prod%'`，仅迁移执行，非运行时逻辑）；运行时判定全部改为显式标记。

**涉及文件**：
- `backend/migrations/0015_is_production.sql`（DDL + 存量回填）
- `backend/internal/model/environment.go:27`、`environment_repository.go:65`、`environment_handler.go:35,51`
- `backend/internal/service/pod_service.go:33`（判定注释：以显式标记为准）

**测试覆盖**：`backend/tests/integration/is_production_test.go`
- `TestIsProductionFlag`（:36）：显式 `true/false` 均生效、按名称推断兜底、更新可切换（:60, :82, :111）。

**验证结果**：✅ 全局搜索 `Name == "prod"` 零运行时命中；用例通过。

### P0-4：审计日志

**问题**：全部写操作（部署/审批/环境/用户/角色/设置等）无审计留痕，操作不可追溯。

**修复方案**：`audit_logs` 表 + 审计中间件。路由模板→(动作, 资源类型) 映射表驱动；异步写入（goroutine + 5s 超时 + panic 兜底，失败不影响业务请求）；请求体敏感字段递归打码（password/token/secret/kubeconfig 等）；未认证记 `anonymous`，失败操作同样留痕。

**涉及文件**：
- `backend/migrations/0016_audit_logs.sql`（DDL + 3 个索引）
- `backend/internal/model/audit_log.go:12`、`pkg/database/postgres.go:81`（AutoMigrate 注册）
- `backend/internal/middleware/audit.go:23-52`（映射表）、`:131-191`（中间件）、`:60-114`（脱敏）
- `backend/internal/repository/audit_repository.go`（写入/查询/导出）

**测试覆盖**：`backend/tests/integration/audit_test.go`
- `TestAuditLogs`（:33）：异步写入落库轮询断言，覆盖 `environment.create` 与 `deployment.rollback`（含操作人/资源 ID）。

**验证结果**：✅ 六类写操作映射齐全（audit.go:23-52），用例通过。

### P0-5：业务可观测指标

**问题**：7 个业务指标定义后 5 个零打点；无 `deploy/prometheus/` 配置；告警无数据支撑。

**修复方案**：
- **终态计数**（`DeploymentResultTotal`）：repository 层 8 个终态写点打点，以 `RowsAffected>0` 为条件（防并发覆盖路径虚增）；
- **耗时分布**（`DeploymentDurationSeconds`）：service 层 Webhook 路径（复用已查记录）与 `finish` 兜底路径（updated 后一次主键查询取 StartedAt）；审批 rejected 等无执行耗时语义的路径刻意不观测；
- **Outbox**：派发器每轮刷新积压 Gauge（新增 `OutboxRepository.OutboxBacklog` 一条 SQL 同时取 count 与最老滞留秒数，替代无人调用的 `CountPending`）；派发失败 Counter；
- **轮询器**：启动/自清理/停止三处同步 `len(pollCancels)`；
- **新增 2 个告警支撑指标**：`unideploy_outbox_oldest_pending_age_seconds`（最老消息滞留）、`unideploy_deployment_stale_approved_total`（approved 滞留收敛计数）；
- **部署配置**：`deploy/prometheus/` 三件套（抓取配置、7 条告警规则、接入文档）。

**涉及文件**：
- `backend/internal/metrics/metrics.go`（指标定义 + helper）
- `backend/internal/repository/deployment_repository.go:162,185,236,273,291`（终态计数）
- `backend/internal/repository/approval_repository.go:45,139,182`（rejected 计数）
- `backend/internal/repository/outbox_repository.go:49`（OutboxBacklog）
- `backend/internal/service/deployment_service.go:468,858`（耗时）、`:710,720,766`（轮询 Gauge）
- `backend/internal/service/outbox_dispatcher.go:74-78,120`（积压/失败）
- `deploy/prometheus/prometheus.yml`、`alerts.yml`、`README.md`

**测试覆盖**：
- 单测 `backend/internal/metrics/metrics_test.go`：5 个 helper 行为（Counter 增量、Histogram SampleCount、nil 跳过、Gauge 读写、0 值不计数）；
- 集成 `backend/tests/integration/metrics_test.go`：真实解析 `/metrics` exposition——审批超时→`{rejected}` 增长、滞留收敛→`{failed}` 与 stale counter 增长、未知 topic 派发→`dispatch_failures_total` 增长 + 积压 Gauge 刷新（`TestMetricsDeploymentResultCounters` :59、`TestMetricsOutboxDispatch` :109）。

**验证结果**：✅ 全部通过；YAML 经解析器校验（7 条规则，覆盖 6 个告警场景）。

### P0-6：审批竞态

**问题**：`ExpireOverdue` 的审批单 UPDATE 只有 `WHERE id IN ?`。READ COMMITTED 下 SELECT 与 UPDATE 之间若 `ApproveTx` 已将该单置为 approved 并提交，UPDATE 会按最新已提交行重估 WHERE（EvalPlanQual）并把已批准的单覆盖为 expired，审批与部署状态机错乱。

**修复方案**：
- UPDATE 补 `AND status='pending'` 守卫，抽取为生产与测试共用的 `repository.ExpireApprovals`；
- 同事务部署记录 UPDATE 原有 `AND status='pending_approval'` 守卫，确认无需改动，二者协同闭环（间隙中被批准的部署记录已是 approved，不会被改写为 rejected）；
- `count` 语义修正：由「SELECT 到的数量」改为「守卫后实际过期数」（`RowsAffected`），竞态发生时二者不同，前者虚高；唯一调用方仅用于日志，无兼容影响。

**涉及文件**：
- `backend/internal/repository/approval_repository.go:182`（ExpireOverdue）、`:233`（ExpireApprovals 守卫 UPDATE）、`:240`（`AND status='pending'`）

**测试覆盖**：`backend/tests/integration/approval_race_test.go`
- `TestExpireOverdueRaceWithApprove`（:107）：双事务精确交错复现竞态序列——事务 A 执行扫描 SELECT（快照中单据仍 pending）→ 事务 B 独立提交批准 → 事务 A 执行生产同款守卫 UPDATE；断言已批准单不被覆盖（仍 approved）、`expired == 0`；
- `TestExpireOverdueNormalPath`（:168）：真过期置 expired + 部署记录同步 rejected、未过期不动、`count == 1`；
- **变异验证**：临时移除守卫后测试立即转红（「实际更新 1 条」），证明竞态真实存在且测试非恒真断言。

**验证结果**：✅ 全部通过；守卫与测试双向有效。

---

## 3. 额外修复的既有缺陷

### 3.1 迁移漂移（0017）

- **现象**：`TestMigrationDrift` 报 5 处漂移——`roles`/`system_settings`/`artifacts`/`artifact_repositories`/`credentials` 模型含 `gorm.DeletedAt`（GORM 查询追加 `WHERE deleted_at IS NULL`），建表 SQL 缺列。
- **根因**：`0010_fix_deleted_at.sql` 只补了 `pipelines`/`deployment_approvals` 2 张表，漏了这 5 张。
- **影响**：生产 `DB_AUTO_MIGRATE=false`（走 migrations 建表）路径下，角色/系统设置/制品接口报 `column "deleted_at" does not exist`。
- **修复**：新增 `backend/migrations/0017_fix_deleted_at_remaining.sql`，照 0010 模式为 5 张表补列 + 索引（`ADD COLUMN IF NOT EXISTS` 幂等）。
- **验证**：`TestMigrationDrift` 独立双库比对（drift_a 走 SQL 迁移、drift_b 走 AutoMigrate）通过，零漂移。

### 3.2 `/profile` 测试断言过时

- **现象**：`TestChangePasswordAndTokenRevocation/新 Token 可用` 失败，`username=` 为空。
- **根因**：`/profile` 响应已改为 `data={user, permissions}`（`auth_handler.go:185-188`，前端 `OAuthCallbackPage.tsx:38` 依赖 `profile.user`/`profile.permissions`），测试仍按旧结构 `data.username` 解析。
- **修复**：`auth_password_test.go` 改为解析 `data.user.username`，并补解析错误检查（原代码 `_ = json.Unmarshal` 吞错）。

### 3.3 通知密钥脱敏测试断言过时

- **现象**：`TestNotificationSettings/保存钉钉配置并回显` 失败，`dingtalk_secret` 为空。
- **根因**：密钥脱敏是现行安全设计——保存/查询响应均不回显 secret，仅返回 `*_set` 标记（`setting_service.go:59-69` 注释明确「密钥本身不回传」，前端只提交不读回）；测试仍断言明文回显 `SEC123`。
- **修复**：`settings_users_test.go` 改为断言 `dingtalk_secret` 为空且 `dingtalk_secret_set=true`，持久化检查同样改用 set 标记。

### 3.4 竞态测试事务泄漏

- **现象**：P0-6 变异验证时，测试失败路径（`Fatalf` 提前退出）跳过 `txA.Commit/Rollback`，泄漏持有未提交事务的连接，测试进程退出时挂死（超时 300s）。
- **修复**：`approval_race_test.go` 事务开启后立即 `defer txA.Rollback()` 兜底（Commit 后 Rollback 为无害 no-op），任何失败路径都能干净释放连接。

---

## 4. 新增的可观测能力

### 4.1 指标清单

| 指标名称 | 类型 | 标签 | 说明 |
| :--- | :--- | :--- | :--- |
| `unideploy_deployment_duration_seconds` | Histogram | — | 部署 started_at → 终态耗时分布 |
| `unideploy_deployment_result_total` | Counter | `status` | 部署终态计数（success/failed/rollback/rejected），8 个终态写点全覆盖 |
| `unideploy_deployment_stale_approved_total` | Counter | — | approved 滞留超 30 分钟窗口被收敛为 failed 的记录数，正常恒为 0 |
| `unideploy_external_api_duration_seconds` | Histogram | `target` | ArgoCD/Jenkins API 调用耗时 |
| `unideploy_external_api_errors_total` | Counter | `target` | ArgoCD/Jenkins API 失败计数 |
| `unideploy_outbox_pending` | Gauge | — | 通知发件箱待派发条数 |
| `unideploy_outbox_oldest_pending_age_seconds` | Gauge | — | 最老待派发消息滞留时长 |
| `unideploy_outbox_dispatch_failures_total` | Counter | — | 通知派发失败次数（含重试） |
| `unideploy_active_pollers` | Gauge | `kind` | 在途轮询 goroutine 数（异常增长=泄漏信号） |
| `unideploy_http_requests_total` | Counter | `method,route,status` | HTTP 请求总数（route 为路由模板，无高基数） |
| `unideploy_http_request_duration_seconds` | Histogram | `method,route` | HTTP 请求耗时 |
| `unideploy_http_requests_inflight` | Gauge | — | 处理中 HTTP 请求数 |

标签约定：仅 `status/target/kind/method/route` 等低基数标签，不含应用 ID、环境 ID 等用户数据维度。

### 4.2 告警规则清单（deploy/prometheus/alerts.yml）

| 规则名 | 触发条件 | 级别 |
| :--- | :--- | :--- |
| `OutboxPendingBacklog` | `unideploy_outbox_pending > 50` 持续 5m | warning |
| `OutboxOldestPendingTooOld` | `unideploy_outbox_oldest_pending_age_seconds > 600` 持续 5m | warning |
| `DeploymentSuccessRateLow` | 1h 窗口 `success / 全部终态 < 0.8` 持续 10m | critical |
| `ArgoCDAPIErrorRateHigh` | 5m 窗口 `errors / 调用总数 > 0.05` 持续 5m | warning |
| `HTTPErrorRateHigh` | 5m 窗口 `5xx / 总请求 > 0.01` 持续 5m | critical |
| `StaleApprovedConverged` | `increase(unideploy_deployment_stale_approved_total[10m]) > 0` | warning |
| `BackendPodRestarting` | `kube_pod_container_status_restarts_total` 30 分钟增量 > 3（依赖 kube-state-metrics） | warning |

除法类规则在无流量时分母为 0、结果为 NaN，Prometheus 视为不触发，无额外防护需求。

---

## 5. 技术亮点

1. **EvalPlanQual 竞态建模与守卫修复**（P0-6）：READ COMMITTED 下 UPDATE 按最新已提交行重估 WHERE，先 SELECT 后 UPDATE 的两段式写入天然存在覆盖窗口。守卫 `AND status='pending'` 让已处理的行被 EvalPlanQual 跳过，同时使 `RowsAffected` 反映真实影响面。双事务精确交错测试把「并发」变成确定性时序，配变异验证闭环。
2. **变异测试验证测试有效性**（P0-6）：临时移除守卫→测试立即转红（「实际更新 1 条」）→恢复转绿，证明测试捕获的是真实竞态而非恒真断言。红-绿证据完整存于本报告与测试注释。
3. **RowsAffected 语义修正**（P0-6/P0-5）：`count` 从「SELECT 到的数量」改为「守卫后实际变更数」；终态计数以 `RowsAffected>0` 为条件——两处修正同源：条件写时代码必须区分「尝试更新」与「实际变更」。
4. **终态计数单一来源原则**（P0-5）：8 个 repository 终态写点集中打点而非散布在 service 调用方，新增终态路径时打点天然跟随数据写入；耗时观测则留在能拿到 `started_at` 的 service 层，两者职责分离。
5. **守卫函数生产/测试同源**（P0-6）：`ExpireApprovals` 导出后由 `ExpireOverdue` 与竞态测试共用同一实现，测试不会因 SQL 复制而漂移。
6. **schema 漂移门禁的价值实证**（额外修复）：`TestMigrationDrift` 双库比对（SQL 迁移 vs AutoMigrate）精准捕获 0010 迁移的遗漏——该缺陷在开发/测试环境（AutoMigrate 路径）完全不可见，只会在生产 DB 配置下爆发。
7. **测试失败路径的资源安全**（额外修复）：事务型测试一律 `defer Rollback` 兜底，避免断言失败路径泄漏连接挂死整个测试进程。

---

## 6. 遗留事项

| 事项 | 状态 | 建议跟进 |
| :--- | :--- | :--- |
| `deploy/prometheus/` YAML 已过解析器校验，本机无 promtool | 建议补验 | CI 或部署侧执行 `promtool check config prometheus.yml && promtool check rules alerts.yml`（命令见 deploy/prometheus/README.md） |
| 告警通知渠道（Alertmanager → 钉钉/飞书） | 未包含 | 按团队值班体系接入 Alertmanager 路由 |
| Pod 重启告警依赖 kube-state-metrics | 可选 | 集群未部署时该规则不产生数据、不误报；按需部署或删除 |
| `/metrics` 端点无 JWT 鉴权 | 已知设计 | 依靠网络层隔离（仅内网可达），勿经 Ingress 暴露公网（README 已注明） |
| `internal/service` 包测试目录为空（业务逻辑测试集中在 tests/integration） | 既有结构 | 后续可为 service 层引入表驱动单测，降低集成测试耗时（当前 integration 全量约 122s） |

P0-1 ~ P0-6 无未完成部分。

---

## 7. 验证方式

### 完整验证命令

```bash
cd backend

# 1. 编译 + 静态检查（预期：无任何输出）
go build ./... && go vet ./...

# 2. 全量测试（单元 + 集成；集成测试需 PostgreSQL，默认 localhost:5432 test_db）
go test ./... -count=1

# 3. P0 关键测试逐项复验
go test ./tests/integration/ -count=1 -run 'TestRecoverApproved|TestRecoverStale' -v   # P0-1
go test ./tests/integration/ -count=1 -run 'TestRollback(Without|With)Approval' -v     # P0-2
go test ./tests/integration/ -count=1 -run 'TestIsProductionFlag' -v                   # P0-3
go test ./tests/integration/ -count=1 -run 'TestAuditLogs' -v                          # P0-4
go test ./internal/metrics/ -count=1 -v                                                # P0-5 单测
go test ./tests/integration/ -count=1 -run 'TestMetrics' -v                            # P0-5 集成
go test ./tests/integration/ -count=1 -run 'TestExpireOverdue' -v                      # P0-6（含竞态交错测试）
go test ./tests/integration/ -count=1 -run 'TestMigrationDrift' -v                     # 0017 迁移漂移门禁

# 4. Prometheus 配置校验（部署侧）
promtool check config ../deploy/prometheus/prometheus.yml
promtool check rules ../deploy/prometheus/alerts.yml

# 5. 指标端点冒烟（服务启动后）
curl -s localhost:8080/metrics | grep '^unideploy_'
```

### 预期输出

- 命令 1：无输出（退出码 0）。
- 命令 2：所有包 `ok`，无 `FAIL`；关键包预期：
  ```
  ok  github.com/unideploy/unideploy/internal/metrics      ~1.0s
  ok  github.com/unideploy/unideploy/tests/integration     ~122s
  ```
- 命令 3：各 `-run` 组合全部 `--- PASS`，其中 P0-6 两个用例：
  ```
  --- PASS: TestExpireOverdueRaceWithApprove
  --- PASS: TestExpireOverdueNormalPath
  ```
- 命令 5（部署发生终态后）预期至少包含：
  ```
  unideploy_deployment_result_total{status="success"} ...
  unideploy_active_pollers{kind="deployment"} 0
  unideploy_outbox_pending ...
  unideploy_outbox_oldest_pending_age_seconds ...
  ```

### 集成测试环境准备

```bash
docker run -d --name unideploy-test-pg \
  -e POSTGRES_USER=unideploy -e POSTGRES_PASSWORD=unideploy -e POSTGRES_DB=test_db \
  -p 5432:5432 postgres:15
```

无库环境下快速跑单测：`UNIDEPLOY_SKIP_INTEGRATION=1 go test ./...`（集成测试跳过，非 CI 场景慎用，防「假绿」）。
