# UniDeploy — 统一云原生交付平台

UniDeploy 在 Jenkins + ArgoCD 之上封装一层自服务交付平台：开发人员通过 Web UI 完成「选择应用 → 选择版本 → 点击部署」，无需理解 Jenkinsfile 与 ArgoCD Application YAML。

## 功能进度

| 阶段 | 内容 | 状态 |
| --- | --- | --- |
| Phase 1 (MVP) | 认证（JWT + OAuth2）、应用管理 CRUD、基础部署、部署历史 | ✅ 完成 |
| Phase 2 | 多环境、ArgoCD 集成、部署/同步/状态轮询、资源树 | ✅ 完成 |
| Phase 2.5 | 回滚 API + 部署历史页、Harbor/DockerHub 镜像 Tag 拉取、ArgoCD Webhook 秒级状态回传 | ✅ 完成 |
| Phase 3.1 | Jenkins 流水线集成：构建触发/状态/日志聚合、Git push 自动构建、流水线控制台 | ✅ 完成 |
| Phase 3.2 | 全局仪表盘：概览统计、7 天趋势、环境健康、活动时间线，默认首页 | ✅ 完成 |
| Phase 3.5 | 极简审批流（48h 超时自动拒绝）+ 钉钉/飞书通知 + 待审批页 | ✅ 完成 |
| Phase 3.6（二期增强） | LDAP 登录与用户自动开通、自定义角色/权限矩阵、企业微信通知、制品库（上传/下载/删除）、华为云 SWR 镜像仓库 | ✅ 完成 |
| Phase 3.3 | 审计日志：30+ 写路由留痕（含失败操作）、登录成败、Pod 终端会话、审计导出自审，CSV 导出流式化 | ✅ 完成 |
| Phase 5.1（资源隔离） | 应用成员归属模型：非成员对应用/部署/流水线/Pod 全接口不可见（统一 404），创建者自动成为 owner，成员管理 API 与前端面板 | ✅ 完成 |
| Phase 5.2（状态机与回滚） | 部署状态机集中（转移表唯一权威）、ArgoCD 终态判定共享常量、回滚改为先落库后外调（杜绝静默回滚）、Jenkins 构建失败详情归档 | ✅ 完成 |
| Phase 5.3（安全加固） | 密钥重加密迁移工具（`cmd/reencrypt`）、前端依赖锁定（npm ci 强制）、registry SSRF 加固（DNS 解析复查+重定向校验+PathEscape）、容器 securityContext 全覆盖 | ✅ 完成 |
| Phase 5.4（运维闭环） | 告警链路闭环（promtool 校验进 CI）、PG 自动备份 CronJob、审计/outbox 保留策略（可配天数）、20+ 业务指标补全（DB 连接池/构建终态/审批等待/磁盘用量） | ✅ 完成 |
| Phase 5.5（数据洞察） | DORA 四指标（部署频率/前置时长/MTTR/变更失败率）、ArgoCD 配置漂移检测与告警 | ✅ 完成 |
| Phase 5.6（架构演进） | 轮询框架抽包（internal/poller）、CI 质量门禁（golangci-lint/gosec/govulncheck/覆盖率）、镜像自动构建（GHCR）、多副本解锁（Redis 票据与限流共享 + K8s leader election） | ✅ 完成 |
| Phase 5.7（平台能力） | 个人 API Token（scope 授权）、多级审批链（any/all 模式）、平台事件总线（出站 Webhook HMAC 签名）、SSE 实时推送替代前端轮询 | ✅ 完成 |
| Phase 5.8（存量接管） | 存量应用自动接管：扫描 Deployment → 反推 values → 渲染一致性验证 → 写入 GitLab 模板仓 → 创建 ArgoCD Application（首次 Sync 无操作），支持批量/重试/回滚；GitLab 仓库配置管理与 4 套通用 Helm 模板 | ✅ 完成 |
| Phase 4 | 灰度/金丝雀发布（对接 Argo Rollouts）、制品晋级（digest 锁定部署）、对象存储后端 | 待开始 |

## 仪表盘（Phase 3.2 + Phase 5.5）

登录后默认进入仪表盘（`/dashboard`），适配大屏投屏：

- **总览卡片行**：应用总数、今日部署/构建（带较昨日增减趋势）、部署/构建成功率（成功数 / 终态数）、近 30 天平均部署耗时
- **近 7 天趋势**（ECharts 折线）：部署与构建数量按天分组，无数据日期补 0
- **DORA 指标卡**：近 30 天部署频率、变更前置时长、MTTR、变更失败率（`GET /api/v1/dashboard/dora`）
- **配置漂移角标**：ArgoCD OutOfSync 应用计数与列表（`GET /api/v1/dashboard/drift`），漂移超 30 分钟触发告警
- **环境健康卡片**：集群状态复用「测试连通」结果（healthy / unhealthy / unknown，持久化于环境记录），Pod 总数与 ArgoCD Degraded 应用数来自实时查询（60s 缓存，避免自动刷新打爆集群），24h 部署数与成功率来自本地记录
- **最近活动时间线**：部署 + 构建 UNION 合并、按时间倒序 20 条，点击跳转对应历史页
- **自动刷新**：默认开启 10s；外部集群调用带 3s 超时与 60s 进程级缓存

聚合实现：全部统计使用 `COUNT + GROUP BY` 单查询完成，活动使用 `UNION ALL` 数据库侧排序取 20 条，无 N+1。

![仪表盘截图占位](docs/images/dashboard.png)

## 技术栈

- **后端**：Go 1.22+ / Gin / GORM / PostgreSQL 15+ / golang-jwt v5 / zap / bcrypt / AES-GCM / go-redis v9 / client-go leader election
- **前端**：React 18 / TypeScript / Vite / Ant Design 5 / Zustand / TanStack Query / Axios / EventSource（SSE）
- **基础设施**：Docker、Kubernetes（backend 双副本 + leader election）、Redis（WS 票据 / 登录限流共享）、GHCR 镜像发布

## 目录结构

```
UniDeploy/
├── backend/                      # Go 后端
│   ├── cmd/server/               # 入口 main.go（装配、优雅退出、leader 任务）
│   ├── cmd/reencrypt/            # 密钥轮换工具（SECRET_ENCRYPT_KEY 迁移，--dry-run）
│   ├── internal/
│   │   ├── argocd/               # ArgoCD API 客户端 + Application YAML 模板 + Webhook
│   │   ├── jenkins/              # Jenkins 客户端 + 构建失败详情 + Webhook
│   │   ├── k8s/                  # client-go：资源树/Pod 日志/exec 终端/网络探测
│   │   ├── registry/             # Harbor/DockerHub/SWR 客户端 + SSRF 防护（DNS 复查）
│   │   ├── notification/         # 钉钉/飞书/企微 + 动态热更
│   │   ├── webhook/              # GitHub/GitLab push 自动构建（HMAC 校验）
│   │   ├── eventbus/             # 平台事件总线：分发/出站 Webhook/SSE 桥/通知桥
│   │   ├── poller/               # 通用轮询框架（部署与构建共用，race 测试锁定）
│   │   ├── leader/               # K8s leader election（后台任务单 leader 执行）
│   │   ├── dashboard/            # 仪表盘 + DORA 四指标 + 漂移检测
│   │   ├── artifact/             # 制品本地存储（对象存储预留扩展点）
│   │   ├── metrics/              # Prometheus 指标定义（20+ 业务指标）
│   │   ├── config/               # 环境变量配置加载
│   │   ├── gitlab/                # GitLab REST 客户端（commits API 原子提交）
│   │   ├── takeover/              # 存量接管核心（扫描/反推/渲染验证/写入/ArgoCD）
│   │   ├── docs/                 # swag 生成的 OpenAPI 文档（提交入库）
│   │   ├── handler/              # HTTP 处理器（含 Swagger 注解、归属校验）
│   │   ├── middleware/           # JWT 认证 / RBAC / 归属守卫 / 审计 / 指标 / WS 票据
│   │   ├── model/                # GORM 模型（含部署状态机/ArgoCD 状态常量）
│   │   ├── repository/           # 数据访问层（CAS 状态原语、SKIP LOCKED）
│   │   ├── router/               # 路由注册（含 /swagger 入口）
│   │   └── service/              # 业务逻辑（部署/审批链/令牌/保留策略/事件发布）
│   ├── pkg/
│   │   ├── crypto/               # 敏感字段 AES-256-GCM 加密
│   │   ├── database/             # PostgreSQL 连接、迁移与连接池指标
│   │   ├── errx/                 # 统一业务错误（错误码）
│   │   ├── jwtx/                 # JWT 签发与校验
│   │   ├── logger/               # zap 结构化日志（request_id/trace 传递）
│   │   ├── response/             # 统一 JSON 响应封装
│   │   └── safego/ rt/           # goroutine recover 封装 / 重试工具
│   ├── migrations/0001~0026      # 全量建表与变更脚本（漂移门禁测试锁定）
│   ├── tests/integration/        # 集成测试（真实 PostgreSQL test_db + 模拟 K8s/ArgoCD/Jenkins）
│   ├── tests/e2e/                # 进程内全链路冒烟（登录→构建→审批→部署→回滚）
│   └── .env.example
├── frontend/                     # React 前端
│   └── src/
│       ├── api/                  # axios 封装、SSE 客户端（sse.ts，替代轮询）
│       ├── components/           # 业务组件（成员面板/审批链/终端/日志）
│       ├── layouts/              # 主布局（侧边栏 + 头部）
│       ├── pages/                # 登录 / 仪表盘 / 应用 / 部署控制台 / 审批 / 制品 / 设置
│       ├── router/               # 路由表
│       ├── stores/               # Zustand 认证状态（sessionStorage）
│       └── types/                # TypeScript 类型
├── deploy/
│   ├── k8s/                      # Kustomize base（backend 2 副本/redis/备份 CronJob/PDB）
│   ├── overlays/                 # dev / prod 环境差异化配置
│   ├── prometheus/               # compose 与 k8s 两套抓取配置 + 告警规则（promtool 校验）
│   ├── alertmanager/             # 告警路由与接收器
│   └── docker-compose.yml        # 一键部署（含 redis 与监控栈）
├── scripts/                       # upload-templates.sh（模板上传）/ db-backup（备份演练）
├── templates-seed/                # 4 套通用 Helm 模板种子（java-springboot/go-generic/node-generic/generic）
└── docs/handoff/                 # 改造任务包文档（AI 会话交接）
```

## 本地开发

### 前置要求

- Go 1.22+
- Node.js 18+
- PostgreSQL 15+（本地实例或容器：`docker run -d --name unideploy-pg -e POSTGRES_USER=unideploy -e POSTGRES_PASSWORD=unideploy -e POSTGRES_DB=unideploy -p 5432:5432 postgres:15`）

### 后端

```bash
cd backend
cp .env.example .env          # 按需修改数据库与 JWT 配置
go run ./cmd/server           # 默认 :8080，首次启动自动建表并创建管理员 admin/admin123
```

验证：`curl http://localhost:8080/healthz`

### 前端

```bash
cd frontend
npm install
npm run dev                   # http://localhost:5173，/api 经 Vite 代理转发到 8080
```

使用 `admin / admin123` 登录（仅开发环境默认值，通过 `INIT_ADMIN_*` 修改）。

### 代码质量

```bash
cd backend  && go vet ./... && gofmt -l . && go test -race ./...
cd frontend && npm run lint && npm test && npm run build
```

CI（GitHub Actions，`.github/workflows/ci.yml`）对前后端分别执行上述门禁，
其中集成测试含「迁移脚本 vs AutoMigrate」schema 漂移比对。

### 测试

- 单元测试：`backend/pkg/jwtx`、`backend/pkg/crypto`、`backend/internal/argocd`（httptest 模拟 ArgoCD Server）
- 集成测试：`backend/tests/integration`，走完整 HTTP 栈（路由 → 中间件 → service → repository）
  - `application_test.go`：创建 → 列表 → 更新 → 权限 → 软删除 → 同名复用 → 审计留存
  - `environment_test.go`：CRUD、RBAC、AES-GCM 加密落库断言、连通性测试（httptest TLS 模拟 K8s API + 模拟 ArgoCD）
  - `deployment_test.go`：发起部署 → ArgoCD Application 创建 → 状态/资源树 → 异步轮询至 success → 终态禁 sync；prod 环境角色限制

```bash
# 准备测试数据库（库名 test_db）
docker run -d -e POSTGRES_USER=unideploy -e POSTGRES_PASSWORD=unideploy -e POSTGRES_DB=test_db -p 5432:5432 postgres:15
cd backend && go test ./tests/integration -v -timeout 300s
# 连不上数据库默认测试失败（防“假绿”）；本地无库想跳过：UNIDEPLOY_SKIP_INTEGRATION=1
# 可用 TEST_DB_URL 指定自定义 DSN
```

## API 文档（Swagger）

后端启动后访问 [http://localhost:8080/swagger/index.html](http://localhost:8080/swagger/index.html)。

- 文档由 [swaggo/swag](https://github.com/swaggo/swag) 从 handler 注解生成，产物在 `backend/internal/docs/` 并随代码提交
- 修改接口后重新生成：`cd backend && swag init -g cmd/server/main.go -o internal/docs --parseDependency --parseInternal`
- 开关：`SWAGGER_ENABLED`（默认 debug/test 模式开启，release 模式关闭）

## 已实现 API

| Method | Path | 说明 | 权限 |
| --- | --- | --- | --- |
| GET | `/healthz` | 健康检查 | 公开 |
| GET | `/api/v1/config` | 前端公共配置（是否启用 SSO） | 公开 |
| POST | `/api/v1/login` | 用户名密码登录，返回 JWT | 公开 |
| GET | `/api/v1/auth/oauth2/login` | 跳转 OAuth2/OIDC（如 Keycloak） | 公开 |
| GET | `/api/v1/auth/oauth2/callback` | OAuth2 回调，携带 token 重定向前端 | 公开 |
| GET | `/api/v1/profile` | 当前用户信息 | 登录 |
| GET | `/api/v1/users` | 用户列表 | admin |
| GET | `/api/v1/applications` | 应用列表（`q`/`page`/`page_size`） | 登录 |
| POST | `/api/v1/applications` | 创建应用 | 登录 |
| GET | `/api/v1/applications/:id` | 应用详情 | 登录 |
| PUT | `/api/v1/applications/:id` | 更新应用 | 登录 |
| DELETE | `/api/v1/applications/:id` | 软删除应用 | admin/ops |
| GET | `/api/v1/applications/:id/images` | 镜像 Tag 列表（Harbor v2 / Docker Hub 实时拉取，按推送时间倒序，`limit` 默认 50） | 登录 |
| GET | `/api/v1/environments` | 环境列表（支持 `is_active` 筛选，不回显密钥） | 登录 |
| POST | `/api/v1/environments` | 创建环境（kubeconfig/Token AES-GCM 加密落库） | admin/ops |
| PUT | `/api/v1/environments/:id` | 更新环境（新密钥重新加密） | admin/ops |
| DELETE | `/api/v1/environments/:id` | 软删除环境 | admin/ops |
| POST | `/api/v1/environments/:id/test-connection` | 测试 K8s（client-go Discovery）与 ArgoCD 连通性 | admin/ops |
| POST | `/api/v1/deployments` | 发起部署（创建/更新 ArgoCD Application + 异步轮询） | 登录（prod 需 ops/admin） |
| GET | `/api/v1/deployments` | 部署历史列表（`application_id`/`environment_id`/`status`/`start_time`/`end_time`/`page`/`page_size`，时间 RFC3339） | 登录 |
| GET | `/api/v1/deployments/:id/status` | 部署状态 + ArgoCD 实时健康/同步 + 资源树 | 登录 |
| GET | `/api/v1/deployments/:id/approval` | 审批详情（状态、审批人、剩余时间） | 登录 |
| POST | `/api/v1/deployments/:id/approval/approve` | 审批通过（自动执行部署）；仅审批人列表内用户 | admin/ops 且为审批人 |
| POST | `/api/v1/deployments/:id/approval/reject` | 审批拒绝（必填原因）；部署记录置为 rejected | admin/ops 且为审批人 |
| POST | `/api/v1/deployments/:id/sync` | 触发 ArgoCD 同步 | 登录（prod 需 ops/admin） |
| POST | `/api/v1/deployments/:id/rollback` | 回滚到该记录的镜像版本（需 `reason`，生成 `rollback_from` 新记录） | 登录（prod 需 ops/admin） |
| POST | `/api/v1/webhooks/argocd` | ArgoCD Webhook（校验 `X-ArgoCD-Webhook-Token`，仅配置 `ARGOCD_WEBHOOK_TOKEN` 时启用） | Webhook Token |
| POST | `/api/v1/applications/:id/pipeline` | 为应用配置 Jenkins 流水线（重复提交即更新） | admin/ops |
| GET | `/api/v1/applications/:id/pipeline` | 获取应用流水线配置 | 登录 |
| POST | `/api/v1/pipelines/:id/build` | 手动触发构建（`parameters` 可覆盖默认参数） | 登录 |
| GET | `/api/v1/pipelines/:id/runs` | 构建历史（分页，支持 `status` 筛选） | 登录 |
| GET | `/api/v1/pipeline-runs` | 聚合构建历史（可按 `pipeline_id`/`status` 筛选） | 登录 |
| GET | `/api/v1/pipeline-runs/:id/status` | 构建状态（进行中时同步刷新 Jenkins 状态） | 登录 |
| GET | `/api/v1/pipeline-runs/:id/logs` | 构建日志增量拉取（`?since=` 传上次返回的 `next` 偏移） | 登录 |
| POST | `/api/v1/webhooks/jenkins` | Jenkins 构建回调（Notification 插件格式，仅配置 `JENKINS_URL` 时启用） | Jenkins |
| POST | `/api/v1/webhooks/git` | GitHub/GitLab push 自动触发构建（HMAC/Token 校验，仅配置 `GIT_WEBHOOK_SECRET` 时启用） | Webhook 签名 |
| GET | `/api/v1/dashboard/overview` | 全局概览：应用总数、今日部署/构建与成功率、较昨日趋势、近 30 天平均耗时 | 登录 |
| GET | `/api/v1/dashboard/activity` | 最近活动（部署+构建 UNION，倒序 20 条，带前端跳转链接） | 登录 |
| GET | `/api/v1/dashboard/environments` | 环境健康摘要（集群状态、Pod 数、24h 部署与成功率、Degraded 应用数） | 登录 |
| GET | `/api/v1/dashboard/trends` | 近 7 天部署/构建趋势（按天分组，无数据补 0） | 登录 |
| GET | `/api/v1/roles` | 角色列表（内置 + 自定义，含权限标识） | `settings:view` |
| POST | `/api/v1/roles` | 新建自定义角色（权限矩阵勾选） | `settings:manage` |
| PUT | `/api/v1/roles/:id` | 更新自定义角色（内置角色不可改） | `settings:manage` |
| DELETE | `/api/v1/roles/:id` | 删除自定义角色（有用户分配时拒绝） | `settings:manage` |
| PUT | `/api/v1/users/:id/roles` | 为用户分配多角色（同步首个角色到 `users.role`） | `users:manage` |
| GET/PUT | `/api/v1/settings/ldap` | 读取/保存 LDAP 配置（`enabled=true` 保存前先做连接校验） | `settings:view` / `settings:manage` |
| POST | `/api/v1/settings/ldap/test`（别名 `/api/v1/ldap/test`） | 测试 LDAP 连接 | `settings:manage` |
| POST | `/api/v1/settings/ldap/sync`（别名 `/api/v1/ldap/sync`） | 同步 LDAP 用户（已存在跳过，缺失创建 developer 账号） | `settings:manage` |
| GET | `/api/v1/settings/ldap/users`（别名 `/api/v1/ldap/users`） | LDAP 用户列表（带平台同步状态） | `settings:view` |
| GET/PUT | `/api/v1/settings/registry-swr` | 读取/保存华为云 SWR 配置（区域/AK/SK/项目 ID，热更新） | `settings:view` / `settings:manage` |
| GET | `/api/v1/artifact-repositories` | 制品仓库列表 | `artifacts:view` |
| POST | `/api/v1/artifact-repositories` | 创建制品仓库（本地文件系统存储，预留 OSS） | `artifacts:upload` |
| DELETE | `/api/v1/artifact-repositories/:id` | 删除仓库及全部制品（含物理文件） | `artifacts:delete` |
| GET | `/api/v1/artifact-repositories/:id/artifacts` | 制品列表（`search` 模糊搜索文件名/版本） | `artifacts:view` |
| POST | `/api/v1/artifact-repositories/:id/artifacts` | multipart 上传制品（`file` 必填；`version`/`application_id` 可选） | `artifacts:upload` |
| GET | `/api/v1/artifacts/:id/download` | 流式下载制品（带 SHA256 响应头） | `artifacts:view` |
| DELETE | `/api/v1/artifacts/:id` | 删除制品记录与物理文件 | `artifacts:delete` |
| GET/POST | `/api/v1/applications/:id/members` | 应用成员列表 / 添加（owner/admin）；非成员对所有应用维度接口统一 404 | 登录（成员可见） |
| DELETE | `/api/v1/applications/:id/members/:userId` | 移除成员（软删，可重新添加恢复） | owner/admin |
| GET/POST/DELETE | `/api/v1/tokens` | 个人 API Token 管理（`unid_` 前缀仅创建时返回一次，scope：`read`/`deploy`，用法见 [docs/api-token-example.md](docs/api-token-example.md)） | 登录 |
| GET | `/api/v1/dashboard/dora?days=30` | DORA 四指标：部署频率、变更前置时长、MTTR、变更失败率 | 登录 |
| GET | `/api/v1/dashboard/drift` | ArgoCD 配置漂移（OutOfSync）应用列表 | 登录 |
| GET | `/api/v1/events/stream` | SSE 实时事件流（部署/构建/审批状态推送，按应用归属过滤，15s 心跳） | 登录 |
| GET | `/api/v1/settings/gitlab/repos` | GitLab 仓库配置列表（Token 不回显） | `settings:view` |
| POST | `/api/v1/settings/gitlab/repos` | 新建 GitLab 仓库配置（Token AES-GCM 加密落库） | `settings:manage` |
| PUT | `/api/v1/settings/gitlab/repos/:id` | 更新 GitLab 仓库配置（新 Token 重新加密） | `settings:manage` |
| DELETE | `/api/v1/settings/gitlab/repos/:id` | 删除 GitLab 仓库配置（软删除） | `settings:manage` |
| POST | `/api/v1/settings/gitlab/repos/:id/test` | 测试 GitLab 仓库连接（校验项目可达 + 分支存在 + Token 权限） | `settings:manage` |
| GET | `/api/v1/takeover/scan?environment_id=` | 扫描环境存量 Deployment（标记可接管/已纳管/被管理与模板匹配） | `environments:view` |
| POST | `/api/v1/takeover/preview` | 预览反推结果（values/Chart.yaml/meta 三件套 + 渲染差异分级，**零写入**） | `deployments:create` |
| POST | `/api/v1/takeover/execute` | 批量接管（后台任务执行完整流水线，支持 auto_sync/overwrite 选项） | `deployments:create` |
| GET | `/api/v1/takeover/tasks` | 接管任务列表（分页） | `deployments:view` |
| GET | `/api/v1/takeover/tasks/:id` | 任务详情（含逐应用条目状态与错误原因） | `deployments:view` |
| POST | `/api/v1/takeover/tasks/:id/retry` | 重试任务中失败的应用（skipped 不重试） | `deployments:create` |
| POST | `/api/v1/takeover/tasks/:id/rollback` | 回滚任务（删 ArgoCD Application + Git 三件套，集群 Deployment 保留） | `deployments:create` |

出站 Webhook：在「系统设置 → 通知」中配置订阅 URL，平台事件（`deployment.*`/`approval.*`/`pipeline.*`）经事件总线投递，带 `X-UniDeploy-Signature`（HMAC-SHA256）签名头，失败自动退避重试。

统一响应格式：

```json
// 成功
{ "code": 0, "message": "success", "data": {}, "timestamp": "2026-08-28T02:57:00Z" }
// 失败
{ "code": 40001, "message": "应用名称不能为空", "timestamp": "2026-08-28T02:57:00Z" }
```

错误码：`40001` 参数错误 / `40101` 未认证 / `40301` 无权限 / `40401` 不存在 / `40901` 冲突（应用名重复）/ `50001` 内部错误 / `50301` 依赖未配置。

## 环境管理与 ArgoCD 集成（Phase 2）

### 环境配置说明

每个环境（dev/test/staging/prod）在平台内登记四类信息：

1. **K8s 集群**：`k8s_cluster_url` + kubeconfig（base64 或直接粘贴 YAML）。kubeconfig 以 AES-256-GCM 加密落库（`SECRET_ENCRYPT_KEY`），任何接口都不回显
2. **ArgoCD 实例**：`argocd_url` + API Token（同样加密存储）
3. **镜像仓库**：`registry_url`（Phase 3 拉取镜像 Tag 使用）
4. **启用状态**：停用的环境不可部署

创建环境后点击「测试连通」：后端使用 client-go `DiscoveryClient` 调用 K8s `/version` 验证集群，调用 ArgoCD `/api/v1/version` 验证实例，返回各自的版本号或错误详情。

> 生产环境请命名为 `prod`——平台对 `developer` 角色禁止部署到 prod（审批流在 Phase 4 提供）。

### ArgoCD 集成原理

```
                 1. 创建/更新 Application（模板渲染 YAML）
┌──────────────┐    2. 触发 Sync（可选手动）      ┌─────────────────┐
│  UniDeploy   │ ─────────────────────────────▶ │  ArgoCD Server   │
│    后端       │ ◀───────────────────────────── │  （按环境配置）    │
└──────┬───────┘    3. 每 5s 轮询健康/同步状态     └────────┬────────┘
       │                 4. 资源树概览（UI 展示）            │ GitOps 同步
       │ 加密存储 kubeconfig / ArgoCD Token                ▼
┌──────┴───────┐                                      K8s 集群
│  PostgreSQL  │                              （dev/test/staging/prod）
└──────────────┘
```

- **Application 命名规则**：`{app_name}-{env_name}`（如 `user-service-prod`），namespace 默认取应用名（`CreateNamespace=true`）
- **清单模板**：`backend/internal/argocd/templates/application.yaml`（Go template，Helm 参数 `image.tag`），修改模板无需改代码
- **客户端封装**：`backend/internal/argocd/client.go` —— CreateApplication / UpdateApplication / SyncApplication / GetApplicationStatus / GetApplicationHistory / RollbackApplication / GetResourceTree / GetVersion
- **状态机**：`pending → running → success/failed/rollback`；Healthy+Synced 判定成功，Degraded 判定失败，10 分钟超时；终态记录写入 `finished_at` 与 `duration_seconds`
- **状态回传双通道**：优先 ArgoCD Webhook（秒级），异步轮询（5s 间隔）作为降级兜底

### 回滚（Phase 2.5）

- 入口：部署历史页对 `success` 记录点「回滚到此版本」，或 `POST /api/v1/deployments/:id/rollback`（必填 `reason`）
- 流程：从 ArgoCD `GetApplicationHistory` 返回的历史中按 Helm 参数 `image.tag` 匹配 `historyID` → 调用 `RollbackApplication` → 目标版本之后部署的成功记录标记为 `rollback` → 创建一条 `rollback_from` 指向该记录的新 `pending` 记录并异步跟踪
- 约束：被回滚记录处于 `pending/running` 时拒绝（409）；prod 环境需 ops/admin
- 前端：回滚成功后列表自动刷新，新记录绿色高亮 30 秒

### 镜像仓库集成（Phase 2.5）

- 应用模型新增 `registry_type`（`harbor` / `dockerhub`）与 `registry_url`（如 `https://harbor.example.com/team`）
- `GET /api/v1/applications/:id/images` 按应用配置调用对应客户端拉取 Tag，按推送时间倒序，默认最多 50 个（`limit` 可调）
  - **Harbor**：v2.0 Artifacts API（`/api/v2.0/projects/{project}/repositories/{repo}/artifacts?with_tag=true`），推送时间取 `push_time`
  - **Docker Hub**：Registry HTTP API v2（token 认证 → tags/list → manifest → config blob 取 `created`），并发拉取详情
- 错误映射：凭证错误 → 401，仓库不存在 → 404，未配置镜像仓库 → 400
- 凭证通过环境变量注入：`REGISTRY_HARBOR_USERNAME` / `REGISTRY_HARBOR_PASSWORD` / `REGISTRY_DOCKERHUB_USERNAME` / `REGISTRY_DOCKERHUB_TOKEN`

### 配置 ArgoCD Webhook（推荐，秒级状态回传）

ArgoCD 状态更新默认由后端每 5 秒轮询获取；配置 Webhook 后，状态变化会实时推送（<2s），轮询保留为 60s 内兜底：

1. 设置环境变量 `ARGOCD_WEBHOOK_TOKEN=<自定义随机串>` 并重启后端（未配置时 Webhook 路由不注册）
2. 在 ArgoCD 侧配置将 Application 状态变化 POST 到 `https://<unideploy-host>/api/v1/webhooks/argocd`：
   - 请求头：`X-ArgoCD-Webhook-Token: <ARGOCD_WEBHOOK_TOKEN 值>`
   - Payload 支持两种形式（JSON）：
     - 事件包装：`{"type": "ApplicationStatusChanged", "application": {"metadata": {"name": "user-service-dev"}, "status": {"health": {"status": "Healthy"}, "sync": {"status": "Synced"}}}}`
     - 直接 Application 对象：`{"metadata": {"name": "user-service-dev"}, "status": {"health": {"status": "Healthy"}, "sync": {"status": "Synced"}}}`
   - 若使用 ArgoCD Notifications 之类的外部组件，按上述结构发送即可
3. 平台侧处理逻辑（`backend/internal/argocd/webhook.go`）：按 Application 名称找到最新 `pending/running` 记录，`Healthy+Synced → success`、`Degraded → failed`，终态同时取消对应异步轮询；非法令牌返回 401

> 说明：ArgoCD 核心内置的 Webhook 只接收 Git 提供方事件（触发 refresh），不对外推送应用状态；状态外推需借助 ArgoCD Notifications（Notification controller + 自定义 trigger/subscription）或轻量转发服务，按上面的 payload 结构 POST 即可。

## Jenkins 流水线集成（Phase 3.1）

将 CI 环节（代码 → 镜像）纳入平台：配置应用关联的 Jenkins Job → 平台/代码提交触发构建 → 状态与日志实时回传 → 构建完成后从部署控制台选择新镜像 Tag 部署，形成完整闭环。

### Jenkins 凭证配置

1. 生成 API Token：Jenkins → 右上角用户 → Security → API Token → **Add new Token**（不要用登录密码）
2. 配置环境变量后重启后端：
   - `JENKINS_URL`：如 `http://jenkins.example.com:8080`（配置后启用流水线功能与回调路由）
   - `JENKINS_USERNAME`：用户名
   - `JENKINS_API_TOKEN`：上一步生成的 Token
3. Jenkins Job 需为**参数化构建**（常用参数：`BRANCH` / `GIT_BRANCH`）；Job 支持文件夹路径，配置时填 `folder/job-name` 即可
4. 安装 **Notification Plugin** 并在 Job 中添加 Webhook（Format: JSON，协议 HTTP）：
   - URL：`https://<unideploy-host>/api/v1/webhooks/jenkins`
   - 平台按 `job.name + build.number` 匹配运行记录：`STARTED → running`，`COMPLETED → success/failed/aborted`

### Git Webhook 自动触发构建

1. 设置 `GIT_WEBHOOK_SECRET=<随机串>` 并重启后端（未配置时路由不注册）
2. 在 GitHub/GitLab 仓库 → Settings → Webhooks 添加：
   - URL：`https://<unideploy-host>/api/v1/webhooks/git`
   - Content type：`application/json`
   - Secret：与 `GIT_WEBHOOK_SECRET` 一致（GitHub 走 `X-Hub-Signature-256` HMAC 校验，GitLab 走 `X-Gitlab-Token`）
   - 触发事件：push
3. 平台按仓库 URL 归一化匹配 Application（`https`/`ssh`/`git@` 均可）；应用的流水线 `auto_trigger=true` 时自动触发 Jenkins 构建，参数注入 `GIT_BRANCH`/`BRANCH` = 推送分支，构建记录触发人标记为 `webhook`

### 状态与日志

- 手动/自动触发均创建 `pending` 运行记录；后端异步轮询 Jenkins（5s 间隔、30 分钟超时），Jenkins 回调先到则实时更新并取消轮询
- 日志查看器每 2s 调用 `GET /api/v1/pipeline-runs/:id/logs?since=<offset>` 增量追加（Jenkins progressiveText 协议）；构建终态后保存日志快照，Jenkins 不可达时仍可回看
- 终态写入 `finished_at` / `duration_seconds`

### 使用流程

1. 应用管理 → 应用详情 → **流水线** Tab → 配置 Jenkins Job 与默认参数、自动触发开关（admin/ops）
2. 「立即构建」可覆盖参数（如指定分支）
3. 侧边栏「流水线构建」聚合页查看所有应用的构建历史与状态
4. 构建成功后到「部署控制台」选择新构建的镜像 Tag 部署（配合镜像仓库集成验证产物存在）

应用详情 → **基本信息 → 编辑应用** 在同一个弹窗维护源码 Git 地址、镜像仓库类型、地址与凭证，以及副本数和资源限制。普通应用和接管应用均提供入口；接管应用允许源码仓库留空，单独配置镜像仓库。仓库保存需要 `applications:edit` 权限和应用访问权限，源码/镜像仓库配置独立于已登记的 GitOps 部署绑定。

## 应用副本数和资源限制（Git YAML）

应用列表和详情从部署配置仓库读取副本数与各容器的 CPU/内存限制。应用详情 → **基本信息 → 编辑应用** 可修改并提交回同一个 YAML；也可在 **部署模板** 中编辑完整 values。统一点击“保存”，只提交实际修改的字段；副本和资源只读时仍可编辑仓库，保存失败时保留输入并明确提示已保存的部分。保存成功后刷新列表及详情，显示 GitLab 提交版本；是否部署到集群取决于 ArgoCD 同步策略。

- **普通应用**：系统设置需有唯一的 `template` 用途 GitLab 仓库，使用其默认分支、`apps/<应用名>/values.yaml` 和 `templates/generic` Chart，命名空间为应用名。源码仓库仍独立用于构建。需先在配置仓库准备对应 values 文件和 Chart；文件不存在或读取失败时显示“读取失败”，不使用数据库中的历史默认值。
- **接管应用**：使用已登记的 GitOps 仓库、分支、values 路径、Chart 和命名空间；回滚后的登记不允许提交。
- values 使用当前模板结构：`app.name` / `app.namespace`、`replicas`、`containers[].name`、`containers[].resources.limits.cpu` / `memory`。未配置限制显示“未限制”，零副本保留为 0。
- 表单只修改副本数和指定容器的限制，保留其他容器、requests、其他资源和 YAML 注释。资源数量必须有效，限制不能低于已有 requests；提交前校验 Helm 渲染和文件版本，版本冲突时保留编辑内容。
- 提交需要应用负责人或管理员身份，以及 `applications:edit` 和 `deployments:create` 权限。要求审批的关联环境保持只读。普通应用信息接口 `PUT /applications/:id` 不再接受副本数和资源限制修改，统一使用带 `last_commit_id` 的 `PUT /applications/:id/deployment-config`。

## 接管存量应用（Phase 5.8）

将集群中已存在的 Deployment（手工 `kubectl apply`、旧脚本或其它工具部署）纳入 UniDeploy + ArgoCD GitOps 管理体系：**扫描 → 预览 → 接管 → 任务跟踪**，全程不改动集群中正在运行的负载。

### 使用流程

1. **扫描**：侧边栏「接管存量应用」→ 选择环境 → 扫描。后端用 client-go 列出该环境全部 Deployment，逐一判定：
   - **可接管**：未被 ArgoCD 纳管（无 Application、无 `app.kubernetes.io/instance` 标签）、无 ownerReferences；
   - **已纳管 / 被管理**：复选框置灰，不可勾选。
   同时按镜像特征匹配模板（`jdk`/`spring` → java-springboot，`node` → node-generic，`go`/`golang` → go-generic，其余 → generic），给出置信度。
2. **预览**：勾选应用后预览反推结果——自动从 Deployment 反推出 `values.yaml`（镜像、副本数、端口、环境变量、资源限额、探针等），生成 `Chart.yaml` 与 `meta.yaml`，并用真实 Helm 渲染与现网 Deployment 做**结构化 diff**，差异分级：
   - `none`（绿）：渲染一致，可放心接管；
   - `minor`（黄）：仅 labels/annotations 差异，可接管；
   - `major`（红）：存在模板无法表达的字段（如 stdin、hostNetwork），接管时自动跳过该应用。
3. **接管**：确认后创建后台任务，逐应用执行完整流水线（见下方原理）；任务页 3s 轮询展示逐应用进度，支持**重试失败应用**与**整批回滚**。

### 三个核心保障

| 保障 | 实现 |
| --- | --- |
| **接管过程零侵入** | 全流程只读集群：扫描/预览只用 client-go 读 Deployment，接管本身不 PATCH/UPDATE 任何集群资源 |
| **不留半成品** | GitLab 三件套（Chart.yaml/values.yaml/meta.yaml）经一次 commits API **原子提交**；任一环节失败即中止且无残留（渲染 major 不写 Git、GitLab 失败不建 ArgoCD Application） |
| **回滚保留业务负载** | 回滚只删 ArgoCD Application 与 Git 三件套目录；集群 Deployment 原样保留，业务无感知 |

### GitLab 配置

接管依赖一个 **GitLab 应用模板仓**（存放 `templates/` 通用模板与 `apps/` 接管产物）：

1. 在 GitLab 创建空仓库（建议 `devops/deploy-templates`），生成 **Project Access Token**（Settings → Access Tokens，勾选 `api` scope，角色 Maintainer）；
2. UniDeploy → 系统设置 → **GitLab 仓库** → 新建：填名称、仓库地址（`https://gitlab.example.com/group/repo.git`）、Token、默认分支，用途选 **模板仓（template）**——接管只读写 purpose=template 的仓库；
3. 保存后点 **测试连接**（校验项目可达、分支存在、Token 权限）。

Token 与 kubeconfig/ArgoCD Token 一样 AES-256-GCM 加密落库，接口不回显。

### 通用模板

仓库根目录 `templates-seed/` 内置 4 套 Helm 模板，经 `scripts/upload-templates.sh` 一次原子提交上传到模板仓 `templates/<模板名>/`：

| 模板 | 适用 | 特征匹配依据 |
| --- | --- | --- |
| `java-springboot` | Spring Boot 应用 | 镜像名含 `jdk`/`java`/`spring`（置信度 0.9） |
| `go-generic` | Go 服务 | 镜像名含 `go`/`golang`（0.8） |
| `node-generic` | Node.js 服务 | 镜像名含 `node`（0.8） |
| `generic` | 其它任意 Deployment | 兜底（0.5） |

自定义模板：任选一套复制后修改 `templates/` 下的 Deployment/Service/Ingress 模板与 `values.yaml` 默认值，保持 values 的键结构（`image`/`replicas`/`ports`/`env` 等）即可被反推结果直接填充。上传方式：

```bash
GITLAB_URL=https://gitlab.example.com \
GITLAB_PROJECT=devops/deploy-templates \
GITLAB_TOKEN=glpat-xxx \
GITLAB_BRANCH=main \
./scripts/upload-templates.sh
```

### 接管流程原理

每个应用的接管按 5 步顺序执行（`backend/internal/service/takeover_service.go`）：

```
扫描(只读 K8s) → 反推 values(只读) → 渲染验证(本地 helm template) → GitLab 写入(commits API 原子提交) → ArgoCD 创建 Application
```

- **为什么预览零写入**：预览 = 反推 + 本地 `helm template` 渲染 + 与现网 Deployment 结构化 diff，全程无任何外部写操作（K8s 只读、GitLab 只拉模板、不建 ArgoCD Application），预览失败/取消不产生任何副作用；
- **为什么首次 Sync 无操作**：ArgoCD Application 的 `sources` 指向模板仓 `templates/<模板>` + `$values/apps/<应用>/values.yaml`，模板与 values 正是**从现网 Deployment 反推并经渲染一致性验证而来**——ArgoCD 用同一 chart + 同一 values 渲染出的 manifests 与集群现状一致。Application 创建时 auto-sync 先关闭，手动触发首次 Sync 确认 Synced/Healthy 且无资源变更后才开启 auto-sync（prune/selfHeal 均 false），业务零扰动；
- **为什么回滚保留 Deployment**：接管从未改过集群资源（保障一），回滚因此只需拆除 GitOps 侧的引用（Application + Git 文件）。若连 Deployment 一起删，业务会中断；保留后集群负载继续由原配置运行，可随时重新接管或改走平台部署。

## 安全设计

- 密码 bcrypt 哈希存储；JWT（HS256）默认 24 小时有效期
- 会话凭证经 **HttpOnly + SameSite=Strict Cookie** 下发（`unideploy_token`），前端 JS 不可读（防 XSS 窃取）；浏览器 WebSocket 走 60 秒一次性 ticket（`GET /api/v1/ws-ticket` 换取），URL 不再携带长期 JWT；CLI/CI 用个人 API Token（`Authorization: Bearer unid_...`，scope 限制可调用的接口集）或 Bearer 头
- **应用成员归属隔离**：非成员对应用详情/部署/回滚/流水线/Pod 日志与终端全链路接口统一返回 404（不泄露存在性）；admin 全局可见；成员变更下一请求即时生效
- 登录限流：账号+IP 双维度，连续 5 次失败锁定 15 分钟；配置 Redis 后多副本共享计数，未配置时降级进程内存；改密/删号后旧 Token 立即失效（token_version 吊销）
- 环境表的 kubeconfig / ArgoCD Token 通过 AES-256-GCM 加密落库（`SECRET_ENCRYPT_KEY`），接口不回显；LDAP Bind 密码、通知 secret、Jenkins Token、华为云 SK 同样加密存储；密钥轮换用 `cmd/reencrypt`（支持 dry-run）
- 镜像仓库客户端 SSRF 防护：端点黑名单 + DNS 解析结果复查（防 rebinding）+ 重定向逐跳校验；仓库名/Tag 全部 PathEscape
- 生产环境 Pod 运维操作（日志/终端/网络探测）**默认全局禁用**，`POD_PROD_OPERATIONS_ENABLED=true` 显式开启；开启后 prod 仍额外要求 `pods:logs` / `pods:exec` 权限；终端会话起止写审计库（不记录键盘输入）
- **审计覆盖**：30+ 写路由（含失败操作）、登录成败、Pod 终端会话、网络探测、审计导出行为本身；敏感字段打码；audit_logs 保留天数可配（默认 180，定时分批清理）
- OAuth2 授权码流程带 state 防 CSRF；JIT 自动开通默认关闭且受邮箱域名白名单约束；所有 Webhook/回调令牌恒时比较，未配置一律 401
- RBAC + 归属双层：功能权限 24 点（`admin` 全量、`developer` 应用读写与开发/测试部署、`ops` 环境管理与删除应用）；资源可见性由应用成员关系决定

## 数据库迁移

- 开发环境：`DB_AUTO_MIGRATE=true` 时 GORM 自动建表
- 生产环境：`DB_AUTO_MIGRATE=false`，使用 `backend/migrations/0001_init.sql` 起的全部幂等脚本（当前 0001~0026，0026 为 takeover_tasks / takeover_items / gitlab_repos）
- 迁移与 GORM 模型有漂移门禁测试（`migration_drift_test`），新增表/字段必须同时补迁移文件

## 部署

> **Ubuntu 24.04 服务器部署完整文档见 [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)**（Docker Compose 一键部署与原生 systemd + Nginx 两种方式，含 HTTPS、备份、升级与安全清单）。最快路径：
>
> ```bash
> git clone <仓库> && cd unideploy/deploy
> cp .env.example .env   # 填入 JWT_SECRET / SECRET_ENCRYPT_KEY / DB_PASSWORD 等
> docker compose up -d --build
> ```

### 容器镜像

本机日常启动使用“启动发布平台.command”，复用已有镜像；修改源码后使用“更新代码并启动.command”。本地更新依次构建后端、前端，降低 Go/Node 同时编译的内存峰值。两个构建目录通过 `.dockerignore` 排除本机依赖、构建产物及环境配置；Go 模块和编译缓存、npm 下载缓存由 BuildKit 保留，后续源码变更可复用。首次启用新缓存仍需下载依赖并完成一次编译。

启动入口会检查数据库就绪以及 HTML 引用的 JS/CSS 是否可加载、类型是否正确，检查通过后打开带刷新参数的页面。Nginx 禁止缓存 HTML，带哈希的 `/assets/` 资源可长期缓存，缺失资源返回 404，避免旧入口页引用已删除 JS 时出现白屏。

```bash
cd backend  && docker build -t unideploy/backend:dev .
cd frontend && docker build -t unideploy/frontend:dev .
```

Docker Hub 不可达时可用国内 mirror 覆盖基础镜像：

```bash
docker build --build-arg GO_IMAGE=docker.1ms.run/library/golang:1.25-alpine -t unideploy/backend:dev backend/
docker build --build-arg NODE_IMAGE=docker.1ms.run/library/node:20-alpine -t unideploy/frontend:dev frontend/
```

### Kubernetes（Kustomize）

```bash
# 1. 替换 deploy/k8s/secrets.yaml 中的 placeholder（生产建议 Sealed Secrets / External Secrets / Vault）
# 2. 按环境渲染（可先 kubectl kustomize 预览）
kubectl apply -k deploy/overlays/dev
kubectl apply -k deploy/overlays/prod
# 或直接应用 base
kubectl apply -k deploy/k8s
```

清单说明：

- `deploy/k8s/`：base —— backend/frontend Deployment（backend 2 副本 + PDB，探针、资源限制、securityContext）、Redis（票据/限流共享）、PostgreSQL StatefulSet（headless Service + PVC + ssl=on，backend 走 `DB_SSLMODE=require`）、每日备份 CronJob（PVC 保留 7 份）、Secret（placeholder）、Ingress（`/api`、`/swagger` 路由到后端，其余到前端）
- `deploy/overlays/dev`：namespace `unideploy-dev`，镜像 tag `dev`（CI main 分支自动构建推送 GHCR），独立域名
- `deploy/overlays/prod`：namespace `unideploy-prod`，backend 2 副本，frontend 2 副本，镜像 tag 按 commit SHA 追溯，独立域名

监控：`deploy/prometheus/` 提供 compose 与 k8s 两套抓取配置（含 `alerting:` 段，告警规则 promtool 校验进 CI）；`deploy/alertmanager/` 为告警路由（receiver 需填入真实 webhook 地址）。内置告警：outbox 积压、部署成功率、ArgoCD 错误率、HTTP 5xx、approved 滞留收敛、Pod 重启、配置漂移。

### 后端多副本架构

backend 支持 **2 副本部署**（prod 默认），职责分离：

- **leader 副本**（K8s Lease 选主，`unideploy-backend-leader`）：部署/构建状态轮询、启动恢复扫描、审批过期扫描、outbox 派发、环境探活、保留策略清理——全部后台任务单 leader 执行；leader 失联 15s 内自动切换
- **全部副本**：无状态服务 HTTP/WS/SSE，票据与登录限流经 Redis 共享
- 未配置 `REDIS_ADDR` / 非 K8s 环境（无 `POD_NAMESPACE`）自动降级单实例模式，行为向后兼容

### GitOps 并发写入防线

多个应用并发写同一 GitOps 配置仓库（values.yaml / 接管三件套）时的保护机制：

- **仓库级互斥锁**：`gitops:lock:<repo_url>`，所有 Git 写入（部署 patch image.tag、values 在线编辑、接管三件套、初始化）串行化。`REDIS_ADDR` 非空时用 Redis 分布式锁（SET NX + Lua 校验 token 释放，TTL 默认 30s，等待上限 10s）；未配置时降级进程内 Mutex——**仅单副本部署安全，多副本部署必须启用 Redis，否则跨副本并发写入不受保护**
- **乐观锁冲突自动重试**：提交携带 `last_commit_id`（GitLab 端校验文件自读取后未被并发修改），冲突（HTTP 400）时基于最新内容重新应用改动重试，指数退避 100/200/400ms，最多 `GITOPS_RETRY_MAX` 次（默认 5）；重试只保留本次声明的改动，不覆盖他人对其余字段的修改
- **冲突不收敛即明确报错**：绝不强制 push / 覆盖他人改动；values 在线编辑的乐观锁冲突仍要求用户重新加载（用户内容基于旧快照，自动重试等价覆盖）

配置（均可选）：

```bash
REDIS_ADDR=localhost:6379      # GitOps 分布式锁 + 票据/限流共享（多副本必配）
REDIS_PASSWORD=                # Redis 密码（可选）
REDIS_DB=0                     # Redis 逻辑库（可选）
GITOPS_RETRY_MAX=5             # 冲突最大提交尝试次数（含首次）
GITOPS_LOCK_TIMEOUT=30s        # 锁 TTL，须大于单次提交耗时，操作更慢需调大
```

## 审批流程与 IM 通知（Phase 3.5 + Phase 5.7）

### 审批流

解决"ops 人肉按钮"与"生产变更无追溯"两个问题：

```
developer 发起 ──▶ 环境开启 require_approval？
                        │
              否 ──▶ 直接部署（原有流程）
              是 ──▶ 记录置为 pending_approval + 创建审批单 ──▶ 通知审批人（钉钉/飞书）
                          │
              审批人批准 ──▶ approved ──▶ 自动执行部署（ArgoCD + 轮询）──▶ 终态通知
              审批人拒绝 ──▶ rejected（记录原因，可追溯）
              48h 未处理 ──▶ expired（部署记录置为 rejected）
```

- **配置**：环境管理 → 编辑环境 → 开启「部署审批」并填写默认审批人（用户名列表），或配置**多级审批链**（JSONB：`[{order, roles/userIds, mode: any|all}]`，`any` 一人通过即进下一步，`all` 全员通过才放行）；开启后 developer 也可对该环境发起部署申请
- **审批权限**：仅当前步骤审批人可批准/拒绝（后端强校验 403）；接口同时要求对应审批权限点；任一步拒绝即整体 rejected，链中超时同单级逻辑
- **审批 API**：`GET /deployments/:id/approval`、`POST .../approval/approve`、`POST .../approval/reject`（必填原因）
- **追溯**：`deployment_approvals`（头表）+ `approval_steps`（步骤表）完整记录每步审批人、决定与原因；部署历史状态新增 pending_approval（紫）/ approved（青）/ rejected（灰）
- **超时**：后端每 10 分钟扫描一次（leader 副本执行），`APPROVAL_EXPIRE_HOURS`（默认 48 小时）内未审批自动过期
- **回滚审批**：`rollback_require_approval` 独立开关（默认关闭，保证故障恢复 MTTR），开启后回滚与部署走同一审批流

### 钉钉 / 飞书 / 企业微信通知

通过群机器人 Webhook 推送三类消息：审批申请（@ 审批人）、审批结果（含审批意见）、部署终态。

1. 钉钉：群设置 → 智能群助手 → 添加「自定义」机器人 → 获取 Webhook（安全设置建议选「加签」）
2. 飞书：群设置 → 群机器人 → 添加「自定义机器人」→ 获取 Webhook（开启签名校验）
3. 企业微信：群设置 → 添加群机器人 → 获取 Webhook；Markdown 消息，审批申请自动 `@审批人`
4. 环境变量配置：

```bash
NOTIFICATION_PROVIDER=dingtalk   # dingtalk / feishu / wecom / none
DINGTALK_WEBHOOK_URL=https://oapi.dingtalk.com/robot/send?access_token=xxx
DINGTALK_SECRET=xxx              # 加签密钥（可选）
FEISHU_WEBHOOK_URL=https://open.feishu.cn/open-apis/bot/v2/hook/xxx
FEISHU_SECRET=xxx
WECOM_WEBHOOK_URL=https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxx
```

> 通知发送失败只记录日志，不影响部署与审批主流程。`@` 提醒依赖钉钉/飞书群成员的用户名/手机号匹配，建议审批人用户名与 IM 昵称保持一致。

### 系统设置（侧边栏「系统设置」分组，admin）

- **通知配置**（`/settings/notifications`）：页面上配置钉钉/飞书/企业微信机器人 Webhook 与加签密钥，存库（`system_settings` 表）并**热更新生效**，无需重启；`enabled` 关闭即静默。环境变量仅作为首次启动的初始值
- **LDAP 配置**（`/settings/ldap`）：服务器地址 / 端口 / TLS / Base DN / Bind DN / 用户搜索 Filter / 同步周期；支持「测试连接」「立即同步用户」「LDAP 用户列表（含同步状态）」；启用后用户可用 LDAP 账号登录，**首次登录自动开通平台账号**（developer 角色，`auth_source=ldap`）
- **角色管理**（`/settings/roles`）：内置 admin/ops/developer 不可改删；自定义角色按 8 模块 22 项权限矩阵勾选（应用/环境/部署/审批/流水线/用户/设置/制品库）；用户管理页支持多角色分配，有效权限 = 显式角色权限并集（未分配则回退 `users.role` 内置映射，60s 缓存）
- **华为云 SWR**（`/settings/swr`）：区域 / AK / SK / 项目 ID；AK/SK 换取 IAM 临时 Token，应用镜像仓库类型选「华为云 SWR」后实时拉取镜像 Tag（创建时间取自 Manifest）
- **GitLab 仓库**（`/settings?tab=gitlab`）：接管功能的模板仓配置（名称/地址/Token/默认分支/用途），Token 加密落库不回显，支持连接测试；详见「接管存量应用」章节
- **用户管理**（`/settings/users`）：邀请用户（生成一次性初始密码）、分配多角色、删除用户（软删除，保留操作人追溯）；角色筛选；全部接口仅 admin，且不允许删除/降级自己

### 制品库（侧边栏「制品管理」）

- 仓库即逻辑分组：创建时指定存储路径（默认与仓库名一致），本地文件系统存储（K8s 部署挂载 PVC），OSS/S3 预留扩展（`credentials` 表）
- 上传：multipart（`file` + 可选 `version`/`application_id` 关联应用），服务端计算 SHA256 落库
- 下载：`/artifacts/:id/download` 流式返回，带 `X-Artifact-Sha256` 头校验完整性
- 应用详情「制品」Tab：展示关联该应用的全部制品并可下载

### 部署运行时详情（部署历史行展开）

部署历史页点击任意记录左侧展开图标，可查看该次部署对应的**实时运行时视图**：

- **资源树**：`GET /api/v1/deployments/:id/resources` 实时返回 Deployment → Pod → Container 层级（client-go 直连目标集群，跳过 ReplicaSet 层），每节点带状态 Tag（Running/Pending/Failed）
- **Pod 事件**：`GET /api/v1/deployments/:id/events`，Warning 事件红色高亮
- **实时日志**：`GET /api/v1/deployments/:id/pod-logs?pod=&container=`（2s 轮询 tail 500 行），支持自动跟随/暂停、滚动到底部、容器切换、复制

构建日志抽屉同样支持自动跟随暂停、滚动到底部与一键复制全部日志。


### 新建应用的 GitOps 自动初始化

在系统设置中配置唯一的部署配置仓库（当前为 `https://gitlab.bitv-ex.com/devops/gitops-configs.git`，分支 `master`），仓库需包含 `templates/generic` 通用 Helm Chart，访问令牌需有仓库读取和提交权限。

- 新建应用自动创建 `apps/<应用名>/values.yaml`，初始化应用名、命名空间、镜像仓库、副本数及资源限制；源码 Git 地址继续用于构建。
- 已有且名称、命名空间兼容的 values 文件直接复用，不覆盖。初始化失败时回滚平台应用及 owner；可修复配置后重试。Git 提交已成功而数据库提交失败时保留该文件，供重试复用。
- 新应用持久化 GitOps 仓库、分支、Chart 和 values 路径；更改系统默认仓库不会改变已有绑定。已初始化应用不支持直接改名。
- 发起部署（审批环境须先通过审批）后自动创建或更新 `<应用名>-<环境名>` ArgoCD Application，加载通用 Chart 和对应 values，仅覆盖本次镜像 Tag。副本数及资源限制以 Git YAML 为准。原有接管及未绑定 GitOps 的历史应用沿用原部署流程。
- 删除应用默认只删除平台记录。勾选“同时删除对应 ArgoCD 应用”后，通过 `cascade=false` 移除对应 ArgoCD Application，保留集群工作负载及 GitOps 文件；清理失败则保留平台记录以便重试。

升级数据库：执行 `backend/migrations/0031_application_gitops.sql`；本地 Compose 的 `DB_AUTO_MIGRATE=true` 会自动增加此字段。
