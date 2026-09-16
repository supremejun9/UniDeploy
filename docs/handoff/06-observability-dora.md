# 任务包 06：可观测性补全 + DORA 指标页 + 漂移检测（R13+R28+R29）

## 目标

1. 补齐 5 类缺失指标并修复 panic 泄漏；2. 新增 DORA 四指标统计接口与前端页；3. 新增 ArgoCD 漂移（OutOfSync）展示与告警。

## 现状证据（先重新定位）

- 指标定义：`backend/internal/metrics/metrics.go`；HTTP 中间件 inflight 无 defer：`backend/internal/middleware/metrics.go:45-47`；Recovery 注册在 Metrics 外层：`backend/internal/router/router.go:87-93`
- `unideploy_active_pollers{kind="build"}` 从未打点：pipeline_service.go 轮询生命周期（对照 deployment_service.go:777,792,840,861 的打点位置）
- DB stats 未导出：`backend/pkg/database/postgres.go:48-55`
- finishRun 只写库不打点：pipeline_service.go finishRun
- dashboard 已有 60s 外部缓存与原生 SQL 聚合先例：`backend/internal/dashboard/service.go`

## 任务

### 指标补全（R13）

1. 修 inflight 泄漏：metrics 中间件改为 `defer g.Inc/Dec` 模式（或把 Recovery 移到 Metrics 内层，二选一并在注释说明 chosen 方案），确保 panic 路径 Dec 必达、5xx 计入 http_requests_total。
2. pipeline 轮询生命周期补 `SetActivePollers(ctx, "build", n)` / 递减（对齐 deployment 侧四处打点位置）；finishRun 补 `unideploy_pipeline_run_result_total{status}` 与 `unideploy_pipeline_run_duration_seconds`。
3. 审批等待时长：`approval_repository.go` 的 ApproveTx/RejectTx/ExpireOverdue 成功路径打 `unideploy_approval_wait_seconds`（now - created_at）Histogram。
4. DB 连接池：postgres.go 起一个 30s 间隔 goroutine（safego.Go 包裹）导出 `unideploy_db_pool_in_use`、`unideploy_db_pool_wait_count_total`、`unideploy_db_pool_max_open`。
5. 制品磁盘用量：retention/每 10min 扫描 storage 根目录计算总量，导出 `unideploy_artifact_storage_bytes`（文件多则用 inode 缓存增减量，简单起见首次全扫+每次重扫皆可，目录规模小）。

### DORA 四指标（R28）

1. 新增 `backend/internal/dashboard/dora.go`（service 层，复用 dashboard 的 gorm 聚合模式）+ handler + 路由 `GET /api/v1/dashboard/dora?days=30`（权限：登录即可，与 dashboard 组一致）：
   - 部署频率：success 部署数/天（deployment_records.status=success）；
   - 变更前置时长（lead time）：暂用 pipeline_runs 结束时间到对应部署 started_at 的中位差（应用+镜像关联缺失则按"应用+3 天窗口内最近构建"近似，代码注释写明近似口径）；
   - MTTR：failed→下一次 success 的时长中位（按应用分组）；
   - 变更失败率：failed / (success+failed)。
2. 全部 SQL 聚合（COUNT/AVG + GROUP BY），禁止循环查询。
3. 前端：`frontend/src/pages/Dashboard.tsx` 下方加 DORA 卡片区（四个数值+30 天迷你趋势，复用 ECharts），`frontend/src/api/dashboard.ts` 加接口，配 `Dashboard.test.tsx` 补一个 DORA 区块渲染断言。

### 漂移检测（R29）

1. ArgoCD client 已有取应用状态的方法，新增 service 方法 `GetDriftSummary(ctx)`：复用 dashboard 的 60s 缓存模式，聚合所有环境的应用 `sync.status == "OutOfSync"` 列表（app 名/环境/时间）。
2. 路由 `GET /api/v1/dashboard/drift`（登录即可）。
3. 前端：环境健康卡片区加"漂移应用"角标，点击展开列表。
4. 告警：`deploy/prometheus/alerts.yml` 加 `ArgoCDDriftDetected`——基于新指标 `unideploy_argocd_drift_apps`（GetDriftSummary 顺带导出 gauge），>0 持续 30m 触发 warning。

## 禁区

- 不改 dashboard 既有 4 个接口的返回结构（只新增）。
- 不引入新的第三方 metrics/图表库（沿用 prometheus client 与 ECharts）。
- DORA 的 lead time 近似口径必须写在接口响应的 `methodology` 字段与代码注释里，不许静默近似。

## 验收标准

- `curl localhost:8080/metrics` 出现上述全部新指标且 build 维度 pollers 在触发构建后数值变化；
- panic 注入（临时测试 handler）后 inflight 归零；
- dora/drift 集成测试：造数据断言四个数值与漂移列表；前端 vitest 全绿。
