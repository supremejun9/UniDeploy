# 任务包 07：架构重构与 CI 门禁（R10+R14+R12+R26）

## 目标

1. 轮询框架去重（deployment/pipeline 两份逐行复制约 200 行）；2. 制品/审计查询分页；3. CI 加质量门禁；4. CI 构建镜像（自举）。

## 前置

任务包 02 已完成（状态机已集中，本包不碰状态语义）。

## 任务

### R10 抽 poller 框架包

1. 新建 `backend/internal/poller/poller.go`：把 deployment_service.go 与 pipeline_service.go 中成对的 pollHandle/pollMu/pollCancels/pollWG/pollLifecycle、StartPolling/StopPolling/DrainPollers 泛化为：

```go
type Manager struct{ /* 泛型 key */ }
func NewManager[T comparable]() *Manager[T]
func (m *Manager[T]) Start(key T, timeout time.Duration, fn func(ctx context.Context) error)
func (m *Manager[T]) Stop(key T)
func (m *Manager[T]) Drain(ctx context.Context)
func (m *Manager[T]) ActiveCount() int
```

保留现语义：重复 Start 先 cancel 旧句柄；Drain 支持 ctx 超时；ActiveCount 对接 `unideploy_active_pollers`。
2. 两个 service 改用 Manager，删除各自的复制实现；两份 poll race 测试合并为 `backend/internal/poller/poller_test.go`（原 race 场景全保留，加 -race 下并发 Start/Drain 用例）。
3. pipeline 状态映射 `syncFromCI` 与 Jenkins `BuildStatusRunning` 大小写两套命名：在 `pipeline_provider.go` 定义单一映射表函数 `NormalizeCIStatus(string) PipelineRunStatus`，switch 硬编码收拢于此。

### R14 分页与上限

1. `artifact_repository.go` List/ListArtifacts 加分页（page/page_size，默认 20 上限 100，返回 total）；artifact_service 与 handler 透传；前端 `frontend/src/pages/Artifacts.tsx` 与 `ApplicationArtifacts.tsx` 改 AntD 分页表格。
2. 通用 clamp：各 repository List 的 page 参数统一 `if page < 1 {page=1}; if page > 10000 {page=10000}`（新建小工具函数放 `pkg/` 或 repository 包内，多处复用）。
3. audit Export（audit_handler.go 导出接口）改流式：`csv.Writer` + 按批（500 条）游标查询写响应，不再一次性载入 10 万行。

### R12 CI 门禁（.github/workflows/ci.yml）

1. backend job 增：`golangci-lint-action`（配置 .golangci.yml：启用 errcheck、govet、staticcheck、gosec，新规则只对增量生效可用 `--new-from-rev` 起步，避免存量告警阻塞）、`govulncheck ./...`（高危阻断）、覆盖率：`go test -race -coverprofile=coverage.out ./internal/...` + `go tool cover -func` 解析 total，阈值 55% 起步（写在 step 里，注释"随测试补齐逐步上调"）。
2. 新增 config-scan job：`promtool check config/rules`（docker run prom/prometheus）、`kubectl apply --dry-run=client`（需 kind 或 kubeconform，选 kubeconform 二进制轻量接入）校验 deploy/k8s 与 deploy/overlays。
3. 前端 job 增：`npm audit --omit=dev`（报告不阻断）。

### R26 CI 自举

1. ci.yml 新增 build-images job（依赖 test 全绿、仅 main 分支触发）：docker 构建 backend/frontend 镜像，tag 规则 `ghcr.io/<org>/unideploy-{backend|frontend}:${{ github.sha }}` + main 别名，推送到 GHCR（`permissions: packages: write`）。
2. `deploy/k8s/backend-deployment.yaml` 与 frontend-deployment.yaml 的 image 改为 `ghcr.io/<org>/unideploy-backend:IMAGE_TAG_PLACEHOLDER`，并在 kustomization overlays 中用 `images:` 字段替换 tag（dev 用 main 别名，prod 用 sha）——手工改 tag 的旧流程作废，`docs/DEPLOYMENT.md` 同步。

## 禁区

- 不改轮询的业务逻辑（间隔 5s、超时 10min/30min 原样）。
- 不在本包引入 Redis/单飞缓存（R19 属阶段 3）。
- golangci-lint 不开启需大改代码的 linter（如 wrapcheck、gomoddirectives）。

## 验收标准

- `grep -c pollMu backend/internal/service` 归零（实现全部迁入 poller 包）；
- `go test -race ./internal/poller/... ./internal/service/...` 与全部集成测试绿；
- 制品分页接口在 105 条数据下 page=6&size=20 返回 5 条+total=105（集成测试覆盖）；
- CI 推 main 后三个 job 全绿，GHCR 出现带 sha tag 的镜像。
