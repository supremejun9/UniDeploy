# UniDeploy 平台全景快照

> **快照版本**：v2.2（基于 2026-12-21 代码库状态，`master @ d10a1e82`（v1.4.0））
> **生成方式**：从代码库反向统计（不依赖历史文档），逐项核对模块/迁移/端点/指标/CI/测试
> **用途**：给新人和评审一个「平台现在长什么样」的准确全景；细粒度设计见 [ARCHITECTURE.md](ARCHITECTURE.md)，逐项门槛见 [PRODUCTION_READINESS_PLAN.md](PRODUCTION_READINESS_PLAN.md)

## 1. 总量统计

| 维度 | 数值 |
|---|---|
| 后端 Go 文件 / 行数 | 568 / 143,718（含测试：业务 78,958 + 测试 64,760） |
| 后端内部模块（internal/） | 32 |
| 通用库（pkg/） | 9（crypto / database（含词法安全 SQL 切分器与迁移器）/ errx / jwtx / logger / response / rt / safego 等） |
| SQL 迁移 | 78 个（0001～0079，缺 0050 历史永久缺号，`embed.go` 内嵌，见 `backend/migrations/README.md`） |
| API 路由注册 | 187 条（`/api/v1`，Gin） |
| handler 文件 | 29 |
| DAG 执行器 | 7（shell / git_clone / buildkit / argocd_deploy / ssh_deploy（默认关闭） / notify / approval） |
| Leader 周期/长驻任务 | 16（见 §5） |
| Prometheus 指标 | 30 个 `unideploy_*`（见 §6） |
| 前端 TS/TSX 文件 / 行数 | 277 / 53,783 |
| 前端页面模块（pages/） | 58 文件（含拆分后的 dashboard/application/pipeline/environment 子模块） |
| 前端组件测试 | 91 文件 / 776 用例（Vitest，2026-12-21 基线） |
| 后端测试 | 36 包单测 + 全量集成测试 + `-race` 默认并行全绿（2026-12-21 基线） |
| CI Job | backend / frontend / e2e / config-scan / build-images（5 个） |
| 部署形态 | Docker Compose（9 服务，含 `alertgw`）· K8s Kustomize（base + dev/prod overlay，prod 含 HPA 与 Redis PVC+Recreate）· 原生 systemd |
| Helm 模板种子 | 4 套（java-springboot / go-generic / node-generic / generic） |

## 2. 核心能力清单（含 S1～S13 演进）

| 能力 | 关键实现 | 状态 |
|---|---|---|
| 应用部署（S5 纯 GitOps） | **Git 优先**更新对应环境 `values.yaml` 并自动清除 ArgoCD `image.tag` 参数覆盖；5s 轮询 + Webhook + reconciler 三入口统一目标镜像判定（spec tag ∧ live images）；普通应用删除支持按环境实时清理 ArgoCD/GitOps | ✅ |
| 两段式接入环境与部署配置 | `preflight` + `bind` 两段式预检与显式绑定；`application_gitops_bindings` 多环境绑定表（0068/0079 权威解析，废除 `scopeAppToTargetEnv`）；应用级 Pod 网络测试与生产 `POD_PROD_OPERATIONS_ENABLED` 全动作保护 | ✅ |
| 回滚 | 先落库 `rollback_from` 新记录再执行；回滚可独立要求审批 | ✅ |
| 统一审批中心（S4） | 部署审批与 DAG 审批节点统一汇入「待审批」中心、侧栏角标与 SSE 推送；单/多级审批链（any/all）、**多角色并集匹配**、审批人搜索联想、超时过期、终态守卫、悬挂审批单清理器 | ✅ |
| 存量应用接管（独立工作台） | 独立一级入口 **「接管工作台」**（`/takeover`）；只读扫描 → values 反推（含 `selectorLabels`/`selectorOmitApp`/`extraPodAnnotations`/`podTemplateName`）→ 渲染一致性校验 → GitLab 原子写入 → ArgoCD 纳管；**深度护栏**（HPA 冲突与探测失败 fail-closed、明文敏感 env 含 URI/JVM 参数阻断、伴生工作负载告警、sidecar 提示）；**批量外部回滚已暂停**（409），改为原任务明细只读核验收尾；`takeover_items` 归属列转原生 UUID（0078） | ✅ |
| 多环境流水线与 DAG（0077） | 按「应用 × 环境」独立隔离流水线 + Git Push 分支过滤；Jenkins 与 DAG 双引擎（新建界面隐藏单节点原生构建，历史只读回看）；7 种节点（`ssh_deploy` 默认关闭）、顶部工具栏撤销/重做、运行详情三形态互通（S6） | ✅ |
| DAG 可靠性与构建治理 | 运行定义冻结（0052）、租约单执行者 + fencing（0053）、`argocd_deploy` 幂等键（0054）及运行时 `ApplicationID`/`EnvironmentID` 防篡改护栏；**构建模板版本快照**（0074）；`buildkit` 补 `context_dir` / `build_credential_ids`；`pollTimeout` 随 `BUILD_TIMEOUT_MINUTES + 5m` 热更新 | ✅ |
| 凭证中心收敛（S2） | 代码克隆凭证统一收敛至「构建凭证 → Git Token」，模板仓更名「GitOps 模板仓库」；移除历史死表 `credentials`（0075）；构建配置（镜像仓/Dockerfile/模板版本）按环境隔离（0066/0074） | ✅ |
| 仪表盘与三层漂移治理 | 总览/7 天趋势/DORA 四指标/环境健康/**最近活动**；漂移治理三层：managedFields 漂移归因与旁路写入告警 / 一键回填集群配置到 Git / 免管字段透传 ArgoCD `ignoreDifferences` | ✅ |
| 制品库 | 仓库/制品 CRUD、SHA256 校验、S3/local 双后端、软删同名重建（0076）、删除同事务收敛、墓碑 GC；默认关闭（`ARTIFACTS_ENABLED=false`） | ✅ |
| 多环境 | kubeconfig/ArgoCD Token 加密落库、连通性测试、显式 `is_production` 门禁（无名称推断）；按环境绑定独立成行，毕业不消失；目标集群最小 RBAC 见 `deploy/k8s/target-cluster-rbac.yaml` | ✅ |
| 认证与用户目录 | 账号密码 / LDAP（含**软删防复活**与集成级 fake 测试）/ OAuth2（issuer+subject 绑定）/ 个人 API Token（SHA256）；轻量用户搜索目录 `GET /api/v1/users/options` 支持成员与审批人自助搜索 | ✅ |
| 会话与反代保护 | 短效 JWT（默认 8h，硬上限 24h）+ jti 吊销（登出即 401、续期轮换）、WS 一次性票据、Redis 故障 fail-closed；`TRUSTED_PROXIES` 反代来源 IP 识别防限流误杀 | ✅ |
| 审计（S9） | 可靠 outbox（0055）：同步入队、dedupe 幂等投递、退避补派、积压/终态 failed 指标；提供 **审计日志 Web UI** 与防 CSV 公式注入导出 | ✅ |
| 事件总线与通知 | `platform_events` outbox：SSE 实时推送（含 S4 审批与节点日志）、出站 Webhook（HMAC + 重放防护 + `OUTBOUND_WEBHOOK_ALLOWLIST` 白名单放行）、钉钉/飞书/企微通知 outbox | ✅ |
| 监控告警（E4 已闭环） | 30 指标 + compose/k8s 双规则集（14+5 条）+ **`alertgw`** 告警适配层（含 `ALERTGW_SHARED_TOKEN` 鉴权），UAT 故障注入与企微真实群机器人送达闭环验证通过 | ✅ |
| 备份恢复与变更窗口（E7 已闭环） | CronJob pg_dump→PVC→S3（rclone），失败语义独立、恢复走产品 restore-job；E7 变更窗口与恢复演练已拍板并实测通过 | ✅（真异地 E3 待生产对象存储到位） |
| 测试隔离 | `internal/testdb`：每包独立 schema（`ut_<pkg>`）+ advisory lock 重置，CI 默认并行 `-race` | ✅ |
| SSRF 防护 | netguard 三段校验（入口/重定向/拨号），内网/回环/元数据/CGNAT/DNS rebinding 全拒；内网 Harbor 与内网 Webhook 分别由 `REGISTRY_ALLOW_PRIVATE_ENDPOINTS` 与 `OUTBOUND_WEBHOOK_ALLOWLIST` 精准放行 | ✅ |
| 配置强校验 | release 拒绝弱默认/占位凭据（DB/Admin/S3/JWT/Metrics/Redis）、`JWT_TTL > 24h`、非法 DB sslmode、非 `https://` 通知 Webhook、非法 `OUTBOUND_WEBHOOK_ALLOWLIST` 与非法 bool/int/duration 环境变量（fail-fast） | ✅ |

## 3. 模块地图（backend/internal，32 个）

| 分层 | 模块 | 一句话职责 |
|---|---|---|
| 接入 | `router` `handler` `middleware` `docs` | 路由与 Swagger、REST/SSE/WS 处理器、JWT+RBAC+限流+审计+票据 |
| 业务 | `service` `dashboard` `takeover` | 部署/审批/回滚/恢复/制品/流水线服务（核心 service 同包按领域拆分）、DORA 与漂移归因、存量接管与深度护栏 |
| 流水线 | `pipeline`（engine + executors）`native` | DAG 引擎与 7 执行器、原生构建 Job 装配（K8s Job） |
| 集成 | `argocd` `gitops` `gitlab` `jenkins` `k8s` `registry` `webhook` `poller` | 外部客户端、Application 渲染、模板仓写入、状态轮询 |
| 数据 | `repository` `model` `storage` `artifact` `artifactmigrate` `reencrypt` | GORM 仓储、S3 双客户端（workspace/artifacts）、密钥再加密 |
| 平台 | `leader` `graceful` `eventbus` `notification` `metrics` `config` `netguard` `ldap` | K8s Lease 选主、优雅排空、事件 outbox、通知、指标、配置校验、SSRF、LDAP |
| 质量 | `testdb` | 每包独立 schema 测试隔离 |

前端分层：`src/{api,components,pages,router,stores,types,theme,utils}`；核心页面（`Dashboard` / `ApplicationDetail` / `PipelineEditor` / `Environments`）均已按子模块拆解。

## 4. 迁移清单（78 个，0001–0079，缺 0050）

| 版本 | 内容 |
|---|---|
| 0001–0005 | 初始建表、phase2/3 阶段扩展 |
| 0006–0009 | 审批、phase3.6/3.7、Pod 凭据 |
| 0010–0012 | deleted_at 修复、token_version、部署在途互斥 |
| 0013–0016 | 通知 outbox、回滚独立审批、is_production、审计日志 |
| 0017–0020 | deleted_at 补修、制品版本唯一、活动索引、应用成员 |
| 0021–0024 | 流水线失败详情、保留策略、platform_events、API Token |
| 0025–0028 | 多级审批链、接管、接管登记、部署与接管扩展 |
| 0029–0032 | GitOps 重试、位置选项索引、应用 GitOps、镜像仓项目 |
| 0033–0036 | 运行状态索引、部署 started_at、接管条目状态、审计 action |
| 0037–0041 | 部署配置快照、force 标记、原生构建、构建凭证、基础镜像 |
| 0042–0044 | DAG 数据模型、节点归档、流水线审批 |
| 0045–0049 | platform_events/部署/接管性能索引、审批 order 校验 |
| 0051–0055 | OAuth 身份绑定（0050 历史永久缺号）、DAG 快照冻结、运行租约、部署幂等键、审计 outbox |
| 0056–0068 | 构建模板、接管毕业/操作状态、部署目标、构建镜像预留（+catchup）、应用删除、生命周期重试、接管登记评审、流水线审批尝试、环境级构建配置、节点外部引用索引、按环境 GitOps 绑定（0068） |
| 0069–0072 | 构建记录应用名快照（0069）、构建在途并发互斥索引（0070）、流水线目标环境快照（0071）、inline Dockerfile ARG 参数注入（0072） |
| 0073–0079 | 部署失败原因独立列 `error_message`（0073）、构建模板版本快照 `build_template_versions`（0074）、S2 移除死表 `credentials` 与放宽 `environments.registry_url`（0075）、S7 软删部分唯一索引与租约扫描索引（0076）、流水线按「应用 × 环境」独立隔离（0077）、`takeover_items` 归属列升级原生 UUID（0078）、`application_gitops_bindings` 幂等回填校验（0079） |

迁移统一由内嵌 SQL 迁移器执行（advisory lock 串行化；含 `CONCURRENTLY` 索引的文件走词法安全 SQL 切分器 `pkg/database/sql_split.go` 非事务执行并校验 `indisvalid`），GORM AutoMigrate 仅用于测试建库与漂移门禁比对。

## 5. Leader 周期/长驻任务（16 个，K8s Lease 选主）

| 任务 | 职责 |
|---|---|
| `deployment.recoveryScanner` | 60s 扫描孤儿部署：幂等 apply-and-track 恢复 / 超时收敛释放互斥（发现 42） |
| `deployment.staleActiveCleaner` | 每小时超期在途记录强制 failed（最后兜底） |
| `deployment.terminalReconciler` | 每 10m 对 pollTimeout 超时记录按 ArgoCD 实际状态补收敛 |
| `pipeline.dagTakeoverScanner` | 30s 扫描 DAG 过期租约并接管重放（fencing 防双写） |
| `approval.autoExpireScanner` | 10m 扫描审批过期 + 终态 run 悬挂审批单/节点收敛 |
| `outbox.dispatcher` | 通知 outbox 异步派发循环 |
| `audit.outboxDispatcher` | 审计 outbox 补派循环（dedupe 幂等） |
| `eventbus.dispatcher` | `platform_events` 事件总线分发循环（SSE / 出站 Webhook / 通知转写） |
| `retention.cleaner` | 每日 7 张表保留策略清理（挂接制品墓碑 GC 与工作区补偿 GC） |
| `artifact.storageMetrics` | 10m 制品用量统计导出 |
| `application.configSnapshotSyncer` | 5m 部署配置快照后台刷新（SWR） |
| `environment.healthProber` | 5m 环境探活（有界并发 8，45s 超时） |
| `takeover.staleSyncRecover` | 5m 接管单项同步悬挂恢复 |
| `takeover.staleTaskRecover` | 5m 接管任务悬挂恢复 |
| `takeover.graduationReconciler` | 5m 接管毕业受阻后台补偿收敛 |
| `dashboard.driftAttributionWatcher` | 5m ArgoCD 漂移归因扫描与旁路写入告警（签名去重） |

## 6. Prometheus 指标（30 个）

`deployment_duration_seconds` / `deployment_result_total` / `deployment_stale_approved_total` / `pipeline_run_duration_seconds` / `pipeline_run_result_total` / `active_pollers` / `approval_wait_seconds` / `argocd_drift_apps` / `artifact_storage_bytes` / `artifact_download_corruption_total` / `outbox_pending` / `outbox_oldest_pending_age_seconds` / `outbox_dispatch_failures_total` / `outbox_failed` / `audit_outbox_pending` / `audit_outbox_oldest_pending_age_seconds` / `audit_outbox_dispatch_failures_total` / `audit_outbox_failed` / `platform_events_pending` / `platform_events_oldest_pending_age_seconds` / `platform_events_dispatch_failures_total` / `db_pool_in_use` / `db_pool_max_open` / `db_pool_wait_count_total` / `redis_up` / `sse_clients` / `sse_events_dropped_total` / `retention_deleted_total` / `external_api_duration_seconds` / `external_api_errors_total`（均带 `unideploy_` 前缀）。

`/metrics` 在 release 模式强制 `METRICS_TOKEN` Bearer 鉴权。

## 7. CI 流水线（5 Job）

| Job | 内容 |
|---|---|
| backend | gofmt / golangci-lint / vet / govulncheck / trivy fs / `-race` 默认并行全量测试（每包独立 schema）/ 漂移比对 |
| frontend | eslint / tsc / vitest（91 文件 / 776 用例 + 覆盖率门禁）/ build |
| e2e | 后端 e2e 冒烟（登录→构建→审批→部署→回滚）——发布门禁依赖 |
| config-scan | `kubeconform -strict`（全 overlay + 未知字段负向样例）/ promtool check（14+5 规则）/ 备份脚本 22 项回归 |
| build-images | `main` 分支且 E2E 门禁通过后构建推送 GHCR（backend/frontend） |

## 8. 部署形态

| 形态 | 组件 | 适用 |
|---|---|---|
| Docker Compose | postgres / redis / minio / backend / frontend / prometheus / alertmanager / **alertgw** / grafana（9 服务，+mgmt 侧车） | 单机 UAT/小规模 |
| K8s Kustomize | backend ×2（grace 40s + preStop 6s + PDB）/ frontend / postgres StatefulSet（TLS）/ redis（base emptyDir，prod overlay PVC + `strategy: Recreate`）/ minio / ingress / secrets / NetworkPolicy / native-builder 隔离（RBAC + NetPol + Token 自动挂载关闭）/ 目标集群最小 RBAC（`target-cluster-rbac.yaml`）/ HPA（prod）/ backup CronJob / restore Job | 集群形态（生产候选） |
| 原生 systemd | Nginx + systemd 服务 | 传统主机 |

配置强校验（release）：`JWT_SECRET` / `METRICS_TOKEN` / `REDIS_PASSWORD` / `DB_PASSWORD` / `INIT_ADMIN_PASSWORD` / S3 凭证禁止弱默认与占位符、`JWT_TTL <= 24h`、`SECRET_ENCRYPT_KEY` 格式校验、DB sslmode + CA、`OAUTH2_ISSUER`（启用时）、通知 Webhook `https://`、`OUTBOUND_WEBHOOK_ALLOWLIST` 前缀校验与非法 bool/int/duration 全部 fail-fast。

## 9. 文档地图

| 文档 | 说明 |
|---|---|
| [README.md](../README.md) | 平台总览 / 快速开始 / API 速览 |
| [ARCHITECTURE.md](ARCHITECTURE.md) | 架构 + 12 张 mermaid 图 |
| [DEPLOYMENT.md](DEPLOYMENT.md) | 部署/升级/备份/告警/TLS/安全清单 |
| [UAT_LAUNCH_PLAN.md](UAT_LAUNCH_PLAN.md) | UAT 投产线（当前优先） |
| [PRODUCTION_READINESS_PLAN.md](PRODUCTION_READINESS_PLAN.md) | 生产门槛 E1–E7 与逐项落地状态 |
| [APP_ONBOARDING.md](APP_ONBOARDING.md) | 应用接入 Onboarding |
| [WEBHOOK_EVENTS.md](WEBHOOK_EVENTS.md) | 出站 Webhook / 事件契约 |
| [UPGRADE_RUNBOOK.md](UPGRADE_RUNBOOK.md) | 平台自身升级 Runbook |
| [DAG_NODE_REFERENCE.md](DAG_NODE_REFERENCE.md) | DAG 节点 config 参考 |
| [../CONTRIBUTING.md](../CONTRIBUTING.md) | 开发与提交规范 |
| [../frontend/DESIGN.md](../frontend/DESIGN.md) | 前端设计规范 |
| [PIPELINE_DAG_DESIGN.md](PIPELINE_DAG_DESIGN.md) | DAG 设计（已实现） |
| [MULTI_REPLICA_VERIFICATION.md](MULTI_REPLICA_VERIFICATION.md) | 多副本验证手册 |
| [TROUBLESHOOTING.md](TROUBLESHOOTING.md) | 故障排查 |
| [RESTORE_DRILL.md](RESTORE_DRILL.md) | 备份恢复演练记录（季度） |
| [K6_BASELINE.md](K6_BASELINE.md) | k6 回归基线 |
| [archive/](archive/README.md) | 已完成记录归档（演练/评审/SDD） |

## 10. 当前状态一句话

代码侧：S1～S13 全部里程碑与迁移 0001～0079（78 个脚本）已合并 `master`（v1.4.0），后端 36 包单测 + 全量集成测试 `-race` 与前端 91 文件 / 776 用例全绿。UAT 线已投产并完成三层漂移治理、E4 告警真送达与 E7 变更窗口/恢复演练闭环；生产线剩余环境类门槛为 E2 企业 CA、E3 真异地对象存储与 E6 有状态组件可用性拍板（E5 发现 27/36 优雅关闭已在代码层收口）。
