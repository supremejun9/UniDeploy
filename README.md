# UniDeploy — 统一云原生交付平台

<p align="center">
  <strong>面向 Kubernetes（原生 Kustomize GitOps / ArgoCD）与 Docker 主机的企业级自服务交付平台</strong>
</p>

<p align="center">
  <img alt="Version" src="https://img.shields.io/badge/version-v2.0.1-2563eb?style=flat-square" />
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat-square&logo=go&logoColor=white" />
  <img alt="React" src="https://img.shields.io/badge/React-18%20%2B%20TS%205-61DAFB?style=flat-square&logo=react&logoColor=black" />
  <img alt="GitOps" src="https://img.shields.io/badge/GitOps-Native%20Kustomize%20%2B%20ArgoCD-ef7b4d?style=flat-square" />
  <img alt="DevSecOps" src="https://img.shields.io/badge/DevSecOps-11%20DAG%20Nodes-10b981?style=flat-square" />
</p>

<p align="center">
  <a href="#界面预览">界面预览</a> ·
  <a href="#核心能力">核心能力</a> ·
  <a href="#架构总览">架构总览</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="#文档索引">文档索引</a>
</p>

UniDeploy 以**原生 Kustomize 四层强隔离**替代传统共享 Helm 模板黑盒，内置 **11 大原生 DAG 流水线节点**（BuildKit 非特权构建 + 墨菲安全 SCA / CodeQL + MonkeyCode AI / SonarQube DevSecOps 闭环，完全脱离 Jenkins 运行时）、**多服务「先构建再按波次发」组合发版单**与**存量集群 0 重启无损接管**。开发人员通过 Web UI 即可完成「构建 → 安全扫描 → 审批 → 发布 / 跨仓晋升 / 回滚」全流程，无需手写 Kustomize 补丁或维护 ArgoCD Application YAML。

## 界面预览

> 以下均为 UniDeploy v2.0 实际运行界面截图（支持亮/暗色主题切换与内置交互式文档中心）。

### 旗舰官网与实时交互工作台（`/home`）

![UniDeploy 旗舰官网与交互工作台](docs/images/portal-home.png)

### 核心控制台实景

| 交付仪表盘、DORA 四指标与 GitOps 漂移治理 | DevSecOps DAG 运行拓扑（旁路告警直出 + SARIF 汇聚） |
| :---: | :---: |
| ![交付仪表盘与 DORA](docs/images/dashboard.png) | ![DevSecOps DAG 运行拓扑](docs/images/dag-run.png) |
| **可视化 DAG 流水线编排画布（11 大原生节点）** | **组合发版单：先构建再按波次发（自动熔断 / 逆序回滚）** |
| ![可视化 DAG 流水线编排画布](docs/images/dag-editor.png) | ![多服务波次组合发版单](docs/images/release-trains.png) |

<details>
<summary>点击展开：内置 Mintlify 风格在线文档中心（含 7 套交互式架构/演练动图与 ⌘K 检索）</summary>

![内置交互式在线文档中心](docs/images/docs-center.png)

</details>

## 核心能力

| 能力 | 说明 |
| --- | --- |
| 应用部署 | 选择应用与镜像 Tag 一键部署，采用 **v2.0 原生 Kustomize GitOps 单一真相源**（目录 `envs/<env>/<app>/`，通过 `kustomization.yaml` Strategic Merge Patch 锚定目标容器镜像、配额、探针、`env` 与 `configMapGenerator` 配置文件，并强制经 `krusty` 内存试渲染校验与 `HEAD Manifest` 存在性预检）；支持轻量 1 台金丝雀、多服务组合发版单（Release Train）、失败一句话自动根因诊断与发版后 5 分钟稳定观察窗告警；支持双源镜像选择、跨仓 `crane` 同步晋升（Harbor→SWR）、双模式回滚 Diff 预览；应用详情收口为 5 大核心页签（概览与实例 Pods 置顶 / 流水线 / 发布记录 / 配置与密钥 / 应用设置），支持 Pod 实时水位、`--previous` 崩溃日志、`initContainers`、单 Pod 重建与 Web 终端 |
| 流水线与 DevSecOps | **DAG 可视化编排（11 大原生节点）**与 BuildKit 容器化构建（完全脱离 Jenkins 运行时，可选兼容存量 Jenkins）；内置 `java_compile`、`murphysec_scan`、`codeql_scan`（多副本 Redis 分布式并发限流）、`sonarqube_scan`（含无 `java_compile` 时 Java 源码级降级）原生安全质量节点，支持 `warning` 旁路告警与具体原因诊断卡片、SARIF 2.1.0 持久化归档、MonkeyCode AI 审计联动，以及**触发弹窗三项扫描独立开关与单应用四维隔离记忆**；应用构建支持 **仓库内 Dockerfile / 平台构建模板（版本钉住）/ 平台托管自定义 Dockerfile（自动解析 ARG）** 三选一；支持**发布模板库与按环境批量受控下发**、**多环境流水线隔离**（0077）及 **Git Push / Git Tag / Monorepo 路径过滤** |
| 发布记录 | 部署历史与构建记录聚合为「发布记录」页：多维筛选、分页、回滚（先落库后外调，生成 `rollback_from` 新记录），历史已删应用/流水线仍可只读回看 |
| 多环境管理 | dev/test/staging/prod 多集群登记（kubeconfig / ArgoCD Token AES-256-GCM 加密落库），连通性测试，两段式「接入环境」预检与显式绑定，生产环境角色限制 |
| 审批流 | **S4 统一审批中心**（部署审批与 DAG 审批节点统一接入待审批页、侧栏角标与 SSE 推送）；单级 / 多级审批链（any/all 模式）、**多角色并集匹配**、48h 超时自动过期、回滚可独立要求审批；钉钉 / 飞书 / 企业微信通知 |
| 仪表盘与 DORA | 总览统计、7 天趋势、环境健康、**最近活动**时间线；DORA 四指标（部署频率 / 前置时长 / MTTR / 变更失败率）；**三层 GitOps 漂移治理**（managedFields 漂移归因与旁路写入告警 / 一键回填集群配置到 Git / 免管字段透传 ArgoCD `ignoreDifferences`） |
| 存量应用接管 | 独立一级入口「接管工作台」与详情页「`+ 接入环境`」：扫描集群存量 `Deployment` / `StatefulSet` / `CronJob` → 清洗为原生 YAML + `kustomization.yaml` → `krusty` 首同步零差异校验（保证现网 Pod 0 重启）→ GitLab `envs/<env>/<app>/` 原子写入 → ArgoCD 纳管；支持任务明细**跨页全选 / 一键批量同步**（5 并发受控推进 + 接管后变更预警）；内置 **深度护栏**（HPA 副本免管兼容、明文敏感 env 含 URI/JVM 参数拦截、sidecar 隔离、关联 `Service/Ingress` 导入与 5 重共享 ArgoCD 防撞校验） |
| 制品管理 | 制品仓库上传 / 下载 / 检索，SHA256 校验，权限点隔离（默认关闭，需设 `ARTIFACTS_ENABLED=true` 启用） |
| 安全与合规 | RBAC（24 权限点）+ 应用成员归属双层隔离、登录限流、**审计日志 Web UI 与防 CSV 公式注入导出**（30+ 写路由可靠 outbox 留痕）、轻量用户搜索目录（`GET /api/v1/users/options`）、个人 API Token、密钥轮换工具 |
| 平台事件 | 事件总线驱动：SSE 实时推送、出站 Webhook（HMAC-SHA256 签名 + `OUTBOUND_WEBHOOK_ALLOWLIST` 内网白名单放行）、通知 outbox（失败退避重试） |

## 页面导览

登录后侧边栏：**仪表盘**（默认首页）· **应用管理**（含项目组筛选与多环境版本矩阵视图）· **部署控制台** · **组合发版单**（`/release-trains`）· **发布记录** · **待审批**（含配置变更渲染 Diff）· **接管工作台**（`/takeover`，运维/管理员专属）· **制品管理**（默认关闭，受 `ARTIFACTS_ENABLED=false` 控制）· **环境管理** · **系统设置**（通知 / 平台设置 / LDAP / Jenkins / **安全扫描集成** / **GitOps 配置仓库** / 镜像凭证 / 构建凭证 / 基础镜像 / 构建模板 / 流水线模板 / 角色管理 / 用户管理 / 审计日志，按权限显隐）。

## 架构总览

```mermaid
flowchart LR
    user["开发者 / 运维 / 审批人"]
    subgraph unideploy["UniDeploy"]
        fe["Web UI (React)"]
        be["Backend (Go, 双副本 + Lease 选主)"]
    end
    subgraph deps["数据与状态（内置自动创建或外置可插拔）"]
        pg[("PostgreSQL 15 (强制 TLS)")]
        rd[("Redis 7 (AOF + PVC)")]
        s3[("对象存储 S3 / MinIO")]
    end
    git["GitLab（GitOps 配置仓 envs/<env>/<app>/）"]
    registry["镜像仓库（Harbor / 华为云 SWR）"]
    jenkins["Jenkins（可选构建）"]
    argocd["ArgoCD"]
    k8s["目标 K8s 集群"]
    notify["钉钉 / 飞书 / 企业微信"]

    user --> fe --> be
    be --> pg
    be --> rd
    be --> s3
    be --> git
    be --> registry
    be --> jenkins
    be --> argocd
    be --> k8s
    be --> notify
    argocd --> k8s
```

- **leader 副本**（K8s Lease 选主）：部署/构建恢复、DAG 租约接管、审批过期、outbox/事件派发、保留清理、终态 reconciler、环境探活等后台任务单 leader 执行
- **全部副本**：无状态 HTTP / WS / SSE 服务；未配置 Redis 或非 K8s 环境自动降级单实例
- 全套架构图（系统上下文 / 组件分层 / 部署链路时序 / 部署与审批状态机 / ER / 部署拓扑等 12 张，mermaid）见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)

## 快速开始

### macOS 本地一键启动（开发/演示）

```bash
./deploy/start-local.sh   # 检测/拉起 Docker，构建前后端，compose up，就绪后自动开浏览器
./deploy/check-frontend.sh   # 页面资源与代理连通性自检
```

### 一键部署（Docker Compose / K8s 双形态，推荐）

仅维护唯一配置文件 `deploy/unideploy.yaml`（通过 `mode: compose | k8s` 选择部署形态；PostgreSQL / Redis / S3 / 监控默认自动创建，改为 `external: true` 即直连外部已有中间件）：

```bash
git clone <仓库> && cd UniDeploy
cp deploy/unideploy.yaml.example deploy/unideploy.yaml
./deploy/unideployctl.sh preflight   # 环境、端口与外置中间件预检
./deploy/unideployctl.sh install     # 一键装机（首次自动生成 .unideploy.secrets）
```

完整部署（单机 Compose / 原生 systemd + Nginx / K8s Kustomize + `deploy/components/*` / 常驻 `buildkitd` 服务池 / HTTPS / 备份恢复）见 **[docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)** 与 **[docs/V2_ARCHITECTURE_UPGRADE_PLAN.md](docs/V2_ARCHITECTURE_UPGRADE_PLAN.md)**。

### 本地开发

前置要求：Go 1.26+、Node.js 20+、PostgreSQL 15+。

```bash
# 后端
cd backend
cp .env.example .env          # 本地与前端 Vite 联调建议将 SERVER_PORT 设为 8081（对齐 vite.config.ts 代理）
go run ./cmd/server           # 首次启动自动执行内嵌 SQL 迁移并创建管理员 admin/admin123
curl http://localhost:8081/healthz

# 前端
cd frontend
npm install
npm run dev                   # http://localhost:5173，/api 经 Vite 代理转发到 localhost:8081
```

使用 `admin / admin123` 登录（仅开发环境默认值，通过 `INIT_ADMIN_*` 修改）。

## 技术栈

- **后端**：Go 1.26 / Gin / GORM / PostgreSQL 15+ / `krusty`（纯内存 Kustomize 渲染校验）/ `crane`（无特权跨仓镜像同步）/ golang-jwt v5 / zap / go-redis v9 / client-go（含 leader election）/ Prometheus client
- **前端**：React 18 / TypeScript 5 / Vite 5 / Ant Design 5 / Zustand / TanStack Query / React Router 6（路由懒加载 + vendor 分包）/ ECharts / xterm.js / EventSource（SSE）
- **基础设施**：Docker Compose（可插拔 Profiles）、Kubernetes（无状态核心 Base + `deploy/components/*` 可插拔有状态组件 + `unideploy-builds` 独立构建池/常驻 `buildkitd`）、Prometheus + Alertmanager + `alertgw` + Grafana

## 目录结构

```
UniDeploy/
├── backend/                      # Go 后端
│   ├── cmd/server/               # 入口 main.go（装配、优雅退出、leader 任务）
│   ├── cmd/reencrypt/            # 密钥轮换工具（9 表 SECRET_ENCRYPT_KEY 单事务迁移，支持 --dry-run）
│   ├── cmd/artifact-migrate/     # 制品存储迁移与 SHA256 对账工具（local -> S3）
│   ├── internal/                 # 业务实现（34 模块：kustomize/argocd/jenkins/k8s/registry/gitlab/
│   │                             #   takeover/eventbus/poller/leader/dashboard/handler/service/
│   │                             #   repository/model/router/middleware/metrics/netguard 等）
│   ├── pkg/                      # 通用库（crypto/database/errx/jwtx/logger/response/rt/safego）
│   ├── migrations/0001~0090     # 89 个幂等迁移脚本（0050 历史缺号；v2.0 0085~0090 含原生 Kustomize/项目组/加密 Secret/组合发版单/DevSecOps 安全扫描）
│   └── tests/                    # integration（真实 PG + 模拟 K8s/ArgoCD/Jenkins）/ e2e 冒烟
├── frontend/                     # React 前端（Vite 构建，src/{api,components,pages,router,stores,types}）
├── deploy/                       # 一键部署与基础设施清单
│   ├── unideploy.yaml.example    # v2.0 唯一主配置模板（mode: compose|k8s + 四大中间件内外置可插拔）
│   ├── unideployctl.sh           # 全生命周期运维 CLI（preflight/install/upgrade/status/logs/stop/restart/uninstall/backup/restore/offline-bundle/install-buildkitd）
│   ├── prepare-images.sh         # 基础辅助镜像本地制备（minio / git-curl:v1 / alpine-ssh:v1 / alertgw:local，支持多镜像源回退）
│   ├── docker/                   # 本地可封装辅助与 DevSecOps 扫描器 Dockerfile（alertgw / minio / git-curl / alpine-ssh / scanners/*）
│   ├── docker-compose.yml        # Compose Profiles（按需启停 builtin-postgres/redis/s3/monitoring）
│   ├── components/               # K8s 可插拔有状态组件（postgres/redis/minio/monitoring，含 Redis PVC 与 Grafana 自动供应）
│   ├── k8s/                      # Kustomize 无状态核心 Base + 独立 native-builder* / buildkitd-daemon / target-cluster-rbac
│   ├── overlays/{dev,prod}       # 环境差异化配置（prod 含 HPA）
│   └── prometheus/ alertmanager/ # 抓取配置 + 告警规则（promtool 校验进 CI）
├── scripts/                      # check-go-coverage.sh / db-backup / test-db-backup-cronjob.sh 等
└── docs/                         # 产品、架构（V2_ARCHITECTURE_UPGRADE_PLAN.md）与运维文档（见下方索引）
    └── archive/                  # 已完成记录归档（演练记录/评审结论/SDD 计划，只留痕不维护）
```

## 文档索引

| 文档 | 内容 |
| --- | --- |
| [docs/BUILD_DOCKERFILE_GUIDE.md](docs/BUILD_DOCKERFILE_GUIDE.md) | **应用构建与 Dockerfile 三种方式完全指南**（仓库文件 / 平台模板 / 自定义内容 + Java/前端/Go/Python 样例） |
| [docs/PORTABLE_IMAGES_AND_YAML_GUIDE.md](docs/PORTABLE_IMAGES_AND_YAML_GUIDE.md) | **跨环境镜像完备性核查与基础 YAML 模板指南**（全量镜像本地 Dockerfile 封装、纯内网离线迁移、可选业务 HPA/PDB/ServiceMonitor 样例） |
| [docs/DAG_NODE_REFERENCE.md](docs/DAG_NODE_REFERENCE.md) | **DAG 11 大节点 config 字段参考手册**（含 `java_compile` / `murphysec_scan` / `codeql_scan` / `sonarqube_scan` 与 `warning` 语义） |
| [docs/V2_ARCHITECTURE_UPGRADE_PLAN.md](docs/V2_ARCHITECTURE_UPGRADE_PLAN.md) | **v2.0 架构重构与产品演进完整方案**（Kustomize GitOps、多环境隔离、加密 Secret、组合发版单、一键部署与 UAT 零中断重装手册） |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | 架构文档 + 全套 mermaid 架构图（上下文/组件/时序/状态机/ER/部署拓扑/备份链） |
| [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) | 部署文档：Compose / 原生 systemd / K8s、HTTPS、备份恢复、告警验证、安全清单 |
| [docs/UAT_LAUNCH_PLAN.md](docs/UAT_LAUNCH_PLAN.md) | UAT 投产线与 UAT/生产双线口径 |
| [docs/PRODUCTION_READINESS_PLAN.md](docs/PRODUCTION_READINESS_PLAN.md) | 生产就绪总路线图（E1～E7 门槛与逐项落地状态） |
| [docs/USER_GUIDE.md](docs/USER_GUIDE.md) | 用户手册：页面操作指引 |
| [docs/APP_ONBOARDING.md](docs/APP_ONBOARDING.md) | 应用接入 Onboarding：接入前清单、步骤与验收 |
| [docs/WEBHOOK_EVENTS.md](docs/WEBHOOK_EVENTS.md) | 出站 Webhook / 事件契约：topic、payload、HMAC 验签、重试语义 |
| [docs/UPGRADE_RUNBOOK.md](docs/UPGRADE_RUNBOOK.md) | 平台自身升级 Runbook：前置检查、备份、回滚 |
| [CONTRIBUTING.md](CONTRIBUTING.md) | 开发与提交规范、测试约定 |
| [frontend/DESIGN.md](frontend/DESIGN.md) | 前端设计规范：令牌、组件、暗色、测试坑 |
| [docs/TAKEOVER_OPERATIONS.md](docs/TAKEOVER_OPERATIONS.md) | 存量应用导入（接管）运维与端到端手动验证手册 |
| [docs/TAKEOVER_GO_LIVE_CHECKLIST.md](docs/TAKEOVER_GO_LIVE_CHECKLIST.md) | 存量应用导入上线检查清单 |
| [docs/MULTI_REPLICA_VERIFICATION.md](docs/MULTI_REPLICA_VERIFICATION.md) | 多副本部署验证操作手册 |
| [docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md) | 故障排查手册 |
| [docs/RESTORE_DRILL.md](docs/RESTORE_DRILL.md) | 备份恢复演练记录（季度持续追加） |
| [docs/K6_BASELINE.md](docs/K6_BASELINE.md) | k6 性能回归基线 |
| [docs/PLATFORM_SNAPSHOT.md](docs/PLATFORM_SNAPSHOT.md) | 平台全景快照（模块/迁移/端点/指标/测试矩阵） |
| [docs/PIPELINE_DAG_DESIGN.md](docs/PIPELINE_DAG_DESIGN.md) | 流水线 DAG 设计（已实现） |
| [docs/api-token-example.md](docs/api-token-example.md) | 个人 API Token 调用示例 |
| [CHANGELOG.md](CHANGELOG.md) | 版本变更记录 |
| [docs/archive/](docs/archive/) | 已完成记录归档（演练/评审/SDD 计划，只留痕） |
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
| 应用与配置 | `GET|POST /api/v1/applications`、`GET|PUT|DELETE /api/v1/applications/:id`、`GET .../environments/:envId/preflight`、`POST .../environments`、`/api/v1/applications/:id/environments/:envId/{configs,secrets}`、`/api/v1/project-groups` |
| 部署与发版单 | `POST /api/v1/deployments`、`GET .../:id/status`、`POST .../:id/{sync,rollback,promote}`、`/api/v1/release-trains` |
| 审批 | `GET /api/v1/approvals/pending`、`GET .../:id/approval`、`POST .../approval/{approve,reject}` |
| 流水线 | `POST /api/v1/pipelines/:id/build`、`GET /api/v1/pipeline-runs/:id/{status,logs}`、`GET|POST /api/v1/settings/pipeline-templates/:id/batch-{targets,apply}` |
| 仪表盘 | `GET /api/v1/dashboard/{overview,trends,environments,activity,dora,drift}` |
| 接管 | `GET /api/v1/takeover/scan`、`POST /api/v1/takeover/{preview,execute}`、`POST /api/v1/takeover/tasks/:id/{sync,retry}`、历史清理只读核验 |
| 制品 | `GET|POST /api/v1/artifact-repositories`、上传/下载/删除制品（默认关闭，`ARTIFACTS_ENABLED=true` 开启） |
| 管理 | 用户 / 用户搜索目录（`GET /api/v1/users/options`）/ 角色 / LDAP / 通知 / 构建与镜像凭证 / GitOps 模板仓库 / 基础镜像 / 构建模板 / 审计日志 / API Token |
| 事件 | `GET /api/v1/events/stream`（SSE）、出站 Webhook（HMAC 签名） |
| Webhook | `POST /api/v1/webhooks/{argocd,jenkins,git}` |

## 安全设计

- 密码 bcrypt 哈希；**短效 JWT + jti 会话吊销**：登出即 401、续期轮换、禁用/改密按策略全量吊销，Redis 故障鉴权 fail-closed（503）；WS 票据同口径校验
- OAuth2 以 issuer + subject 唯一绑定外部身份，同名不串号、改名不新建账号；**LDAP 软删防复活**：管理员软删的 LDAP 账号在同步与登录链路均不会自动重建复活
- 敏感字段（环境 kubeconfig / ArgoCD Token、GitLab Token、镜像与构建凭证、部署主机密码/私钥、应用业务加密 Secret、系统设置 LDAP/通知密钥、DAG 节点凭证与 `webhook_url` 共 **9 张表**）全部 AES-256-GCM 加密落库，接口只写不回显；业务 Secret 严禁入 Git，经目标集群零读权限 SSA（`FieldManager: unideploy-app-<appID>`, `Force: false`）直推；密钥轮换用 `cmd/reencrypt`（支持 `--dry-run`，单事务原子回写）
- RBAC（24 权限点）+ 项目组继承/应用成员归属 + 环境级控版角色三层权限矩阵：非成员对应用维度全链路接口统一 404（不泄露存在性）；生产部署/回滚按显式权限判定，未知角色默认拒绝；普通登录用户可通过轻量搜索目录 `GET /api/v1/users/options` 按关键词检索成员/审批人（不暴露全量用户管理信息）
- 登录限流：账号 + IP 双维度，5 次失败锁 15 分钟；配置 Redis 后多副本共享；反向代理后部署必须配置 `TRUSTED_PROXIES`（逗号分隔可信代理 IP/CIDR），避免所有人共享代理 IP 触发误限流
- 出站外呼统一 `netguard` 三段校验（入口 / 重定向 / 拨号）：内网、回环、云元数据、CGNAT、DNS rebinding 全拒绝；内网自建镜像仓库经 `REGISTRY_ALLOW_PRIVATE_ENDPOINTS=true` 放行，内网出站 Webhook 经 `OUTBOUND_WEBHOOK_ALLOWLIST` 按最小 CIDR/IP/主机名精准放行
- release 模式配置强校验：DB TLS sslmode、S3 凭证、`DB_PASSWORD` / `INIT_ADMIN_PASSWORD` / `JWT_SECRET` / `METRICS_TOKEN` / `REDIS_PASSWORD` 弱默认或占位值、`JWT_TTL > 24h`、`OAUTH2_ISSUER` 缺失、通知 Webhook 非 `https://`、`OUTBOUND_WEBHOOK_ALLOWLIST` 非法条目，以及非法 bool/int/duration 环境变量一律 fail-fast 拒绝启动
- 生产环境 Pod 读写权限分离：只读日志（含 `--previous` 崩溃日志、`initContainers`）与诊断事件按 RBAC `pods:logs` 放行；高危在线终端（`exec`）与网络探测（`network-test`）默认全局关闭，需显式开启环境 `allow_pod_exec` 或全局 `POD_PROD_OPERATIONS_ENABLED=true` 并具备 `pods:exec` 权限
- 审计走可靠 outbox（请求内同步入队、幂等投递、退避补派、积压指标），覆盖 30+ 写路由（含失败操作）与 API Token 首次使用；提供 Web 审查页与防 CSV 公式注入导出；保留天数可配
- 所有 Webhook / 回调令牌恒时比较，未配置一律 401；Webhook 投递按投递 ID 重放防护；OAuth2 state 防 CSRF

## 测试与质量

```bash
# 后端（默认并行，每测试包独立 schema ut_<pkg>，见 internal/testdb）
cd backend && go vet ./... && go test ./... && go test -tags=e2e ./tests/e2e

# 前端
cd frontend && npm run lint && npm test && npm run build
```

- 测试库默认连 `postgres://unideploy:unideploy@localhost:5432/test_db`（可用 `TEST_DB_URL` 覆盖）；每测试包持 advisory lock 重置独立 schema（`ut_service`/`ut_integration`/`ut_e2e` 等），迁移失败判致命、库不可达才跳过——**不再需要 `-p 1` 串行**
- 集成测试（`backend/tests/integration`）走完整 HTTP 栈（真实 PG + 模拟 K8s/ArgoCD/Jenkins）
- schema 漂移门禁：同一模型分别跑 SQL 迁移与 GORM AutoMigrate，逐表比对，漂移即 CI 失败
- e2e 冒烟（`backend/tests/e2e`）：进程内全链路 登录 → 构建 → 审批 → 部署 → 回滚，纳入发布门禁
- 前端：Vitest 单测（103 文件 / 813+ 用例）+ Playwright 冒烟（`frontend/e2e`）
- CI（`.github/workflows/ci.yml`）：gofmt / golangci-lint / go vet / govulncheck / trivy / `-race` 默认并行测试 / 漂移比对 / 覆盖率门禁 / promtool、`kubeconform -strict`（全 overlay + 5 份独立 K8s 清单 + `unideployctl.sh --render-only` 渲染冒烟 + 负向样例）与备份脚本 32 项回归 / 前端 lint+test+build / npm audit 阻断；E2E 门禁通过后 `main` 才构建推送 GHCR 镜像
- 当前基线（v2.0.0，迁移 `0001~0090`）：后端全包单测 + 全量集成测试 + `-race` 并行全绿；前端 Vitest + tsc + eslint 0 错误

## 数据库迁移

- 开发、compose、生产统一使用内嵌 SQL 迁移：默认 `DB_AUTO_MIGRATE=false`、`DB_MIGRATE_ENABLED=true`，启动时按 `schema_migrations` 只执行未应用版本；多副本启动由数据库 advisory lock 串行化
- `DB_AUTO_MIGRATE=true` 会拒绝启动；GORM AutoMigrate 仅供测试建库与模型漂移比对。仅当 schema 由外部流程管理时，才显式设置 `DB_MIGRATE_ENABLED=false`
- 无版本表的存量库首次接管会重放全部历史 SQL，包括数据回填；升级前备份并在数据库副本演练，详见部署文档「数据库迁移」
- 新增表/字段必须同时补迁移文件，漂移门禁测试与 CI 会拦截不同步的改动

## 在途记录清理策略

- 部署记录停留在 pending/running/approved 超过 `DEPLOYMENT_STALE_THRESHOLD_DAYS`（默认 7 天，0=关闭）即视为悬挂：进程多次重启后轮询跟踪已丢失，记录会永久占用「同应用同环境仅一条在途」互斥索引，导致该应用该环境无法再发起部署
- leader 后台扫描器每 1 小时执行一轮（`deployment.staleActiveCleaner`）：超期记录强制收敛为 failed（条件写，与并发轮询/Webhook 先到者生效）、落 finished_at，并经 `deployment.failed` 事件发送终态通知（钉钉/飞书/Webhook/SSE 与正常终态同链路）
- 正常中断恢复由 `deployment.recoveryScanner`（60s，发现 42）先行收敛孤儿记录：started_at 已写走幂等 apply-and-track 恢复，未写超 pollTimeout 收敛 failed 释放互斥；staleActiveCleaner 降级为最后兜底
- 超期基准取 `COALESCE(started_at, created_at)`：`started_at` 仅在真正开始执行后写入，审批中/待执行的记录按创建时间兜底判定
- pending_approval 不在此清理范围：审批单由审批超时扫描（`APPROVAL_EXPIRE_HOURS`）按审批时限收敛
- 该机制释放存量在途记录对 `git_ops_image` 轮询匹配字段的依赖（部署链路统一化第二步 C），新部署已不再写该字段

## 路线图

- **v2.0 已落地**：原生 Kustomize GitOps（`envs/<env>/<app>/` + `krusty` 试渲染）、跨仓 `crane` 同步晋升与 Digest 校验、生产配置变更审批 Diff、加密业务 Secret 零读 SSA、轻量 1-Pod 金丝雀、多服务组合发版单（Release Train）、非生产定时自动休眠（FinOps）、常驻 `buildkitd` 守护池及 `unideployctl.sh` 双形态一键部署；方案见 [docs/V2_ARCHITECTURE_UPGRADE_PLAN.md](docs/V2_ARCHITECTURE_UPGRADE_PLAN.md)
- **UAT 重装与无损重纳管**：按 [docs/V2_ARCHITECTURE_UPGRADE_PLAN.md](docs/V2_ARCHITECTURE_UPGRADE_PLAN.md) §10.3 六步零停机手册切换；双线口径见 [docs/UAT_LAUNCH_PLAN.md](docs/UAT_LAUNCH_PLAN.md)
- **生产环境收口**：E2 企业 CA → E3 真异地对象存储 → E6 有状态组件可用性决策；见 [docs/PRODUCTION_READINESS_PLAN.md](docs/PRODUCTION_READINESS_PLAN.md)
- **后续演进**：基于流量网关的渐进式蓝绿/权重金丝雀（Argo Rollouts）、PR 临时预览环境
