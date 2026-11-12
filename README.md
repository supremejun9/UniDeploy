# UniDeploy — 统一云原生交付平台

UniDeploy 在 Jenkins + ArgoCD 之上封装一层自服务交付平台：开发人员通过 Web UI 完成「选择应用 → 选择版本 → 点击部署」，无需理解 Jenkinsfile 与 ArgoCD Application YAML。平台负责凭证加密、权限隔离、审批流、状态轮询、通知与审计，GitOps 的复杂度留在平台侧。

## 核心能力

| 能力 | 说明 |
| --- | --- |
| 应用部署 | 选择应用与镜像 Tag 一键部署；ArgoCD Application 自动创建/更新，部署状态 5s 轮询 + SSE 秒级回传，资源树 / Pod 日志 / Web 终端原位排查 |
| 流水线构建 | 支持 Jenkins 与原生构建双引擎（应用流水线配置自由切换）：手动触发 / Git push 自动构建（HMAC 校验）、构建状态与日志聚合、失败详情归档 |
| 发布记录 | 部署历史与构建记录聚合为「发布记录」页：多维筛选、分页、回滚（先落库后外调，生成 rollback_from 新记录） |
| 多环境管理 | dev/test/staging/prod 多集群登记（kubeconfig / ArgoCD Token AES-256-GCM 加密落库），连通性测试，生产环境角色限制 |
| 审批流 | 单级 / 多级审批链（any/all 模式）、48h 超时自动过期、回滚可独立要求审批；钉钉 / 飞书 / 企业微信通知 |
| 仪表盘与 DORA | 总览统计、7 天趋势、环境健康、活动时间线；DORA 四指标（部署频率 / 前置时长 / MTTR / 变更失败率）、ArgoCD 配置漂移检测与告警 |
| 存量应用接管 | 扫描集群存量 Deployment → 反推 values → Helm 渲染一致性验证 → GitLab 原子写入 → ArgoCD 纳管，全程零侵入集群，支持批量 / 重试 / 回滚 |
| 制品管理 | 制品仓库上传 / 下载 / 检索，SHA256 校验，权限点隔离 |
| 安全与合规 | RBAC（24 权限点）+ 应用成员归属双层隔离、登录限流、审计日志（30+ 写路由留痕）、个人 API Token、密钥轮换工具 |
| 平台事件 | 事件总线驱动：SSE 实时推送、出站 Webhook（HMAC-SHA256 签名）、通知 outbox（失败退避重试） |

## 页面导览

登录后侧边栏：**仪表盘**（默认首页）· **应用管理** · **部署控制台** · **发布记录** · **待审批** · **制品管理** · **环境管理** · **系统设置**（通知 / LDAP / Jenkins / 镜像凭证 / GitLab 仓库 / 角色管理 / 用户管理 / 接管存量应用，按权限显隐）。

## 架构总览

```
Web UI (React)
   │  HTTPS
   ▼
Frontend Nginx ──/api 反代──▶ Backend (Go, 可 2 副本)
                                │            │
                    ┌───────────┤            ├── PostgreSQL 15（数据）
                    │           │            └── Redis（票据/限流/GitOps 锁，多副本必配）
          ┌─────────┼─────────┬───────────┐
          ▼         ▼         ▼           ▼
       ArgoCD    Jenkins    K8s API    GitLab / Harbor / SWR
      (部署/GitOps) (构建)  (Pod/日志/终端)  (模板仓/镜像)
```

- **leader 副本**（K8s Lease 选主）：部署/构建状态轮询、审批过期扫描、outbox 派发、保留策略清理等后台任务单 leader 执行
- **全部副本**：无状态 HTTP / WS / SSE 服务；未配置 Redis 或非 K8s 环境自动降级单实例
- 详细架构与设计文档见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)，PlantUML 源图见 [架构图/](架构图/)

## 快速开始

### macOS 本地一键启动（开发/演示）

```bash
./deploy/start-local.sh   # 检测/拉起 Docker，构建前后端，compose up，就绪后自动开浏览器
./deploy/check-frontend.sh   # 页面资源与代理连通性自检
```

### Docker Compose 部署（推荐）

```bash
git clone <仓库> && cd UniDeploy/deploy
cp .env.example .env   # 填入 JWT_SECRET / SECRET_ENCRYPT_KEY / DB_PASSWORD 等
docker compose up -d --build
```

完整生产部署（Ubuntu 24.04 Compose / 原生 systemd+ Nginx / K8s Kustomize / HTTPS / 备份 / 告警验证）见 **[docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)**。

### 本地开发

前置要求：Go 1.25+、Node.js 20+、PostgreSQL 15+。

```bash
# 后端
cd backend
cp .env.example .env          # 按需修改数据库与 JWT 配置
go run ./cmd/server           # 默认 :8080，首次启动自动建表并创建管理员 admin/admin123
curl http://localhost:8080/healthz

# 前端
cd frontend
npm install
npm run dev                   # http://localhost:5173，/api 经 Vite 代理转发到 8080
```

使用 `admin / admin123` 登录（仅开发环境默认值，通过 `INIT_ADMIN_*` 修改）。

## 技术栈

- **后端**：Go 1.25 / Gin / GORM / PostgreSQL 15+ / golang-jwt v5 / zap / go-redis v9 / client-go（含 leader election）/ Prometheus client
- **前端**：React 18 / TypeScript 5 / Vite 5 / Ant Design 5 / Zustand / TanStack Query / React Router 6（路由懒加载 + vendor 分包）/ ECharts / xterm.js / EventSource（SSE）
- **基础设施**：Docker、Kubernetes（backend 双副本 + leader election + PDB）、Redis、GHCR 镜像发布、Prometheus + Alertmanager

## 目录结构

```
UniDeploy/
├── backend/                      # Go 后端
│   ├── cmd/server/               # 入口 main.go（装配、优雅退出、leader 任务）
│   ├── cmd/reencrypt/            # 密钥轮换工具（SECRET_ENCRYPT_KEY 迁移，支持 --dry-run）
│   ├── internal/                 # 业务实现（argocd/jenkins/k8s/registry/gitlab/takeover/
│   │                             #   eventbus/poller/leader/dashboard/handler/service/
│   │                             #   repository/model/router/middleware/metrics 等）
│   ├── pkg/                      # 通用库（crypto/database/errx/jwtx/logger/response/rt）
│   ├── migrations/0001~0038      # 全量建表与变更脚本（幂等；0033+ 为 CONCURRENTLY 索引，漂移门禁测试锁定）
│   └── tests/                    # integration（真实 PG + 模拟 K8s/ArgoCD/Jenkins）/ e2e 冒烟
├── frontend/                     # React 前端（Vite 构建，src/{api,components,pages,router,stores,types}）
├── deploy/                       # 部署全套
│   ├── docker-compose.yml        # 生产 Compose（PG + Redis + backend + frontend + 监控栈）
│   ├── compose.local.yml         # 本地模式覆盖（配合 start-local.sh）
│   ├── start-local.sh            # macOS 一键启动
│   ├── k8s/                      # Kustomize base（backend 2 副本/PDB/Redis/PG StatefulSet/备份 CronJob）
│   ├── overlays/{dev,prod}       # 环境差异化配置（CI 注入 GHCR 镜像 tag）
│   ├── prometheus/ alertmanager/ # 抓取配置 + 告警规则（promtool 校验进 CI）
│   └── macos/                    # launchd 集群路由刷新
├── scripts/                      # upload-templates.sh / gen-templates.sh / db-backup（备份演练）
├── templates-seed/               # 4 套 Helm 模板种子（java-springboot/go-generic/node-generic/generic）
├── docs/                         # 产品与运维文档（见下方索引）
└── 架构图/                        # PlantUML 源图（整体架构/部署高可用/ER/审批状态机/时序图）
```

## 文档索引

| 文档 | 内容 |
| --- | --- |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | 架构设计：接管链路、环境模型、部署状态机、GitOps 并发防线 |
| [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) | 部署文档：Compose / 原生 systemd / K8s、HTTPS、备份恢复、告警验证、安全清单 |
| [docs/USER_GUIDE.md](docs/USER_GUIDE.md) | 用户手册：页面操作指引 |
| [docs/TAKEOVER_OPERATIONS.md](docs/TAKEOVER_OPERATIONS.md) | 存量接管运维手册 |
| [docs/TAKEOVER_GO_LIVE_CHECKLIST.md](docs/TAKEOVER_GO_LIVE_CHECKLIST.md) | 接管上线检查清单 |
| [docs/takeover-manual-verification.md](docs/takeover-manual-verification.md) | 接管手动验证手册 |
| [docs/api-token-example.md](docs/api-token-example.md) | 个人 API Token 调用示例 |
| [docs/application-template-values.md](docs/application-template-values.md) | 部署模板 values 编辑说明 |
| [CHANGELOG.md](CHANGELOG.md) | 版本变更记录 |
| [backend/internal/docs/](backend/internal/docs/) | Swagger 生成的 OpenAPI 规范（随代码提交） |

## API

后端启动后访问 Swagger UI：[http://localhost:8080/swagger/index.html](http://localhost:8080/swagger/index.html)（`APP_MODE=release` 时自动关闭）。接口由 swag 从 handler 注解生成，修改接口后重新生成：

```bash
cd backend && swag init -g cmd/server/main.go -o internal/docs --parseDependency --parseInternal
```

统一响应格式：

```json
{ "code": 0, "message": "success", "data": {}, "timestamp": "2026-10-11T12:00:00Z" }
```

错误码：`40001` 参数错误 / `40101` 未认证 / `40301` 无权限 / `40401` 不存在 / `40901` 冲突 / `50001` 内部错误 / `50301` 依赖未配置。

认证方式：浏览器走 HttpOnly Cookie（登录签发 JWT）；CLI/CI 用个人 API Token（`Authorization: Bearer unid_...`，scope：`read` / `deploy`）；WebSocket/SSE 走 60 秒一次性票据（`GET /api/v1/ws-ticket`）。

核心端点速览（完整清单见 Swagger）：

| 分组 | 代表端点 |
| --- | --- |
| 认证 | `POST /api/v1/login`、`/api/v1/auth/oauth2/*`、`GET /api/v1/ws-ticket` |
| 应用 | `GET|POST /api/v1/applications`、`GET|PUT|DELETE /api/v1/applications/:id`、`GET .../images` |
| 部署 | `POST /api/v1/deployments`、`GET .../:id/status`、`POST .../:id/{sync,rollback}` |
| 审批 | `GET .../:id/approval`、`POST .../approval/{approve,reject}` |
| 流水线 | `POST /api/v1/pipelines/:id/build`、`GET /api/v1/pipeline-runs/:id/{status,logs}` |
| 仪表盘 | `GET /api/v1/dashboard/{overview,trends,environments,activity,dora,drift}` |
| 接管 | `GET /api/v1/takeover/scan`、`POST /api/v1/takeover/{preview,execute}`、任务重试/回滚 |
| 制品 | `GET|POST /api/v1/artifact-repositories`、上传/下载/删除制品 |
| 管理 | 用户 / 角色 / LDAP / 通知 / 凭证 / GitLab 仓库 / API Token |
| 事件 | `GET /api/v1/events/stream`（SSE）、出站 Webhook（HMAC 签名） |
| Webhook | `POST /api/v1/webhooks/{argocd,jenkins,git}` |

## 安全设计

- 密码 bcrypt 哈希；JWT（HS256）默认 24h，经 HttpOnly + SameSite=Strict Cookie 下发；改密/删号后旧 Token 立即失效（token_version 吊销）
- 敏感字段（kubeconfig / ArgoCD Token / LDAP 密码 / 通知 secret / Jenkins Token / 华为云 SK）AES-256-GCM 加密落库，接口不回显；密钥轮换用 `cmd/reencrypt`（支持 dry-run，单事务回写）
- RBAC（24 权限点）+ 应用成员归属双层：非成员对应用维度全链路接口统一 404（不泄露存在性）
- 登录限流：账号 + IP 双维度，5 次失败锁 15 分钟；配置 Redis 后多副本共享
- 镜像仓库客户端 SSRF 防护：端点黑名单 + DNS 解析复查（防 rebinding）+ 重定向逐跳校验
- 生产环境 Pod 运维操作（日志/终端/网络探测）默认全局禁用（`POD_PROD_OPERATIONS_ENABLED=true` 开启）
- 审计覆盖 30+ 写路由（含失败操作）、登录成败、Pod 终端会话与审计导出行为本身；保留天数可配
- 所有 Webhook / 回调令牌恒时比较，未配置一律 401；OAuth2 state 防 CSRF

## 测试与质量

```bash
# 后端
cd backend && go vet ./... && gofmt -l . && go test -race ./...

# 前端
cd frontend && npm run lint && npm test && npm run build
```

- 集成测试（`backend/tests/integration`）走完整 HTTP 栈，需 PostgreSQL `test_db`：
  `TEST_DB_URL="host=127.0.0.1 port=5432 user=unideploy password=unideploy dbname=test_db sslmode=disable" go test ./tests/integration`
  （连不上即失败防"假绿"；本地跳过设 `UNIDEPLOY_SKIP_INTEGRATION=1`）
- schema 漂移门禁：同一模型分别跑 SQL 迁移与 GORM AutoMigrate，逐表比对，漂移即 CI 失败
- e2e 冒烟（`backend/tests/e2e`）：进程内全链路 登录 → 构建 → 审批 → 部署 → 回滚
- 前端：Vitest 单测 + Playwright 冒烟（`frontend/e2e`）
- CI（`.github/workflows/ci.yml`）：gofmt / golangci-lint / go vet / govulncheck / `-race` 测试 / 漂移比对 / 覆盖率门禁 / promtool 与 kubeconform 配置扫描 / 前端 lint+test+build；`main` 分支全绿后自动构建并推送 GHCR 镜像

## 数据库迁移

- 开发、compose、生产统一使用内嵌 SQL 迁移：默认 `DB_AUTO_MIGRATE=false`、`DB_MIGRATE_ENABLED=true`，启动时按 `schema_migrations` 只执行未应用版本；多副本启动由数据库 advisory lock 串行化
- `DB_AUTO_MIGRATE=true` 会拒绝启动；GORM AutoMigrate 仅供测试建库与模型漂移比对。仅当 schema 由外部流程管理时，才显式设置 `DB_MIGRATE_ENABLED=false`
- 无版本表的存量库首次接管会重放全部历史 SQL，包括数据回填；升级前备份并在数据库副本演练，详见部署文档「数据库迁移」
- 新增表/字段必须同时补迁移文件，漂移门禁测试与 CI 会拦截不同步的改动

## 在途记录清理策略

- 部署记录停留在 pending/running/approved 超过 `DEPLOYMENT_STALE_THRESHOLD_DAYS`（默认 7 天，0=关闭）即视为悬挂：进程多次重启后轮询跟踪已丢失，记录会永久占用「同应用同环境仅一条在途」互斥索引，导致该应用该环境无法再发起部署
- leader 后台扫描器每 1 小时执行一轮（`deployment.staleActiveCleaner`）：超期记录强制收敛为 failed（条件写，与并发轮询/Webhook 先到者生效）、落 finished_at，并经 `deployment.failed` 事件发送终态通知（钉钉/飞书/Webhook/SSE 与正常终态同链路）
- 超期基准取 `COALESCE(started_at, created_at)`：`started_at` 仅在真正开始执行后写入，审批中/待执行的记录按创建时间兜底判定
- pending_approval 不在此清理范围：审批单由审批超时扫描（`APPROVAL_EXPIRE_HOURS`）按审批时限收敛
- 该机制释放存量在途记录对 `git_ops_image` 轮询匹配字段的依赖（部署链路统一化第二步 C），新部署已不再写该字段

## 路线图

- 灰度/金丝雀发布（对接 Argo Rollouts）
- 制品晋级（digest 锁定部署）
- 对象存储制品后端
