# 任务包 05：审计补全与数据保留策略（R06+R07）

## 目标

1. 审计盲区补全：登录成败、WS 终端会话、审计导出行为全部落审计库。
2. 三张只增不删的表建立保留与清理机制：audit_logs（≥180 天）、notification_outbox 终态记录（30 天）、artifacts（可选 TTL，默认关闭）。

## 现状证据（先重新定位）

- 审计路由映射缺 login/exec/network-test：`backend/internal/middleware/audit.go:19-52`
- 审计中间件有异步写入与 recover：`backend/internal/middleware/audit.go:174-189`
- outbox 表结构与状态：`backend/internal/model/notification_outbox.go:26-39`
- audit 表仅有 Create/List/ExportAll：`backend/internal/repository/audit_repository.go`

## 任务

### 审计补全（R06）

1. `middleware/audit.go` 路由映射表补：`POST /api/v1/login`（失败同样记录，body 中 password 字段已有打码词表覆盖，确认 `password` 在打码列表内）、`POST /api/v1/pods/:ns/:name/network-test`。注意登录时无 Auth 上下文，actor 取请求 body 的 username 字段，失败时记 `status_code` 即可区分成败。
2. WS 终端审计：`backend/internal/handler/pod_handler.go` 的 exec 会话已有开始/结束应用日志（pod_handler.go:256-275 附近），改为额外写审计库：会话开始写一条 `action=exec_start`、结束写 `action=exec_end`，resource_type=pod，详情含 namespace/pod/container/duration_seconds（不记键盘输入内容——写明注释：终端全量键盘审计存在合规争议，仅记会话元数据）。
3. 审计导出自审：`backend/internal/handler/audit_handler.go` Export 成功后写一条 `action=export` 的审计记录（含导出行数与筛选条件）。
4. audit_logs 表加 `details JSONB` 若现有字段不足以承载（先核对 `migrations/0016_audit_logs.sql` 字段，够用则不加）。

### 保留策略（R07）

1. 新迁移 `0021_retention.sql`：无需 DDL 则此编号跳过给后续（先检查是否需要索引：outbox 按 `(status, updated_at)` 的清理索引，缺则建）。
2. 新建 `backend/internal/service/retention_service.go`：
   - `CleanAuditLogs(ctx, olderThan)`：分批（每批 1000）删除 `created_at < cutoff`，返回删除数；
   - `CleanOutbox(ctx, olderThan)`：仅删 status IN (sent, failed) 的终态行；
   -制品 TTL 留接口 `CleanArtifacts` 默认不启用（配置为 0 即关闭）。
3. main.go 装配：每日 03:30 触发（`time.Ticker` 每 24h + 启动时延迟随机 0-30min 防多副本同刻执行，多副本安全的幂等删除，无租约需求）；删除量记日志 + Prometheus 计数器 `unideploy_retention_deleted_total{table=...}`（加进 `internal/metrics/metrics.go`）。
4. 保留天数可配：`internal/config/config.go` 加 `AUDIT_RETENTION_DAYS`（默认 180）、`OUTBOX_RETENTION_DAYS`（默认 30）、`ARTIFACT_RETENTION_DAYS`（默认 0=关闭），`backend/.env.example` 同步。
5. 集成测试 `backend/tests/integration/retention_test.go`：造旧/新两条 audit、sent/pending 两条 outbox → 执行清理 → 断言只删该删的。

## 禁区

- 不动 audit 中间件的打码词表与失败操作留痕逻辑（已正确）。
- 不删 deployment_records（永久保留，合规要求）。
- 清理逻辑必须分批删除（单条 DELETE 不许无 LIMIT）。

## 验收标准

- 手工 curl 登录失败 5 次：audit-logs 接口能查到 5 条 login 失败记录且 body 无明文密码；
- 开一次 xterm 终端后审计库有 exec_start/exec_end 两条；
- retention 集成测试全过；`go test -race ./internal/...` 与既有集成测试全绿。
