# Contributing to UniDeploy

> 面向平台开发者。覆盖：环境搭建、测试约定、迁移规范、代码与提交规范、文档规范。架构见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)，设计规范见 [frontend/DESIGN.md](frontend/DESIGN.md)。

## 1. 开发环境

- Go 1.25+ / Node 20+ / PostgreSQL 15（本机 5432）。
- 后端：`cd backend && cp .env.example .env && go run ./cmd/server`（默认 :8080，dev 模式自动建管理员）。
- 前端：`cd frontend && npm install && npm run dev`（:5173，/api 代理到 8080）。
- 一键演示：`./deploy/start-local.sh`。

## 2. 测试约定（重要）

- **测试库隔离**：`backend/internal/testdb` 为每测试包分配独立 schema（`ut_<pkg>`），进程首次 Open 时持 advisory lock 执行 `DROP/CREATE SCHEMA` 后迁移。新测试包直接 `testdb.Open("ut_<pkg>", database.AutoMigrate)`——**不要**自建共享 `test_db` 数据或 TRUNCATE 清场。
- 迁移失败（`testdb.MigrateError`）判致命；库不可达才 skip（防止「假绿」）。
- 默认并行跑：`go test ./...`（不需要 `-p 1`）；引擎/租约相关改动跑 `go test -race ./...`。
- e2e：`go test -tags=e2e ./tests/e2e`；前端 `npm test`（Vitest，551 例 + 覆盖率门禁）；前端 e2e Playwright `npm run test:e2e`。
- 偶发 flaky：先隔离复跑定位，再修根因；不得通过加 sleep 掩盖。

## 3. 数据库迁移规范

- 文件 `backend/migrations/NNNN_描述.sql`，版本号递增，只增不删，**严禁修改已发布的历史迁移**；语句必须幂等（`IF NOT EXISTS` / `IF EXISTS`）。
- 含 `CREATE INDEX CONCURRENTLY` 的迁移不能进事务块（执行器自动识别，保持单语句简单结构）。
- 新增表/字段必须同步 GORM 模型——漂移门禁测试（`migration_drift_test`）与 CI 强制比对。
- 版本号空洞（如 0050）允许：跳号不改历史。

## 4. 代码规范

- 后端：`gofmt` / `golangci-lint` / `go vet` / `govulncheck` 全过；错误处理遵循 `pkg/errx`；出站外呼一律走 `netguard`（禁止裸 http.Client 外发）。
- 前端：`eslint` 0 错误；样式值引用 `theme/tokens.ts`，禁止散落硬编码色值（见 [frontend/DESIGN.md](frontend/DESIGN.md)）。
- 多副本安全：任何写路径假设双副本并发——状态迁移用 CAS、跨副本资源用租约/fencing、事件投递按 id 幂等。
- 密钥与凭证：敏感字段 AES-256-GCM 加密落库（`crypto`），接口不回显；日志/审计不落明文。

## 5. 提交规范

格式：`type(scope): 中文描述`（现有历史一致）。type：`feat` / `fix` / `docs` / `test` / `ci` / `refactor` / `perf`。

- 行为代码与配置/文档改动分开提交，保证行为改动可单独 revert。
- 提交前跑：后端 `go vet ./... && go test ./...`；前端 `npm run lint && npm test`；涉及清单改动加 `kubectl kustomize`/kubeconform 校验。
- 提交信息写「为什么」，不止「改了什么」。

## 6. 文档规范

- 改行为必须同步对应文档（README / DEPLOYMENT / ARCHITECTURE / USER_GUIDE 之一），CHANGELOG 的 Unreleased 补一条。
- 新增/修改 mermaid 图必须过语法门禁：`node validate_mermaid.cjs <file.md>`（mermaid@8.8.3 + jsdom）。
- 做完的演练/计划记录移入 `docs/archive/` 并更新其索引；活跃文档不堆历史过程。

## 7. CI 门禁（.github/workflows/ci.yml）

backend（fmt/lint/vet/vulncheck/trivy/`-race` 并行测试/漂移比对）→ frontend（lint/tsc/vitest+coverage/build）→ e2e（发布门禁）→ config-scan（kubeconform -strict 全 overlay + 负向样例 / promtool / 备份脚本回归）→ build-images（`main` 且 e2e 通过才构建推送 GHCR）。

PR 与非 `main` 分支只跑检查不发布。
