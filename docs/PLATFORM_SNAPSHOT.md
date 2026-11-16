# UniDeploy 平台全景快照

> **快照版本**：v1.0（基于 2026-10-16 代码库状态）
> **生成时间**：2026-10-16
> **生成方式**：从代码库反向扫描（不依赖任何对话历史），逐文件核对路由/迁移/指标/测试/部署清单
> **扫描范围**：后端 175 个 Go 文件（41,673 行）/ 前端 104 个 TS/TSX 文件（16,416 行）/ 38 个迁移 / 131 个 API 端点 / 24 个指标
> **下次更新**：重大功能变更后重新扫描（见文末「文档维护说明」）

## 目录

1. [平台规模总览](#一平台规模总览)
2. [项目结构](#二项目结构)
3. [模块清单](#三模块清单)
4. [功能清单](#四功能清单)
5. [API 全量清单](#五api-全量清单)
6. [数据库表清单](#六数据库表清单)
7. [前端页面清单](#七前端页面清单)
8. [集成能力清单](#八集成能力清单)
9. [可观测能力清单](#九可观测能力清单)
10. [测试覆盖清单](#十测试覆盖清单)
11. [部署清单](#十一部署清单)
12. [标注汇总（📌⚠️🐛）](#十二标注汇总)

13. [生产就绪评估](#十三生产就绪评估)
14. [上生产前必做（P0）](#十四上生产前必做p0)

---

## 一、平台规模总览

| 项目 | 数量 |
|:---|:---|
| 后端 Go 文件（非测试） | **175 个，41,673 行** |
| 后端测试 | 65 单测文件（328 函数）+ 52 集成文件（139 函数）+ 1 e2e = **118 文件 / 468 函数** |
| 压测脚本 | k6 3 个（login / list / deployment-poll） |
| 前端 TS/TSX（非测试） | **104 个，16,416 行** |
| 前端测试 | 45 文件 / 205 用例 + Playwright e2e 1 |
| API 端点 | **131**（126 常驻 + 4 条件注册 + 1 fail-closed；另 healthz/readyz/metrics/swagger 基础端点） |
| 数据库表 | **19**（18 业务 + 1 预留） |
| 数据库迁移 | **38 个**（0001~0038，0028/0029 重号 🐛） |
| 前端页面 | **14 路由页**（11 认证后 + 3 公共）+ 19 聚合内嵌页面级组件 |
| 前端组件 | 40（16 有测试） |
| 后端权限点 | 24（RBAC） |
| Prometheus 指标 | 24（业务 21 + HTTP 3）；告警规则 9 条 |
| 文档 | docs/ 11 篇 + README + CHANGELOG + 架构图 7 张 + 附 README 3（prometheus/k6/db-backup） |
| CI | 1 workflow（lint/vet/test/-race 集成/e2e/前端/配置扫描/GHCR 构建推送） |

---

## 二、项目结构

```text
UniDeploy/
├── backend/
│   ├── cmd/
│   │   ├── server/          # 主服务入口（main.go 467 行 + leader_tasks.go 332 行）
│   │   ├── artifact-migrate/ # 📌 制品存储 local→S3 迁移工具（DB 记录为对账锚点，dry-run/verify-only）
│   │   └── reencrypt/       # 📌 密钥轮换工具（67 行）
│   ├── internal/            # 24 个业务包（见「三、模块清单」）
│   ├── pkg/                 # 8 个基础工具包（crypto/database/errx/jwtx/logger/response/rt/safego）
│   ├── migrations/          # 49 个 SQL 迁移（0001~0049）
│   └── tests/               # e2e 1 + integration 52 + k6 压测脚本 7（含造数 setup/）
├── frontend/
│   ├── src/                 # api/auth/components/layouts/pages/router/stores/test/theme/types/utils
│   ├── e2e/                 # Playwright 冒烟（smoke.spec.ts）
│   └── dist/                # 构建产物
├── deploy/
│   ├── k8s/                 # Kustomize base：11 个清单（backend/frontend/PG/Redis/Ingress/RBAC/备份 CronJob/PDB）
│   ├── overlays/            # dev / prod 差异化
│   ├── prometheus/ alertmanager/  # 监控与告警
│   └── macos/               # 📌 macOS 本地一键启动形态
├── docs/                    # 11 篇文档（ARCHITECTURE/DEPLOYMENT/USER_GUIDE/TROUBLESHOOTING/接管 SOP 等）
├── scripts/                 # gen-templates.sh / upload-templates.sh / db-backup（备份/恢复/验证演练）
├── templates-seed/          # 📌 5 类 Helm 应用模板种子（_base/generic/go-generic/java-springboot/node-generic）
├── 架构图/                  # 7 张 PlantUML（架构/ER/时序/审批流转/回滚/Webhook）
└── .github/workflows/ci.yml # 📌 CI 流水线
```

---

## 三、模块清单

### 后端 internal/（24 包）

| 模块路径 | 文件数 | 职责 | 文档提及 |
|:---|:---:|:---|:---:|
| `handler/` | 20 | HTTP 处理器：认证/应用/用户/环境/部署/Webhook/流水线/审批/设置/角色/LDAP/制品/凭证/Pod/审计/Token/SSE/接管/GitLab 仓库 | ✅ |
| `service/` | 38（含 17 测试） | 业务逻辑：应用/部署/审批/流水线/环境/用户/角色/权限/设置/LDAP/登录限流/制品/凭证/Pod/接管/保留策略/outbox 派发/Token | ✅ |
| `repository/` | 20 | 数据访问：GORM 仓储 + 分页 + 平台事件 + outbox | ✅ |
| `model/` | 23 | 数据模型：23 个实体（见「六、数据库表清单」） | ✅ |
| `middleware/` | 12 | RequestID/请求日志/指标/Recovery/CORS/审计/鉴权（JWT+API Token）/权限守卫/WS 票据（内存+Redis） | ✅ |
| `router/` | 1 | 路由装配 + healthz/readyz/metrics/swagger | ✅ |
| `argocd/` | 4 | ArgoCD REST 客户端、Application 模板渲染、状态 Webhook | ✅ |
| `jenkins/` | 7 | Jenkins 客户端、构建触发、stage 解析、stage 日志、Webhook、触发错误归档 | ✅ |
| `registry/` | 8 | 镜像仓库：Harbor / DockerHub / 📌华为云 SWR 三实现 + 凭证探测 + SSRF 端点白名单守卫 | ✅ |
| `notification/` | 6 | 钉钉/飞书/企业微信机器人 + 动态热更新 Notifier | ✅ |
| `ldap/` | 1 | LDAP v3 客户端（登录/搜索/同步） | ✅ |
| `metrics/` | 3 | Prometheus 指标 + Redis 连通探针 | ✅ |
| `webhook/` | 1 | Git Webhook（GitHub/GitLab push，HMAC 校验） | ✅ |
| `dashboard/` | 6 | 仪表盘聚合：总览/活动/资源/趋势/DORA/漂移，K8s+ArgoCD 60s 缓存 | ✅ |
| `gitops/` | 4 | GitOps 写入器（GitLab values 提交）+ Redis/进程内分布式锁 + 重试预算 | ✅ |
| `k8s/` | 9 | K8s 客户端：Deployment 镜像/摘要、Pod 列表/日志、exec（SPDY/WS）、namespace、workload | ✅ |
| `takeover/` | 11 | 存量接管引擎：扫描→反推 values→模板匹配→渲染验证→写模板仓→创建 ArgoCD Application | ✅ |
| **`artifact/`** 📌 | 1 | 制品存储抽象：本地文件系统实现 + PVC 挂载；OSS/S3 扩展点**未实现**（TODO） | 部分 |
| **`eventbus/`** 📌 | 6 | 平台事件总线（R27）：事务内发布 platform_events，SKIP LOCKED 分发；订阅者=通知转写/出站 Webhook/SSE fanout/部署轮询收敛 | ✅（README"平台事件"） |
| **`gitlab/`** 📌 | 2 | GitLab REST v4 客户端：接管流程读写模板仓、分支/Tag 拉取；PRIVATE-TOKEN 认证 + 429/5xx 重试 | 部分 |
| **`leader/`** 📌 | 1 | K8s Lease 选主（R08 多副本）：后台任务收敛单副本执行，失主自动排空 | ✅（README 架构总览） |
| **`poller/`** 📌 | 2 | 泛化轮询生命周期 Manager（R10）：部署/构建状态轮询统一收拢，重复 Start 取消旧句柄 | ❌ 未提及 |
| **`reencrypt/`** 📌 | 1 | 密钥轮换重加密迁移：旧密钥解密→新密钥回写，覆盖 kubeconfig/argocd_token/镜像凭证/设置加密字段，单事务 | ✅（README 安全设计） |
| `config/` | 2 | 环境变量配置加载 + OAuth2/JWT/Redis/保留策略/部署阈值校验 | ✅ |
| `docs/` | 1 | swaggo 生成的 OpenAPI 规范（1091 行，随代码提交） | ✅ |

### 后端其他

| 模块路径 | 文件数 | 说明 |
|:---|:---:|:---|
| `cmd/server/` | 2 | 主入口：依赖装配、Redis 降级矩阵（票据/限流/GitOps 锁）、pprof 诊断端口 📌、leader 任务 |
| `cmd/reencrypt/` 📌 | 1 | 密钥轮换 CLI：`--dry-run` 校验→单事务回写，完成后提示更新 SECRET_ENCRYPT_KEY |
| `cmd/artifact-migrate/` 📌 | 1 | 制品存储 local→S3 迁移 CLI：DB artifacts 记录为对账锚点，`--dry-run`/`--verify-only` 三态、逐对象 sha256 校验（runbook 见 docs/DEPLOYMENT.md） |
| `pkg/` | 15 | crypto(AES-GCM enc:v1)、database、errx、jwtx、logger(zap+trace)、response、rt(重试)、safego(panic 隔离 goroutine) |
| `migrations/` | 49 | 0001~0049；0028/0029 重号文件已拆分修复（🐛3 已闭）；0039~0044 Native 构建+凭证+基础镜像+DAG 编排/审批，0045~0048 性能索引（CONCURRENTLY 不锁写，不能在事务块内执行），0049 审批链 order 校验清理（3.7） |

### 前端 / 部署 / 其他

| 模块路径 | 类型 | 文件数 | 说明 |
|:---|:---|:---:|:---|
| `frontend/src/pages/` | TSX | 33（含 17 测试） | 9 个路由页面 + 聚合子页（见「七、前端页面清单」） |
| `frontend/src/components/` | TSX | 40（含 16 测试） | Pod 运维（日志/终端/网络测试）、流水线面板、部署确认弹窗×3、接管 Diff、UI 基件（GlassCard/StatCard/命令面板 📌 等） |
| `frontend/src/api/` | TS | 16 | 15 个域客户端 + SSE 失效联动 hook |
| `frontend/src/auth/`、`stores/`、`theme/`、`types/`、`utils/` | TS | 28 | 权限点定义、zustand 认证态、AntD+ECharts 主题、类型、格式化 |
| `frontend/e2e/` | TS | 1 | Playwright 冒烟测试 |
| `deploy/k8s/` | YAML | 11 | 见「十一、部署清单」 |
| `deploy/macos/` 📌 | — | — | macOS 本地启动形态（README 快速开始有提） |
| `templates-seed/` 📌 | Helm | 5 组 | 应用模板种子：_base/generic/go-generic/java-springboot/node-generic |
| `scripts/` | sh | 6 | 模板生成/上传、DB 备份/恢复/验证演练 |
| `架构图/` | puml | 7 | 架构/ER/CI-CD/审批/回滚/Webhook 时序图 |
| `.github/workflows/` | yml | 1 | CI（漂移门禁、测试、lint） |

### 📌 未提及模块详情（任务书外发现，均已在代码注释中自述职责）

| 模块 | 代码证据 | 影响面 |
|:---|:---|:---|
| `artifact` | storage.go:2 "制品库存储抽象，预留 OSS/S3" | 制品库功能的存储层；本地实现完整，OSS 是空壳（`ErrUnsupportedStorage` + TODO storage.go:48） |
| `eventbus` | eventbus.go 注释（R27） | 平台事件驱动整套实时能力：SSE 推送、出站 Webhook、通知转写、部署轮询收敛都挂在它上面 |
| `gitlab` | client.go 注释 | 不只是接管用：前端"分支/Tag 下拉"（/applications/:id/git-refs）也走它 |
| `leader` | leader.go 注释（R08） | 多副本形态的正确性关键：失主排空、任务重启全靠它 |
| `poller` | poller.go 注释（R10） | 部署/构建状态收敛的生命周期底座；文档完全未提 |
| `reencrypt` | reencrypt.go 注释（R02） | 密钥轮换运维工具链（配套 cmd/reencrypt） |
| `middleware/ws_ticket` + `redis_ticket_store` | router.go:53 注释 | WS/SSE 鉴权的一次性票据机制（60s、SET NX+GETDEL），文档未单列 |
| pprof 诊断端口 | main.go:433-448 | `UNIDEPLOY_PPROF_ADDR` 开启，默认关闭 |

---

## 四、功能清单

| 功能域 | 功能点 | 前端入口 | 后端 API/实现 | 状态 |
|:---|:---|:---|:---|:---:|
| **认证** | 账号密码登录（SeedAdmin 初始管理员） | LoginPage | POST /login + auth_service | ✅ |
| | LDAP 登录（authSvc.SetLDAP） | LoginPage | 同上，ldap/client.go | ✅ |
| | OAuth2 登录（可配置，JIT 开通+邮箱域名白名单） | OAuthCallbackPage | /auth/oauth2/*，config.go:364 启动校验 | ✅ |
| | JWT + Token 版本失效、登出 | authStore | /logout、user_token_version 迁移 | ✅ |
| | 登录限流（5 次/15min，内存/Redis 双实现） | — | login_limiter*.go | ✅ |
| | 个人 API Token CRUD + 审计 | ApiTokenCard | /tokens（R21） | ✅ |
| | WS/SSE 一次性票据（60s） | — | /ws-ticket + middleware | ✅ |
| **应用管理** | 应用 CRUD + 归属成员（R01：owner/developer 双层隔离） | ApplicationListPage/Detail | /applications（R01） | ✅ |
| | values 在线编辑（≤1MiB） | DeploymentTemplatePanel | /:id/template-values | ✅/⚠️ |
| | 部署配置（副本/资源/位置）+ GitLab 快照同步 | DeploymentConfigEditor | /:id/deployment-config | ✅ |
| | 镜像 Tag 列表（Harbor/DockerHub/SWR） | CreateApplicationModal | /:id/images | ✅ |
| | 运行时配置/受管 Argo App/部署位置下拉 | RuntimeConfigCard | /:id/runtime-config 等 3 个 | ✅ |
| | 应用 Pod 面板（日志/终端/网络测试） | PodsPanel | /:id/pods* | ✅ |
| **环境管理** | 多集群登记（kubeconfig/ArgoCD Token AES-GCM 加密） | Environments | /environments（R：is_production） | ✅ |
| | 连通性测试 + 命名空间列举 + 周期探活(5min) | Environments | /:id/test-connection、/:id/namespaces | ✅ |
| **部署** | 一键部署 + ArgoCD Application 创建/更新 | DeploymentConsole | POST /deployments | ✅ |
| | 状态 5s 轮询 + SSE 秒级回传 + ArgoCD Webhook | DeploymentDetail | /:id/status、/events/stream | ✅ |
| | 资源树/Pod 日志/事件/K8s exec 终端 | DeploymentDetail | /:id/resources 等 | ✅ |
| | 回滚（先落库后外调，可独立要求审批） | RecordsPage | /:id/rollback | ✅ |
| | 取消/手动同步/失败详情归档 | FailedDeploymentPanel | /:id/cancel、/:id/sync | ✅ |
| | 生产部署二次确认 + Workload 变更确认 | ProdDeployConfirmModal 等 | 前端拦截 | ✅ |
| | 在途恢复/超期强杀（7 天）/app+env 互斥 | leader_tasks 1、9 | deployment_active_mutex 迁移 | ✅ |
| **审批** | 单级/多级审批链（any/all）、48h 超时 | PendingApprovals | /deployments/:id/approval*（R：approval_steps） | ✅ |
| | 审批通知（outbox 重试）+ 超时自动拒绝 | — | leader_tasks 2、3 | ✅ |
| **流水线** | Jenkins 构建（手动/Git push 自动 HMAC） | PipelinePanel | /pipelines/:id/build、/webhooks/git | ✅ |
| | 构建 runs/日志/stage 日志/失败详情 | RecordsPage(builds) | /pipeline-runs/*（5 个） | ✅ |
| | 通用 CI 回调（GitLab CI/GH Actions/Tekton） | — | /open/pipelines/callback（fail-closed） | ✅ |
| | 分支/Tag 下拉数据源 | PipelinePanel | /:id/git-refs | ✅ |
| **制品** | 仓库 CRUD、上传（SHA256+1GB 限流）、下载、TTL 清理 | Artifacts | /artifact-repositories、/artifacts（R18） | ✅/⚠️ |
| **存量接管** | 扫描→反推 values→模板匹配→渲染验证→写仓→ArgoCD 纳管 | TakeoverPage/Preview/Task | /takeover/*（11 个） | ✅ |
| | 批量/重试/回滚/失败后手动登记/手动同步 | TakeoverTaskPage | /tasks/:id/retry 等 | ✅ |
| **仪表盘** | 总览/活动/资源/趋势/环境健康 | Dashboard | /dashboard/*（7 个） | ✅ |
| | DORA 四指标 + ArgoCD 配置漂移检测 | Dashboard | /dashboard/dora、/drift | ✅ |
| **事件总线** | 事务内发布 + SKIP LOCKED 分发 + 退避重试 | — | eventbus（R27） | ✅ |
| | SSE 实时推送（按用户可见应用过滤） | useSSEInvalidation | /events/stream（R31） | ✅ |
| | 出站 Webhook（HMAC-SHA256 签名） | NotificationSettings | /settings/webhooks | ✅ |
| **系统设置** | 通知/LDAP（测试/同步/用户列表）/Jenkins/Webhook/GitLab 仓库/凭证 热更新 | SettingsPage 7 分区 | /settings/*（21 个） | ✅ |
| | RBAC：24 权限点、角色 CRUD、内置角色 seed | RoleManagement | /roles | ✅ |
| | 用户管理（邀请/改角色/删） | UserManagement | /users（5 个） | ✅ |
| | 审计日志（30+ 写路由留痕 + WS 会话元数据） | **📌 无前端页面** | /audit-logs、/export | ⚠️ |
| | 数据保留策略（审计 180d/outbox 30d/制品 TTL） | — | leader_tasks 5 | ✅ |
| | 密钥轮换 CLI（诊断解密工具已按 P0-1 移除） | — | cmd/reencrypt | ✅ |
| | 多副本：Lease 选主、Redis 锁/票据/限流共享 | — | leader_tasks.go | ✅ |
| | 制品存储可切换 local/S3 + 迁移工具 | artifactmigrate 单测 7 例 | cmd/artifact-migrate、ARTIFACT_STORAGE_BACKEND | ✅ |
| | 接管 MR 模式（直写分支替代） | — | takeover_service.go:216 | ⚠️ ❌ |

### 对账记录（功能清单）

- 路由 ↔ 前端 API 客户端：除 `/audit-logs`、`/audit-logs/export` 外，128/131 端点均能在前端找到调用 ✅；审计缺口见 🐛5。
- 路由 ↔ model/迁移：一致 ✅；迁移 0028/0029 重号见 🐛3。
- 前端页面 ↔ 路由：所有 pages/ 文件均有归属，无孤儿页面 ✅。

---

## 五、API 全量清单

共 **131 个端点**：126 常驻 + 4 条件注册 + 1 fail-closed 常驻。以下分组列出。

### 公开端点（无鉴权）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 1 | GET | /healthz | 无 | router | liveness（不查依赖） |
| 2 | GET | /readyz | 无 | router | readiness（Ping DB，失败 503） |
| 3 | GET | /metrics | 无（网络隔离） | promhttp | Prometheus 抓取 🐛4 |
| 4 | GET | /swagger/*any | 无（release 关闭） | ginSwagger | API 文档 |
| 5 | GET | /api/v1/config | 无 | auth.PublicConfig | 登录页公开配置（OAuth2 开关等） |
| 6 | POST | /api/v1/login | 无（限流 5/15min） | auth.Login | 本地/LDAP 登录 |
| 7 | POST | /api/v1/logout | 无 | auth.Logout | 登出 |
| 8 | GET | /api/v1/auth/oauth2/login | 无 | auth.OAuth2Login | OAuth2 跳转 |
| 9 | GET | /api/v1/auth/oauth2/callback | 无 | auth.OAuth2Callback | OAuth2 回调（state 防 CSRF） |

### 认证后 — 个人 / 认证基建

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 10 | GET | /api/v1/profile | 登录 | auth.Profile | 个人信息 |
| 11 | PUT | /api/v1/profile/password | 登录 | auth.ChangePassword | 改密 |
| 12 | GET | /api/v1/ws-ticket | 登录 | auth.WSTicket | WS/SSE 60s 一次性票据 |
| 13 | GET | /api/v1/tokens | 登录 | token.List | 个人 API Token 列表 |
| 14 | POST | /api/v1/tokens | 登录 | token.Create | 创建（审计） |
| 15 | DELETE | /api/v1/tokens/:id | 登录 | token.Delete | 删除（审计） |

### 用户 / 角色

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 16 | GET | /api/v1/users | users:view | user.List | 用户列表 |
| 17 | POST | /api/v1/users | users:manage | user.Invite | 邀请用户 |
| 18 | PUT | /api/v1/users/:id/role | users:manage | user.UpdateRole | 改主角色 |
| 19 | PUT | /api/v1/users/:id/roles | users:manage | user.SetRoles | 设多角色 |
| 20 | DELETE | /api/v1/users/:id | users:manage | user.Delete | 删除用户 |
| 21 | GET | /api/v1/roles | settings:view | role.List | 角色列表 |
| 22 | POST | /api/v1/roles | settings:manage | role.Create | 创建角色 |
| 23 | PUT | /api/v1/roles/:id | settings:manage | role.Update | 更新角色 |
| 24 | DELETE | /api/v1/roles/:id | settings:manage | role.Delete | 删除角色 |

### 系统设置（/settings）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 25 | GET | /settings/notifications | settings:view | setting.GetNotifications | 通知配置 |
| 26 | PUT | /settings/notifications | settings:manage | setting.UpdateNotifications | 通知配置热更新 |
| 27 | GET | /settings/ldap | settings:view | ldap.GetConfig | LDAP 配置 |
| 28 | PUT | /settings/ldap | settings:manage | ldap.UpdateConfig | LDAP 配置 |
| 29 | POST | /settings/ldap/test | settings:manage | ldap.Test | 连接测试 |
| 30 | POST | /settings/ldap/sync | settings:manage | ldap.Sync | 手动同步 |
| 31 | GET | /settings/ldap/users | settings:view | ldap.ListLDAPUsers | LDAP 用户列表 |
| 32 | GET | /settings/webhooks | settings:view | setting.GetWebhookSettings | 出站 Webhook（R27） |
| 33 | PUT | /settings/webhooks | settings:manage | setting.UpdateWebhookSettings | 出站 Webhook |
| 34 | GET | /settings/jenkins | settings:manage | setting.GetJenkinsConfig | Jenkins 全局配置 |
| 35 | PUT | /settings/jenkins | settings:manage | setting.UpdateJenkinsConfig | Jenkins 配置 |
| 36 | POST | /settings/jenkins/test | settings:manage | setting.TestJenkinsConfig | Jenkins 连接测试 |
| 37 | GET | /settings/gitlab/repos | settings:view | gitlabrepo.List | GitLab 模板仓配置 |
| 38 | POST | /settings/gitlab/repos | settings:manage | gitlabrepo.Create | 新增 |
| 39 | PUT | /settings/gitlab/repos/:id | settings:manage | gitlabrepo.Update | 更新 |
| 40 | DELETE | /settings/gitlab/repos/:id | settings:manage | gitlabrepo.Delete | 删除 |
| 41 | POST | /settings/gitlab/repos/:id/test | settings:manage | gitlabrepo.Test | 连接测试 |

### 镜像凭证 / 表单选项 / LDAP 别名

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 42 | GET | /credentials | settings:manage | credential.List | 凭证列表 |
| 43 | POST | /credentials | settings:manage | credential.Create | 新增（AES-GCM 落库） |
| 44 | PUT | /credentials/:id | settings:manage | credential.Update | 更新 |
| 45 | DELETE | /credentials/:id | settings:manage | credential.Delete | 删除 |
| 46 | POST | /credentials/:id/test | settings:manage | credential.Test | 凭证探测 |
| 47 | GET | /registry/credential-options | 登录 | credential.ListOptions | 应用表单凭证下拉 |
| 48 | GET | /registry/credentials/:id/projects | 登录 | credential.ListProjects | 凭证下项目列表 |
| 49 | POST | /ldap/test | settings:manage | ldap.Test | ⚠️ 别名=29（文档路径兼容） |
| 50 | POST | /ldap/sync | settings:manage | ldap.Sync | ⚠️ 别名=30 |
| 51 | GET | /ldap/users | settings:view | ldap.ListLDAPUsers | ⚠️ 别名=31 |

### 应用（/applications）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 52 | GET | /applications | applications:view | app.List | 列表（归属过滤） |
| 53 | GET | /applications/deployment-locations | applications:view | app.ListDeploymentLocations | 部署位置选项 |
| 54 | POST | /applications | applications:create | app.Create | 创建（owner 自动写入） |
| 55 | GET | /applications/:id | applications:view | app.Get | 详情 |
| 56 | PUT | /applications/:id | applications:edit | app.Update | 更新 |
| 57 | DELETE | /applications/:id | applications:delete | app.Delete | 删除 |
| 58 | GET | /applications/:id/template-values | applications:view | app.GetValues | values 实时读 GitLab |
| 59 | PUT | /applications/:id/template-values | applications:edit+deployments:create | app.SaveValues | 保存 values（≤1MiB） |
| 60 | PUT | /applications/:id/deployment-config | applications:edit+deployments:create | app.SaveDeploymentConfig | 部署配置 |
| 61 | GET | /applications/:id/images | applications:view | app.ListImages | 镜像 Tag 列表 |
| 62 | GET | /applications/:id/managed-argo-apps | applications:view | app.ManagedArgoApps | 受管 ArgoCD Application |
| 63 | GET | /applications/:id/runtime-config | applications:view | app.RuntimeConfigs | 运行时配置 |
| 64 | GET | /applications/:id/pipeline | pipelines:view | pipeline.GetForApplication | 应用流水线配置 |
| 65 | POST | /applications/:id/pipeline | pipelines:configure | pipeline.UpsertForApplication | 配置流水线 |
| 66 | GET | /applications/:id/git-refs | pipelines:view | pipeline.GetGitRefs | 分支/Tag 下拉 |
| 67 | GET | /applications/:id/pods | applications:view | pod.ListForApplication | 应用 Pod 列表 |
| 68 | GET | /applications/:id/pods/:ns/:name/logs | applications:view（prod 额外 pods:logs，handler 内校验） | pod.AppLogs | 应用 Pod 日志 |
| 69 | GET | /applications/:id/members | applications:view+归属 | app.ListMembers | 成员列表 |
| 70 | POST | /applications/:id/members | applications:view（owner/admin 判定） | app.AddMember | 加成员 |
| 71 | DELETE | /applications/:id/members/:userId | applications:view（owner/admin 判定） | app.RemoveMember | 移除成员 |

### 环境（/environments）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 72 | GET | /environments | environments:view | env.List | 环境列表（含探活状态） |
| 73 | GET | /environments/:id/namespaces | environments:view | env.ListNamespaces | 📌 命名空间列举 |
| 74 | POST | /environments | environments:manage | env.Create | 登记（加密 kubeconfig/ArgoCD Token） |
| 75 | PUT | /environments/:id | environments:manage | env.Update | 更新 |
| 76 | DELETE | /environments/:id | environments:manage | env.Delete | 删除 |
| 77 | POST | /environments/:id/test-connection | environments:manage | env.TestConnection | 连通性测试 |

### 部署 / 审批（/deployments）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 78 | POST | /deployments | deployments:create | deploy.Create | 发起部署（审批链/互斥检查） |
| 79 | GET | /deployments | deployments:view | deploy.List | 记录列表 |
| 80 | GET | /deployments/:id/status | deployments:view | deploy.GetStatus | 部署状态 |
| 81 | GET | /deployments/:id/resources | deployments:view | deploy.Resources | K8s 资源树 |
| 82 | GET | /deployments/:id/events | deployments:view | deploy.Events | K8s 事件 |
| 83 | GET | /deployments/:id/pod-logs | deployments:view | deploy.PodLogs | Pod 日志 |
| 84 | POST | /deployments/:id/sync | deployments:create | deploy.Sync | 手动同步 |
| 85 | POST | /deployments/:id/rollback | deployments:rollback | deploy.Rollback | 回滚（可要求审批） |
| 86 | POST | /deployments/:id/cancel | deployments:create | deploy.Cancel | 取消 |
| 87 | GET | /deployments/:id/approval | approvals:view | approval.GetApproval | 审批单详情 |
| 88 | POST | /deployments/:id/approval/approve | approvals:approve | approval.Approve | 通过 |
| 89 | POST | /deployments/:id/approval/reject | approvals:reject | approval.Reject | 拒绝 |

### 存量接管（/takeover）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 90 | POST | /takeover/items/:itemID/register | applications:create | takeover.RegisterApplication | 登记为应用 |
| 91 | POST | /takeover/items/:itemID/sync | deployments:create | takeover.SyncItem | 手动同步 |
| 92 | GET | /takeover/scan | environments:view | takeover.Scan | 扫描存量 Deployment |
| 93 | POST | /takeover/preview | deployments:create | takeover.Preview | 预览（values 反推+渲染验证） |
| 94 | POST | /takeover/execute | deployments:create | takeover.Execute | 执行接管 |
| 95 | GET | /takeover/tasks | deployments:view | takeover.ListTasks | 任务列表 |
| 96 | GET | /takeover/tasks/:id | deployments:view | takeover.GetTask | 任务详情 |
| 97 | POST | /takeover/tasks/:id/retry | deployments:create | takeover.RetryTask | 重试 |
| 98 | POST | /takeover/tasks/:id/rollback | deployments:create | takeover.RollbackTask | 回滚 |
| 99 | POST | /takeover/tasks/:id/register-failed | applications:create | takeover.RegisterTaskFailed | 失败后手动登记 |

### 流水线（/pipelines、/pipeline-runs）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 100 | POST | /pipelines/:id/build | pipelines:trigger | pipeline.TriggerBuild | 触发 Jenkins 构建 |
| 101 | GET | /pipelines/:id/runs | pipelines:view | pipeline.ListRuns | 流水线维度 runs |
| 102 | GET | /pipeline-runs | pipelines:view | pipeline.ListRuns | 全局 runs |
| 103 | GET | /pipeline-runs/:id/status | pipelines:view | pipeline.GetRunStatus | run 状态 |
| 104 | GET | /pipeline-runs/:id/logs | pipelines:view | pipeline.GetRunLogs | 聚合日志 |
| 105 | GET | /pipeline-runs/:id/stages | pipelines:view | pipeline.GetRunStages | stage 列表 |
| 106 | GET | /pipeline-runs/:id/stages/:stageID/log | pipelines:view | pipeline.GetRunStageLog | stage 日志 |

### 制品（/artifact-repositories、/artifacts）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 107 | GET | /artifact-repositories | artifacts:view | artifact.ListRepositories | 仓库列表 |
| 108 | POST | /artifact-repositories | artifacts:upload | artifact.CreateRepository | 创建仓库（OSS 预留） |
| 109 | DELETE | /artifact-repositories/:id | artifacts:delete | artifact.DeleteRepository | 删除仓库 |
| 110 | GET | /artifact-repositories/:id/artifacts | artifacts:view | artifact.ListArtifacts | 制品列表 |
| 111 | POST | /artifact-repositories/:id/artifacts | artifacts:upload | artifact.Upload | 上传（SHA256+大小限制） |
| 112 | GET | /artifacts/:id/download | artifacts:view | artifact.Download | 下载 |
| 113 | DELETE | /artifacts/:id | artifacts:delete | artifact.Delete | 删除 |

### 仪表盘 / Pod 运维 / 审计

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 114 | GET | /dashboard/overview | deployments:view | dash.Overview | 总览 |
| 115 | GET | /dashboard/activity | deployments:view | dash.Activity | 活动时间线 |
| 116 | GET | /dashboard/resources | deployments:view | dash.Resources | 资源用量 |
| 117 | GET | /dashboard/environments | environments:view | dash.Environments | 环境健康 |
| 118 | GET | /dashboard/trends | deployments:view | dash.Trends | 7 天趋势 |
| 119 | GET | /dashboard/dora | deployments:view | dash.DORA | DORA 四指标 |
| 120 | GET | /dashboard/drift | environments:view | dash.Drift | ArgoCD 漂移 |
| 121 | GET | /pods/:ns/:name/logs | pods:logs | pod.Logs | 全局 Pod 日志 |
| 122 | POST | /pods/:ns/:name/network-test | pods:exec | pod.NetworkTest | 📌 Pod 网络连通性测试 |
| 123 | GET | /audit-logs | settings:view | audit.List | 📌 审计日志查询（无前端入口） |
| 124 | GET | /audit-logs/export | settings:view | audit.Export | 📌 审计日志导出 |

### WS/SSE（AuthWS：Bearer 头或一次性 ticket）

| # | Method | Path | 权限 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 125 | GET(WS) | /api/v1/pods/:ns/:name/exec | pods:exec | pod.Exec | 全局 Web 终端 |
| 126 | GET(WS) | /api/v1/applications/:id/pods/:ns/:name/exec | applications:view（prod 额外 pods:exec） | pod.AppExec | 应用维度终端 |
| 127 | GET(SSE) | /api/v1/events/stream | 登录（按归属过滤） | sse.Stream | 事件实时推送（R31） |

### Webhook 回调（令牌条件注册）

| # | Method | Path | 启用条件 | Handler | 说明 |
|:--|:--|:--|:--|:--|:--|
| 128 | POST | /api/v1/webhooks/argocd | ARGOCD_WEBHOOK_TOKEN 非空 | webhook.ArgoCD | ArgoCD 状态推送（恒时比较） |
| 129 | POST | /api/v1/webhooks/jenkins | JENKINS_URL 非空 | pipeline.JenkinsCallback | 构建回调（X-UniDeploy-Token） |
| 130 | POST | /api/v1/open/pipelines/callback | 常驻；无 token 一律 401 | pipeline.OpenCallback | 通用 CI 回调（fail-closed） |
| 131 | POST | /api/v1/webhooks/git | GIT_WEBHOOK_SECRET 非空 | pipeline.GitWebhook | Git push 自动构建（HMAC） |

### 对账记录（API 清单）

| 发现 | 类型 | 说明 |
|:---|:---|:---|
| `/audit-logs`、`/audit-logs/export` 后端存在，前端 `src/api/` 均未封装，全前端无 `audit` 引用 | 🐛5 对账缺口 | 审计日志只能靠 Swagger/curl/API Token 查询（需人工确认是否有意留作 API-only） |
| 其余 128 个端点均能在前端 api/* + 组件内找到调用 | ✅ | 无其他孤儿后端路由 |
| 迁移 0028/0029 各 2 个同号文件 | 🐛3 | 见「六、数据库表清单」对账 |
| README 迁移章节写"0001~0036"，实际 0001~0038 | 🐛8 文档滞后 | — |
| PipelineConsole/DeploymentHistory/TakeoverPage 等不在 router 显式注册 | ✅ 已验证非孤儿 | 分别被 RecordsPage、SettingsPage 内嵌引用 |

---

## 六、数据库表清单

共 **19 张表**：18 业务表 + 1 预留表。

| 表名 | 关键字段 | 索引 | 外键 | 软删除 | 迁移文件 | 说明 |
|:---|:---|:---:|:---:|:---:|:---|:---|
| `users` | id, username, email, role(local 种子), password_hash, **auth_source**(local/ldap/oauth2), **token_version** | username 唯一（活跃过滤） | 无 | ✅ | 0001, 0003, 0010, 0011 | 用户；token_version 支持全局失效 |
| `user_roles` | user_id, role_id | — | users/roles（CASCADE） | ❌ | 0008 | 用户↔角色多对多 |
| `roles` | id, name, permissions(JSONB) | name 唯一 | 无 | ✅ | 0008, 0017 | 角色 + 24 权限点 |
| `applications` | id, name, git_repo, registry_type/url/credential_id/project, gitops(JSONB), takeover(JSONB), deployment_config_snapshot(JSONB), default_replicas, cpu/memory_limit | name 唯一（活跃过滤） | 无 | ✅ | 0001, 0026, 0031, 0032, 0037 | 应用；gitops/takeover 为 JSONB 扩展列 |
| `application_members` | application_id, user_id, role(owner/developer) | (app,user) 唯一（活跃过滤） | applications/users | ✅ | 0020 | R01 归属模型 |
| `environments` | id, name, k8s_cluster_url, **k8s_kubeconfig(加密)**, **argocd_token(加密)**, registry_url, is_production, require_approval, rollback_require_approval, approval_steps_config(JSONB), default_approvers(JSONB), last_connection_at/status | name 唯一（活跃过滤） | 无 | ✅ | 0001, 0002, 0005, 0014, 0015, 0025, 探活列 | 多集群环境 |
| `deployment_records` | id, application_id, environment_id, image_tag, status(pending/running/success/failed/rollback/rejected...), operator, argocd_application_name, rollback_from, target_revision, git_ops_image, namespace, duration_seconds, **force** | app/env/status/created_at/argocd_app 多索引 + **(app,env) 活跃互斥唯一索引** | applications/environments | ❌ | 0001~0004, 0006, 0012, 0028, 0029, 0030, 0034, 0038 | 部署记录；互斥索引防并发在途 |
| `pipelines` | application_id(唯一), jenkins_job, ... | application 唯一 | applications | ✅ | 0004, 0017 | 应用流水线配置 |
| `pipeline_runs` | pipeline_id, jenkins_build_id, status, failure_detail(JSONB) | pipeline/status/build/created_at + (pipeline,status,finished) 并发索引 | pipelines | ❌ | 0004, 0019, 0021, 0033 | 构建记录；0033 起 CONCURRENTLY 建索引 |
| `deployment_approvals` | deployment_id(唯一), status, expires_at, current_step, approvers | status + expires 部分索引（pending） | deployment_records | ✅ | 0006, 0017, 0025 | 审批单（每部署 1 张） |
| `approval_steps` | approval_id, step_order, mode(any/all), approvers, status | (approval, step_order) | deployment_approvals | ❌ | 0025 | 多级审批链步骤 |
| `system_settings` | key(唯一), value(JSONB，内含 AES-GCM 加密字段) | key 唯一 | 无 | ✅ | 0007, 0017 | 通知/LDAP/Jenkins/Webhook 热更新配置 |
| `artifact_repositories` | name, path | name 唯一 | 无 | ✅ | 0008, 0017 | 制品仓库 |
| `artifacts` | repository_id, application_id, name, version, sha256, size, expires_at | (repo,name,version) 唯一（活跃过滤）、repo/app 索引 | artifact_repositories（CASCADE）/applications | ✅ | 0008, 0017, 0018 | 制品元数据；TTL 保留清理对象 |
| `credentials` | name, type, secret(加密) | name 唯一 | 无 | ✅ | 0008, 0017 | ⚠️ **预留表**：制品存储后端凭证（local/oss/s3），model/artifact.go:58，当前 local 模式不使用 |
| `registry_credentials` | name, type(harbor/dockerhub/swr), secret(加密), endpoint | name 唯一（活跃过滤） | 无 | ✅ | 0009 | 镜像仓库凭证 |
| `notification_outbox` | topic, payload(JSONB), status(pending/sent/failed), next_attempt_at, attempts | (status,next_attempt_at)、topic、(status,updated_at) | 无（解耦） | ✅ | 0013, 0022 | 通知发件箱；SKIP LOCKED 消费 |
| `platform_events` | topic, aggregate_type/id, payload(JSONB), status, next_attempt_at | (status,next_attempt_at)、topic、aggregate | 无（解耦） | ✅ | 0023 | R27 事件总线存储 |
| `audit_logs` | actor_username, action, resource_type/id, detail(JSONB), ip, request_id, created_at | created_at/actor/resource/action 索引（4 组） | 无（解耦） | ❌（按保留期物理删除） | 0016, 0019, 0036 | 审计；R07 默认 180 天清理 |
| `api_tokens` | user_id, token_hash(唯一), name, expires_at, last_used_at | hash 唯一（活跃过滤）、user | users | ✅ | 0024 | R21 个人 API Token（仅存哈希） |
| `gitlab_repos` | name, url, token(加密), purpose(template/…) | name 唯一（活跃过滤）、purpose 部分索引 | 无 | ✅ | 0026 | GitLab 模板仓接入配置 |
| `takeover_tasks` | env_id, status, ... | — | environments | ❌ | 0026 | 批量接管任务 |
| `takeover_items` | task_id, 资源标识(namespace/name/kind), sync_status/error, application_id, retry_count | task、status_finished 并发索引 | takeover_tasks | ❌ | 0026, 0027, 0028, 0029, 0032, 0035 | 接管条目；重试计数/手动同步 |

### model vs 迁移对照

| 方向 | 结果 |
|:---|:---|
| model 有表无迁移 | ❌ 无（18 个 GORM 实体表全部有迁移） |
| 迁移有表无 model | ❌ 无（`credentials` 也有 model：`model/artifact.go` 的 `Credential` struct，预留） |
| model 无表（辅助文件） | `argocd_status.go`、`deployment_status.go`、`errors.go`、`uuid.go`（DTO/枚举/类型，非表）✅ 正常 |
| 软删除（gorm.DeletedAt）13 model | users, applications, application_members, environments, pipelines, deployment_approvals, roles, system_settings, artifacts(+repositories), credentials, registry_credentials, notification_outbox, api_tokens, gitlab_repos |
| 硬删除/物理表 | deployment_records, pipeline_runs, approval_steps, user_roles, audit_logs, platform_events, takeover_tasks, takeover_items |
| 🐛3 迁移工程问题 | 0028/0029 同号双文件（生产按序执行顺序依赖字典序，golang-migrate 类工具报 duplicate version） |
| 🐛8 文档滞后 | README 迁移计数写 0036，实际 0038 |
| ⚠️ 双建表通道 | 开发 GORM AutoMigrate / 生产手执行 SQL，靠 `migration_drift_test.go` + CI 门禁对齐（0010/0017 修复迁移自述曾因缺列引发生产故障，已补齐） |

---

## 七、前端页面清单

### Router 显式注册（11 页 + 3 公共页）

| 路由 | 页面文件 | 权限门 | 核心功能 | 测试 |
|:---|:---|:---|:---|:---:|
| /login | pages/LoginPage.tsx | 公开 | 本地/LDAP 登录 + OAuth2 入口（config 接口显隐） | ✅ |
| /oauth2/callback | pages/OAuthCallbackPage.tsx | 公开 | OAuth2 code 换 token | ⚠️ 无 |
| * | pages/NotFoundPage.tsx | 公开 | 404 | ✅ |
| / 与 /dashboard | pages/Dashboard.tsx | 登录 | 总览/趋势/环境健康/DORA/漂移卡片 | ✅ |
| /applications | pages/applications/ApplicationListPage.tsx | 登录（列表 API 按归属过滤） | 应用列表 + 创建 | ✅ |
| /applications/:id | pages/applications/ApplicationDetail.tsx | 登录 | 详情聚合：values/部署配置/成员/Pod/流水线/制品 | ✅ |
| /deployments | pages/DeploymentConsole.tsx | 登录 | 部署控制台：发起部署 + 实时状态 + 失败面板 | ✅ |
| /records | pages/RecordsPage.tsx | 登录 | 发布记录聚合页（?tab=deploys/builds，内嵌 DeploymentHistory + PipelineConsole） | ⚠️ **无**（核心页面无测试 🐛7） |
| /takeover/tasks/:id | pages/takeover/TakeoverTaskPage.tsx | DeploymentsView | 接管任务详情/重试/回滚/登记 | ✅ |
| /deployments/pending-approvals | pages/PendingApprovals.tsx | ApprovalsView | 待审批列表 + 通过/拒绝 | ✅ |
| /artifacts | pages/Artifacts.tsx | 登录 | 制品仓库/上传/下载（权限点按钮级显隐） | ✅ |
| /environments | pages/Environments.tsx | EnvironmentsView | 环境登记/测试/探活状态 | ✅ |
| /settings | pages/settings/SettingsPage.tsx | SettingsManage / UsersManage / DeploymentsCreate 任一 | 聚合设置页（?tab= 8 分区） | ✅ |
| /settings?tab=takeover | → TakeoverPage | （随 /settings） | 接管工作台：扫描/预览/执行 | ✅（TakeoverPage.test） |
| /takeover/preview | pages/takeover/TakeoverPreviewPage.tsx | DeploymentsCreate（父组） | 接管预览（DiffView/YamlBlock） | ✅ |

**旧路由重定向（书签兼容）**：/deployments/history→/records?tab=deploys、/pipelines→/records?tab=builds、/takeover→/settings?tab=takeover、/settings/{notifications,ldap,roles,swr,jenkins,credentials,gitlab,users}→/settings?tab=*

### 聚合页内嵌组件（不在 router 注册）

| 组件文件 | 宿主 | 说明 | 测试 |
|:---|:---|:---|:---:|
| pages/RecordsPage.tsx 内嵌 `DeploymentHistory.tsx`、`PipelineConsole.tsx` | RecordsPage | 旧两页合并为 tab | ⚠️ 均无组件测试 |
| pages/applications/ApplicationEditor.tsx、CreateApplicationModal.tsx、DeploymentConfigEditor.tsx、DeploymentTemplatePanel.tsx、RuntimeConfigCard.tsx | ApplicationDetail/List | 应用编辑链路 | 后 3 个有 ✅，前 2 个 ⚠️ 无 |
| pages/settings/{NotificationSettings, LDAPSettings, JenkinsSettings, CredentialSettings, GitLabRepoSettings, RoleManagement, UserManagement}.tsx | SettingsPage | 7 个设置分区 | ⚠️ 均无组件测试（仅 SettingsPage.test 整体冒烟） |
| pages/takeover/TakeoverHistory.tsx、workbench.ts | TakeoverPage/TaskPage | 接管历史与工作台逻辑 | ⚠️ 无 |
| components/deployment/{ProdDeployConfirmModal, WorkloadChangeConfirmModal, FailedDeploymentPanel} | DeploymentConsole | 生产确认/变更确认/失败面板 | ✅ |
| components/pod/{PodsPanel, PodLogsDrawer, PodTerminalModal, NetworkTestModal} | ApplicationDetail/Deployment | Pod 运维四件套 | 仅 PodsPanel ✅ |
| components/pipeline/{PipelinePanel, PipelineStages} | ApplicationDetail | 流水线面板 | ✅ |
| components/{CommandPalette, ApiTokenCard, ChangePasswordModal, LogViewer, ErrorBoundary, PermRoute, ProtectedRoute…} | MainLayout 等布局层 | 命令面板 📌（⌘K 全局跳转，文档未提）/Token 卡片/改密 | CommandPalette、ApiTokenCard ✅ |

**测试覆盖汇总**：pages/ 下 33 个 tsx 中 **17 有测试 / 16 无**；无测试页面集中在 RecordsPage（核心聚合页 🐛7）、OAuthCallbackPage、设置 7 分区、TakeoverHistory、ApplicationEditor。组件层 40 个中 16 有测试。

---

## 八、集成能力清单

| 外部系统 | 代码位置 | 对接方式 | 状态 |
|:---|:---|:---|:---:|
| **ArgoCD** | internal/argocd/client.go + template.go + webhook.go | REST API（token 认证，60s 内存缓存）；Application manifest 模板渲染；状态回调 Webhook（ARGOCD_WEBHOOK_TOKEN 恒时比较，未配置退化为纯轮询） | ✅ |
| **Jenkins** | internal/jenkins/client.go + stages.go + stage_log.go + trigger_error.go + webhook.go | REST + Notification Webhook 回调（X-UniDeploy-Token）；stage 级日志解析；失败详情归档；配置支持环境变量+设置页热更新（库优先） | ✅ |
| **K8s** | internal/k8s/（9 文件） | client-go；**每环境 kubeconfig 解密后构建**，clientset.go 按 SHA256 缓存（10min TTL，变更自动重建）；InCluster 用于选主；Pod 列表/日志/exec（SPDY+WS 双协议）/Deployment 镜像查询 | ✅ |
| **GitLab** | internal/gitlab/client.go | REST v4，PRIVATE-TOKEN 认证；接管写仓（原子 commit）、git-refs 拉取；pkg/rt 重试（429/502/503/504） | ✅ |
| **Harbor / DockerHub / 华为云 SWR** | internal/registry/（harbor.go / dockerhub.go / huaweicloud_swr.go + client.go） | 各自 REST API；Manager 多类型分发；SSRF 端点守卫（内网/回环默认拒绝，`REGISTRY_ALLOW_PRIVATE_ENDPOINTS=1` 放行）；凭证探测 | ✅ |
| **LDAP** | internal/ldap/client.go | v3 绑定 + 搜索；登录集成 + 定时同步（30s 粒度调度）+ 手动同步 + 用户列表 | ✅ |
| **钉钉 / 飞书 / 企业微信** | internal/notification/{dingtalk,feishu,wecom}.go | 群机器人 Webhook（加签支持）；DynamicNotifier 热更新；失败走 outbox 退避重试 | ✅ |
| **PostgreSQL 15** | pkg/database + GORM | 开发 AutoMigrate / 生产 migrations；连接池指标导出 | ✅ |
| **Redis** | go-redis v9 | WS 票据（SET NX+GETDEL）/登录限流/GitOps 分布式锁共享；未配置降级内存（单副本），**多副本形态连接失败直接 Fatal 拒绝启动** | ✅ |
| **GitHub / GitLab push 事件** | internal/webhook/git_webhook.go | Git Webhook，HMAC-SHA256 校验（GIT_WEBHOOK_SECRET），自动触发构建 | ✅ |
| **通用 CI（GitLab CI / GH Actions / Tekton）** | pipeline.OpenCallback | 回调路由常驻，无 OPEN_CI_CALLBACK_TOKEN 时 fail-closed 一律 401 | ✅ |
| **OAuth2 IdP** | handler/auth_handler.go + config | 通用 authorization_code 流（auth/token/userinfo URL 可配）；JIT 自动开通 + 邮箱域名白名单；state 防 CSRF | ✅ |
| **Prometheus / Alertmanager** | deploy/prometheus/ + deploy/alertmanager/ | /metrics 抓取（4 种接入形态：compose/k8s 静态/k8s SD/ServiceMonitor）；9 条告警规则；钉钉/飞书经 webhook 适配层 | ✅ |
| **对象存储 OSS/S3（制品）** | internal/artifact/storage.go | 仅预留接口 | ⚠️ **未接入** |
| **K8s Events / 审计（集群侧）** | — | 未对接 K8s audit log，仅自建 audit_logs | ❌ 未接入（设计如此） |
| **Vault / KMS 等密钥管理** | — | 未对接；密钥经环境变量（SECRET_ENCRYPT_KEY） | ❌ 未接入 |

---

## 九、可观测能力清单

### 业务指标（internal/metrics/metrics.go，21 个 + HTTP 层 3 个 = 24 个）

| 指标名 | 类型 | 标签 | 打点位置 |
|:---|:---|:---|:---|
| unideploy_http_requests_total | Counter | method,route,status | middleware/metrics.go（Recovery 内层，panic 计入 5xx） |
| unideploy_http_request_duration_seconds | Histogram | method,route | 同上 |
| unideploy_http_requests_inflight | Gauge | — | 同上 |
| unideploy_deployment_duration_seconds | Histogram | — | repository 终态收敛路径 |
| unideploy_deployment_result_total | Counter | status | repository 各终态唯一入口 IncDeploymentResult |
| unideploy_deployment_stale_approved_total | Counter | — | approved 滞留收敛（正常恒 0） |
| unideploy_external_api_duration_seconds | Histogram | target(argocd/jenkins) | ObserveExternalCall |
| unideploy_external_api_errors_total | Counter | target | 同上 |
| unideploy_outbox_pending / oldest_pending_age_seconds | Gauge ×2 | — | outbox_dispatcher 每轮刷新 |
| unideploy_outbox_dispatch_failures_total | Counter | — | 派发失败路径 |
| unideploy_platform_events_pending / oldest_pending_age_seconds | Gauge ×2 | — | eventbus dispatcher |
| unideploy_platform_events_dispatch_failures_total | Counter | — | eventbus dispatcher |
| unideploy_active_pollers | Gauge | kind(deployment/build) | poller Manager |
| unideploy_retention_deleted_total | Counter | table | retention_service |
| unideploy_pipeline_run_result_total / run_duration_seconds | Counter/Histogram | status / — | ObservePipelineRunResult |
| unideploy_approval_wait_seconds | Histogram | — | approve/reject/expire 全路径 |
| unideploy_db_pool_in_use / wait_count_total / max_open | Gauge/Counter/Gauge | — | SetDBPoolStats（增量换算） |
| unideploy_sse_clients | Gauge | — | SSE hub（每副本） |
| unideploy_sse_events_dropped_total | Counter | — | 慢客户端丢弃路径 |
| unideploy_artifact_storage_bytes | Gauge | — | leader 任务 10min 扫描 |
| unideploy_argocd_drift_apps | Gauge | — | dashboard GetDriftSummary |
| unideploy_redis_up | Gauge | — | metrics/redis_probe.go（10s 探测，每副本独立） |

标签约定：仅使用 `status/target/kind/method/route` 等低基数标签，不含应用 ID、环境 ID 等用户数据维度。

### 告警规则（deploy/prometheus/alerts.yml，9 条）

| 告警 | 表达式要点 | 级别 |
|:---|:---|:---:|
| OutboxPendingBacklog | outbox_pending > 50 持续 5m | warning |
| OutboxOldestPendingTooOld | oldest age > 600s | warning |
| DeploymentSuccessRateLow | 5xx 窗口成功率低于阈值（比率规则） | warning |
| ArgoCDAPIErrorRateHigh | argocd 外部调用错误率超阈值 | warning |
| HTTPErrorRateHigh | HTTP 5xx 比率超阈值 | warning |
| StaleApprovedConverged | increase(stale_approved[10m]) > 0 | warning |
| BackendPodRestarting | kube-state-metrics 重启次数 >3/30m（未装 KSM 不触发） | warning |
| ArgoCDDriftDetected | drift_apps > 0 | warning |
| RedisDown | redis_up == 0 | warning |

### 日志策略

zap 结构化日志；RequestID 中间件注入 request_id；请求日志（method/path/status/latency/client_ip/body_size）；trace_id 贯穿 outbox/eventbus 派发链路（logger.WithTraceID）；panic 捕获记录；safego.Go 兜底命名 goroutine 崩溃日志。密钥等敏感字段不入事件 payload（eventbus 注释明示）。

### SSE/事件推送

eventbus/sse.go 每副本常驻 hub；登录态+按用户可见应用过滤；一次性 ticket 鉴权；慢客户端通道满丢事件（计数暴露）+ 前端 useSSEInvalidation 兜底轮询补偿。

### 对账记录（可观测）

| 方向 | 结果 |
|:---|:---|
| 指标 ↔ 告警 | ⚠️ **覆盖缺口**：`platform_events_*` 3 个指标（事件总线积压/失败）**无任何告警规则**（🐛6）——通知积压有告警而事件积压没有，事件总线停摆只能靠人工发现；`unideploy_sse_events_dropped_total`、`unideploy_active_pollers`、`unideploy_db_pool_wait_count_total`、`unideploy_artifact_storage_bytes`、`unideploy_retention_deleted_total` 亦无告警（README 明示仅 9 条，属已知取舍） |
| 前端 types ↔ 后端 model | 前端 14 个 types 文件覆盖 13 个域；⚠️ 无 audit 相关类型——与「五、API 全量清单」对账的审计缺口（🐛5）一致 |
| 抓取接入 | deploy/prometheus README 提供 4 种形态接入说明与 promtool 自检命令 ✅ |

---

## 十、测试覆盖清单

### 后端单测（65 文件 / 328 函数，位于 internal+pkg+cmd 旁路）

| 模块 | 测试文件（覆盖场景） |
|:---|:---|
| argocd | client（API 响应解析）、webhook（令牌校验） |
| config | 配置加载与校验 |
| dashboard | resources（资源树解析） |
| gitops | lock（锁语义）、writer（提交/重试预算） |
| jenkins | client、stage_log、stages、trigger_error（4 文件） |
| k8s | deployment_image、deployment_summary、namespace |
| metrics | 指标注册、redis_probe |
| middleware | metrics（panic 路径）、redis_ticket_store、request_id、ws_ticket（4 文件） |
| model | deployment_status（状态机） |
| notification | notifier 选择、wecom（2 文件） |
| poller | Manager 生命周期 |
| registry | client、credential_probe、registry_service、swr（4 文件） |
| repository | application_repository |
| service | application_*（5 文件：deployment_config/sync/gitops_init/runtime/values）、approval、auth 相关（login_limiter 3 文件）、deployment_gitops、deployment_service、environment、outbox、pipeline_stages、pod、setting、takeover_*（7 文件）、testsupport |
| pkg | crypto/aes、errx、jwtx、logger/context（4 文件） |

### 后端集成测试（52 文件 / 139 函数，tests/integration，CI 以 `-race` 默认并行跑，每包独立 schema）

| 测试文件 | 覆盖场景 |
|:---|:---|
| application_member | 归属隔离（owner/developer 可见性） |
| application | 应用生命周期（TestMain 装配测试环境） |
| approval / approval_chain / approval_race | 单级审批、三级 any/all 链、超时过期与审批并发竞态 |
| artifact_pagination / artifact_upload_race | 制品分页、同名并发上传竞态 |
| audit | 审计留痕 |
| auth_password | 改密后 token 全端失效 |
| dashboard / dora_drift | 总览聚合、DORA 四指标 + 漂移 |
| dbg_conn | 副本调试连接 |
| deployment_detail / deployment / deployment_recovery / deployment_rollback | 部署运行详情、全流程、approved 孤儿重启恢复、回滚保留存活副本 |
| environment / environment_probe | 环境生命周期、批量探活状态落库 |
| eventbus | 部署事件→Webhook 投递全链 |
| gitlab_repo | 模板仓 CRUD |
| gitops_concurrency | 并发写不同文件互不阻塞 |
| is_production | 生产环境标记行为 |
| jenkins | 流水线配置+构建 |
| leader_election | 选主 failover 后任务恢复 |
| metrics | 部署终态计数正确性 |
| migration_drift | model↔迁移漂移门禁 |
| oauth_role | OAuth2 登录与角色映射 |
| ordering_failpath | 本地失败不触发外调 |
| outbox_dispatcher | 派发失败→退避重试 |
| pipeline_failure / pipeline_open_callback / pipeline_stages | 触发失败诊断、无 token 拒绝、stage 端点 |
| readiness_drain | 探针 503/排空 |
| reencrypt | 密钥轮换全表迁移 |
| registry_webhook | ArgoCD 回调 |
| retention | 保留策略清理 |
| role_seed_backfill / roles_artifacts | 内置角色补种、角色管理+制品权限 |
| rollback_approval / rollback_failpath | 回滚要求审批、回滚 patch 失败收敛 |
| security_validation | 制品路径穿越攻击拒绝 |
| settings_users | 通知设置 |
| sse | SSE 推送部署事件 |
| stale_deployment | 超期在途强制收敛全链 |
| takeover_execute / full_flow / preview / scan / task / helpers | 接管执行、全流程、渲染一致性预览、扫描、任务守卫 |
| token | API Token 生命周期+scope |

### e2e / 压测

`tests/e2e/smoke_test.go`（tag=e2e，CI 独立跑）、`frontend/e2e/smoke.spec.ts`（Playwright）、`tests/k6/`（login / list / deployment-poll 三脚本 + README）。

### 前端测试（45 文件 / 205 用例）

api 层 3（artifacts/client/sse）、stores 1、theme 4、components 16（含 CommandPalette/ApiTokenCard/PodsPanel/PipelinePanel/部署三弹窗/ui 基件）、pages 17、layouts 1、auth（permissions 经 stores 测试）。

### 覆盖缺口汇总

| 缺口 | 严重性 | 说明 |
|:---|:---:|:---|
| RecordsPage（发布记录聚合页）**零测试** | ⚠️ 高 | 核心页面：部署历史+构建记录+回滚入口（🐛7） |
| 设置 7 分区（通知/LDAP/Jenkins/凭证/GitLab 仓/角色/用户）仅 SettingsPage 冒烟 | ⚠️ 中 | 分区交互（表单校验/测试连接按钮）无组件级测试 |
| OAuthCallbackPage、ApplicationEditor、TakeoverHistory、Pod 日志/终端/网络测试 3 组件 | ⚠️ 中 | 无测试；Pod 终端（xterm+WS）是高交互风险面（OAuthCallbackPage 已补测，其余待确认） |
| k8s exec（SPDY/WS 升级）、Ingress 链路、真实集群行为 | ⚠️ | 集成测试用 fake/内存形态，真集群仅靠 e2e 冒烟 |
| platform_events 订阅者（Webhook 签名验证） | 低 | eventbus_test 覆盖投递，HMAC 签名校验逻辑未见独立断言（**需人工确认**） |

---

## 十一、部署清单

### deploy/k8s/（Kustomize base，11 文件）

| 文件 | 内容 | 与代码假设一致性 |
|:---|:---|:---:|
| backend-deployment.yaml | backend 2 副本 Deployment + Service（**端口名 `http` 8080**）；APP_MODE=release（Swagger 关 ✅）、DB_AUTO_MIGRATE=false（走迁移 ✅）、POD_NAMESPACE 注入（选主启用 ✅）、REDIS_ADDR 必配（多副本 ✅）；探针 /healthz /readyz 与 router 一致 ✅；runAsNonRoot/seccomp/caps drop；podAntiAffinity；terminationGracePeriod 40s（与 drain 5s+10s shutdown 兼容 ✅） | ✅ |
| backend-pdb.yaml | PDB 防逐出中断 quorum | ✅ |
| frontend-deployment.yaml | 前端 2 副本 + Nginx Service（/api 反代后端） | ✅ |
| ingress.yaml | TLS Ingress（hosts 由 overlay 注入） | ✅ |
| postgres-statefulset.yaml | PG 15 StatefulSet + PVC + Service；DB_SSLMODE=require | ✅ |
| redis.yaml | Redis Deployment + Service（票据/限流/锁） | ✅ |
| rbac.yaml | ServiceAccount + Role/RoleBinding（Lease CRUD，选主用） | ✅ |
| backup-cronjob.yaml | PG 定时备份（配合 scripts/db-backup） | ✅ |
| restore-job.yaml | 恢复 Job | ✅ |
| secrets.yaml | unideploy-secrets（JWT/加密密钥/DB 密码等，envFrom 挂载） | ✅ |
| kustomization.yaml | base 资源聚合 | ✅ |

### overlays 差异

| 项 | dev | prod |
|:---|:---|:---|
| namespace | unideploy-dev | unideploy-prod |
| 副本 | backend 1 / frontend 1 | backend 2 / frontend 2 |
| 镜像 tag | main 分支别名（CI 推送） | git sha（发布时 kustomize edit set image） |
| Ingress host | unideploy.dev.example.com | unideploy.prod.example.com |
| 资源 | base 默认 | backend requests 提升至 250m/256Mi |

### 监控/告警部署

prometheus（compose/k8s 静态/k8s SD/ServiceMonitor 4 形态 + alerts.yml 9 规则）+ alertmanager（.example 模板，sed 渲染 webhook 地址）；promtool/kubeconform 校验纳入 CI。

### 验证结论

- **ServiceMonitor 端口名验证**：`backend-deployment.yaml:136-139` Service 端口名 `http`、targetPort `http` ✅ **满足** ServiceMonitor README 的"端口名 http"要求。
- 部署清单与代码假设（探针路径/端口、POD_NAMESPACE、APP_MODE、AUTO_MIGRATE、Redis 依赖、graceful shutdown 窗口）逐项一致，无发现漂移 ✅。
- ⚠️ `secrets.yaml` 内容为占位（预期）；镜像 tag 需发布流程填充（dev 自动/prod 手动）。
- ⚠️ base 清单**无 NetworkPolicy**，`/metrics` 网络隔离依赖集群侧策略（🐛4，**需人工确认**集群侧 NetworkPolicy 是否存在）。

---

## 十二、标注汇总

### 🐛 Bug / 风险（8 项，按严重性排序）

| 级 | 位置 | 内容 |
|:--|:---|:---|
| 🐛1 | cmd/repro-decrypt/main.go | 任意密文解密为明文直出 stdout，无审计/无确认/无访问控制；能导出 kubeconfig、ArgoCD Token、镜像凭证明文 |
| 🐛2 | cmd/server/main.go:58-60 | SECRET_ENCRYPT_KEY 未配置时环境密钥明文落库（仅 Warn 不阻断），且此后轮换需依赖 reencrypt（密文为空时无法处理明文存量，**需人工确认**轮换路径） |
| 🐛3 | migrations/0028、0029 | 同号双文件；生产"按序执行"流程顺序依赖字典序，golang-migrate 类工具将报 duplicate version |
| 🐛4 | router /metrics | 无鉴权，仅靠网络层隔离；部署 base 清单未见 NetworkPolicy 强约束（**需人工确认**集群侧策略） |
| 🐛5 | 前端整体 | 审计日志后端 API（/audit-logs + export）无任何前端入口，README 宣传的合规能力无 UI 消费面（**需人工确认**是否有意 API-only） |
| 🐛6 | deploy/prometheus/alerts.yml | platform_events_* 积压/失败指标无告警（通知积压有、事件积压无），事件总线停摆静默 |
| 🐛7 | pages/RecordsPage | 核心聚合页零测试 |
| 🐛8 | README「数据库迁移」 | 计数滞后（写 0001~0036，实际 0038），误导生产执行清单 |

> **P0 修复记录（2026-10-16）**：🐛1 已移除 `cmd/repro-decrypt/` 工具（P0-1，安全加固）；🐛3 已合并 0028/0029 同号文件为 `0028_deployment_and_takeover.sql`、`0029_gitops_and_retry.sql`（P0-3）；🐛8 README 迁移计数已更新为 0001~0038（P0-4）。

### ⚠️ TODO / 未完成（7 项）

| # | 位置 | 内容 |
|:--|:---|:---|
| 1 | artifact/storage.go:48 | OSS/S3 制品存储后端 TODO（显式 ErrUnsupportedStorage）——已落地 `ARTIFACT_STORAGE_BACKEND` 切换，本条待复核 |
| 2 | takeover_service.go:216 | 接管不支持 MR 模式（直写分支替代） |
| 3 | application_values.go:161 | values >1MiB 不支持在线编辑 |
| 4 | main.go:344-358 | 三个 Webhook Token 未配置时路由静默不注册（启动有 Warn） |
| 5 | 前端 16 页面/组件 | 无测试（RecordsPage、设置 7 分区、ApplicationEditor、TakeoverHistory、Pod 三组件等；OAuthCallbackPage 已补测） |
| 6 | credentials 表 | 预留表（制品存储凭证），当前空转 |
| 7 | model/artifact.go:58 | Credential 仅注释级预留（local/oss/s3） |

### 📌 文档未提及（11 项，代码有、文档无）

| # | 内容 |
|:--|:---|
| 1 | `poller` 包：轮询生命周期管理器（R10） |
| 2 | WS/SSE 一次性票据机制（ws_ticket + redis_ticket_store，60s GETDEL） |
| 3 | Pod 网络连通性测试 API（POST /pods/:ns/:name/network-test） |
| 4 | 环境命名空间列举 API（GET /environments/:id/namespaces） |
| 5 | 审计日志查询/导出 API（/audit-logs、/export） |
| 6 | 部署手动同步 API（POST /deployments/:id/sync） |
| 7 | pprof 诊断端口（UNIDEPLOY_PPROF_ADDR） |
| 8 | deploy/macos 本地形态、templates-seed 5 类模板种子（README 目录未单列） |
| 9 | 前端命令面板（CommandPalette ⌘K） |
| 10 | credentials 预留表与 Credential model |
| 11 | gitops/takeover JSONB 扩展列（applications 表 0031/0026） |

---

## 十三、生产就绪评估

| 维度 | 状态 | 缺口 |
|:---|:---:|:---|
| 高可用 | 🟡 基本就绪 | backend 2 副本 + PDB + anti-affinity + Lease 选主 + 失主排空齐备 ✅；Redis 连接失败多副本形态 Fatal 拒启 ✅；⚠️ PG/Redis 为单实例 Deployment/StatefulSet，无自身高可用（PG 依赖备份 CronJob 兜底） |
| 可观测 | 🟡 基本就绪 | 24 指标 + 9 告警 + 结构化日志 + trace_id 贯穿 ✅；🐛6 事件总线积压无告警；SSE 丢弃/pollers/DB 池等 5 指标无告警（已知取舍）；⚠️ 无集中式日志收集方案（zap 落 stdout，依赖集群侧采集） |
| 备份 | 🟢 就绪 | backup-cronjob + restore-job + scripts/db-backup（备份/恢复/验证演练三脚本）+ DEPLOYMENT.md 备份章节 ✅ |
| 安全 | 🟠 有硬缺口 | RBAC 24 权限点 + 归属双层隔离 + AES-GCM 加密落库 + 登录限流 + API Token + 恒时比较 + SSRF 守卫 ✅；🐛1 诊断解密工具、🐛2 密钥明文降级、🐛4 /metrics 暴露面三处安全短板；密钥管理未接 Vault/KMS |
| 容错 | 🟢 就绪 | 在途恢复/超期强杀/互斥索引/失败路径测试（ordering_failpath/rollback_failpath/outbox 重试）+ 重试预算 + fail-closed 回调 ✅ |
| 文档 | 🟡 基本就绪 | 11 篇文档覆盖架构/部署/用户手册/接管 SOP/排障 ✅；🐛8 迁移计数滞后；12 项 📌 未提及能力待文档补齐 |

**结论**：核心链路（部署/构建/审批/回滚/接管/制品）功能完整、测试充分、部署清单与代码一致；上生产前需清掉「十四、上生产前必做」的 6 项 P0（合计约 2.5 天），其中 🐛1/🐛2/🐛3 为安全与数据正确性硬缺口，🟠→🟢 后即可上线。

---

## 十四、上生产前必做（P0）——已全部闭环（2026-11-10 逐项复核）

| # | 任务 | 对应标注 | 状态 |
|:---:|:---|:---:|:---|
| 1 | 加固/移除 `repro-decrypt` | 🐛1 | ✅ 工具已移除（cmd/ 仅剩 server/reencrypt/artifact-migrate） |
| 2 | SECRET_ENCRYPT_KEY 缺失 fail-fast | 🐛2 | ✅ `checkEncryptKey` release 拒绝启动 + 占位串校验（config_test.go TestCheckEncryptKey） |
| 3 | 修复迁移版本号重复 | 🐛3 | ✅ 已合并为单一 0028/0029 文件 |
| 4 | README 迁移计数修正 | 🐛8 | ✅ 已修正；本轮再同步至 0001~0049 |
| 5 | /metrics 鉴权 | 🐛4 | ✅ release 强制 METRICS_TOKEN（P1-6），Prometheus/ServiceMonitor bearer 已接线 |
| 6 | platform_events 告警规则 | 🐛6 | ✅ PlatformEventsPendingBacklog / OldestPendingTooOld / DispatchFailuresHigh 在位（alerts.yml 现 14 条） |

**合计 2.6 天的 P0 清单已清零**（🐛5 审计前端入口、🐛7 RecordsPage 测试仍开放，不阻塞发布）。

---

## 文档维护说明

- 生成本文档：从代码库反向扫描
- 更新时机：重大功能变更后
- 更新方式：重新运行扫描任务，替换本文档
- 对比方式：保留历史版本对比差异
- 责任：平台负责人
