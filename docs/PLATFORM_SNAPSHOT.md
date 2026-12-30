# UniDeploy 平台全景快照

> **快照版本**：v2.4（基于 UniDeploy v2.0.0 代码库状态，迁移基线 `0090`）
> **生成方式**：从代码库反向统计（不依赖历史文档），逐项核对模块/迁移/端点/指标/CI/测试
> **用途**：给新人和评审一个「平台现在长什么样」的准确全景；架构重构方案见 [V2_ARCHITECTURE_UPGRADE_PLAN.md](V2_ARCHITECTURE_UPGRADE_PLAN.md)，细粒度设计见 [ARCHITECTURE.md](ARCHITECTURE.md)，逐项门槛见 [PRODUCTION_READINESS_PLAN.md](PRODUCTION_READINESS_PLAN.md)

## 1. 总量统计

| 维度 | 数值 |
|---|---|
| 后端内部模块（`backend/internal/`） | 34（新增 `kustomize`、`sshclient` 等） |
| 通用库（`backend/pkg/`） | 9（crypto / database（含词法安全 SQL 切分器与迁移器）/ errx / jwtx / logger / response / rt / safego 等） |
| SQL 迁移 | **89 个**（`0001`～`0090`，缺 `0050` 历史永久缺号，`embed.go` 内嵌，见 `backend/migrations/README.md`） |
| handler / service / repo / model 文件 | 36 handler / 86 service / 36 repository / 36 model（不含 `*_test.go`） |
| DAG 执行器 | 11（`shell` / `git_clone` / `java_compile` / `buildkit` / `murphysec_scan` / `codeql_scan` / `sonarqube_scan` / `argocd_deploy` / `ssh_deploy` / `notify` / `approval`） |
| Leader 周期/长驻任务 | 16（见 §5，已移除旧毕业 `graduationReconciler`，新增 `deployment.postWatchRecover`） |
| Prometheus 指标 | 30 个 `unideploy_*`（见 §6） |
| 加密轮换覆盖表（`cmd/reencrypt`） | 9 张表（`environments` / `registry_credentials` / `build_credentials` / `deploy_hosts` / `gitlab_repos` / `application_secrets` / `system_settings` / `pipeline_nodes` / `pipeline_run_nodes`） |
| CI Job | `backend` / `frontend` / `e2e` / `config-scan` / `build-images`（5 个） |
| 部署形态 | `unideployctl.sh` 一键部署（Docker Compose 可插拔 Profiles · K8s 无状态 Base + `deploy/components/*` + 独立 `unideploy-builds` 构建池/常驻 `buildkitd`）· 原生 systemd |
| GitOps 渲染底座 | 原生 Kustomize（`envs/<env>/<app>/` + 内嵌 `krusty` 纯内存试渲染，**零公共 Helm 模板**） |

## 2. 核心能力清单（v2.0 完整基线）

| 能力 | 关键实现 | 状态 |
|---|---|---|
| 原生 Kustomize GitOps（0085） | `envs/<env>/<app>/` 4 层环境强隔离 + 容器级 Strategic Merge Patch 精准锚定 `target_container` + `krusty` 内存试渲染门禁 + `HEAD Manifest` 镜像真实存在性预检；覆盖 `Deployment` / `StatefulSet` / `CronJob`（含手动触发 Job） | ✅ |
| 生产配置变更审批与双模式回滚 | 生产/需审批环境改配额、`env`、`configMapGenerator` 配置文件或原生 YAML 自动生成带 `pending_files` 与渲染态 Diff 的 `Config-Change Deployment` 审批单（`base_commit_sha` 乐观锁）；支持「仅回滚镜像」与「整目录还原」双模式回滚 + 外部 Git 提交溯源（`external_git`） | ✅ |
| 跨仓晋升、金丝雀与组合发版单（0082/0087/0088） | `crane` 无特权纯内存跨仓同步（内网自签 Harbor → 华为云 SWR HMAC 协议）+ Digest 强校验 + 跨环境缺失 `env` Key 预警；轻量 1-Pod 金丝雀、多服务分波次 `release_trains`（支持 `auto_advance` 与联动回滚）、失败一句话根因诊断与发版后 5 分钟稳定观察窗（`post_deploy_watch`） | ✅ |
| 加密业务 Secret 与三级权限矩阵（0086/0087） | `application_secrets` AES-256-GCM 落库（严禁入 Git），经目标集群零读权限 SSA（`FieldManager: unideploy-app-<appID>`, `Force: false`）直推；`project_groups` 按组批量成员继承 × 应用成员 × 环境级角色控版/封网，应用列表支持「标准列表 / 多环境版本矩阵」双视图 | ✅ |
| FinOps 休眠与归档 Tag（0088） | 非生产环境一键停机休眠（`Scale to 0` 记忆 `last_nonzero_replicas`）与 Cron 定时自动休眠/唤醒；环境上线成功可选自动给源码补打归档 Git Tag | ✅ |
| 统一审批中心（S4） | 部署审批（含配置变更渲染 Diff）与 DAG 审批节点统一汇入「待审批」中心、侧栏角标与 SSE 推送；单/多级审批链（`any`/`all`）、多角色并集匹配、超时过期 | ✅ |
| 存量工作负载 0 重启无损导入 | 独立「接管工作台」（`/takeover`）与详情页「`+ 接入环境`」双入口；自动清洗原生 YAML、**HPA 副本托管态自动兼容（`hpa_managed=true`）**、明文敏感 env（含 URI/JVM 参数）阻断、伴生 `Service/Ingress` 导入、`krusty` 首同步零差异保障现网 Pod 0 重启；任务页支持**跨页勾选 / 一键全选批量同步**（5 并发受控 + 接管后变更预警） | ✅ |
| 多环境流水线、DAG 与常驻 `buildkitd`（0077/0081/0087/0088） | 按「应用 × 环境」隔离流水线 + 分支 / `tag_push` / Monorepo `watch_paths` 过滤 + **发布模板库与按环境批量受控下发**（保护手工自定义、智能保留应用私有构建参数）；全环境开放 `build_env_id` 构建集群借用（生产 0 特权构建 Pod）、Harbor/SWR 自适应远端缓存、三档资源规格与可选常驻 `StatefulSet/buildkitd` 守护池（50Gi PVC，构建 Job 零特权） | ✅ |
| Pod 排障四件套与主机部署（0080） | 应用详情 5 大核心页签（**运行实例 Pods 置顶 5 列双行聚合表** / 流水线 / 发布记录 / 配置与密钥 / 应用设置）+ 左右分层头部操作栏；生产只读日志（含 `--previous` 崩溃日志、`initContainers`）与事件解绑 `POD_PROD_OPERATIONS_ENABLED`；实时 CPU/内存水位（`metrics.k8s.io` 优雅降级）、单 Pod 安全驱逐重建；`deploy_hosts` 主机资源池支撑 Host 环境运维 | ✅ |
| 一键装机与全离线包（`unideployctl.sh`） | 唯一 `deploy/unideploy.yaml` 驱动 `mode: compose | k8s` 与四大基础设施内外置可插拔，`.env.local` 跨升级持久化扩展变量，`offline-bundle` 支持 `docker` / `nerdctl` / `ctr` 全离线导入 | ✅ |

## 3. 模块地图（backend/internal，34 个）

| 分层 | 模块 | 一句话职责 |
|---|---|---|
| 接入 | `router` `handler` `middleware` `docs` | 路由与 Swagger、REST/SSE/WS 处理器（36 个）、JWT+RBAC+三级权限+限流+审计+票据 |
| 业务 | `service` `kustomize` `dashboard` `takeover` | 部署/配置审批/晋升/组合发版单/金丝雀服务（85 个文件）、`krusty` 纯内存渲染、DORA 与双层漂移回填、存量负载无损导入 |
| 流水线 | `pipeline`（engine + executors）`native` | DAG 引擎与 7 执行器、原生构建 Job 与常驻 `buildkitd` 客户端装配 |
| 集成 | `argocd` `gitops` `gitlab` `jenkins` `k8s` `registry` `sshclient` `webhook` `poller` | 外部客户端（含华为云 SWR HMAC 与 `crane` 同步、K8s 零读 SSA、SSH 主机部署）、分支级仓库锁、状态轮询 |
| 数据 | `repository` `model` `storage` `artifact` `artifactmigrate` `reencrypt` | GORM 仓储（36 个）、S3 双客户端（workspace/artifacts）、制品迁移、9 表密钥再加密 |
| 平台 | `leader` `graceful` `eventbus` `notification` `metrics` `config` `netguard` `ldap` | K8s Lease 选主、优雅排空、事件 outbox、IM 卡片通知、指标、配置校验、SSRF、LDAP |
| 质量 | `testdb` | 每包独立 schema 测试隔离 |

前端分层：`src/{api,components,pages,router,stores,types,theme,utils}`；核心页面（`Dashboard` / `ApplicationDetail` / `PipelineEditor` / `Environments` / `ReleaseTrains` / `Takeover`）均按模块化组织。

## 4. 迁移清单（87 个，0001–0088，缺 0050）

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
| 0080–0084 | 部署主机资源池 `deploy_hosts` 与 Host 环境支持（0080）、DAG 流水线编排模板库 `pipeline_templates`（0081）、部署记录镜像 Digest / GitOps Commit SHA / 晋升来源溯源列（0082）、环境默认仓库与构建集群 `build_env_id`（0083）、部署终态诊断快照（0084） |
| 0085–0088 | **v2.0 架构重构与治理闭环**：移除旧双 JSONB 列并扩充 `application_gitops_bindings` Kustomize/异名负载/HPA 免管/休眠记忆、解耦 ArgoCD 目标集群与 `AppProject`、生产配置变更审批列与 `notification_outbox` 类型修复（0085）；项目组 `project_groups` & `project_group_members` 批量继承与外部 Git 溯源游标（0086）；加密业务 Secret `application_secrets`、组合发版单 `release_trains` & `release_train_items`、1-Pod 金丝雀与 5 分钟观察窗、常驻 `buildkitd` 配置（0087）；上线归档 Git Tag、非生产定时自动休眠、`tag_push` 与 Monorepo `watch_paths` 过滤、自签证书仓库 `insecure_skip_tls_verify` 与波次 `auto_advance`（0088） |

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
| `deployment.postWatchRecover` | 1m 发版后 5 分钟稳定观察窗到期与重启/OOM 补偿收敛 |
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
| config-scan | `kubeconform -strict`（base + 全 overlay + 5 份独立 K8s 清单 + `unideployctl.sh --render-only` 渲染校验 + 未知字段负向样例）/ promtool check（14+5 规则）/ 备份脚本 32 项回归 |
| build-images | `main` 分支且 E2E 门禁通过后构建推送 GHCR（backend/frontend） |

## 8. 部署形态

| 形态 | 组件 | 适用 |
|---|---|---|
| Docker Compose（`unideployctl.sh` `mode: compose`） | 可插拔 Profiles：backend / frontend + 按需内置 postgres（含 `postgres-backup` 侧车）/ redis / minio / prometheus + alertmanager + `alertgw` + grafana | 单机 UAT / 中小规模生产 / 离线环境 |
| K8s Kustomize（`unideployctl.sh` `mode: k8s` 或 `overlays/*`） | 无状态核心 Base（backend ×2..4 + frontend ×2 + Lease RBAC + PDB + Ingress）+ 可插拔 `deploy/components/{postgres,redis,minio,monitoring}`（内置 Redis 标配 1Gi PVC + `Recreate`，Grafana 自动供应数据源与大盘）+ 独立 `unideploy-builds`（Job 模式或常驻 `buildkitd` 50Gi 缓存池）+ 目标集群 `target-cluster-rbac.yaml` | 集群高可用生产形态 |
| 原生 systemd | Nginx + systemd 服务 | 无容器运行时传统主机 |

配置强校验（release）：`JWT_SECRET` / `METRICS_TOKEN` / `REDIS_PASSWORD` / `DB_PASSWORD` / `INIT_ADMIN_PASSWORD` / S3 凭证禁止弱默认与占位符、`JWT_TTL <= 24h`、`SECRET_ENCRYPT_KEY` 格式校验、DB sslmode + CA、`OAUTH2_ISSUER`（启用时）、通知 Webhook `https://`、`OUTBOUND_WEBHOOK_ALLOWLIST` 前缀校验与非法 bool/int/duration 全部 fail-fast。

## 9. 文档地图

| 文档 | 说明 |
|---|---|
| [README.md](../README.md) | 平台总览 / 快速开始 / API 速览 |
| [V2_ARCHITECTURE_UPGRADE_PLAN.md](V2_ARCHITECTURE_UPGRADE_PLAN.md) | v2.0 架构重构方案与 UAT 六步零停机重纳管手册 |
| [ARCHITECTURE.md](ARCHITECTURE.md) | 架构 + 12 张 mermaid 图 |
| [DEPLOYMENT.md](DEPLOYMENT.md) | 一键部署/离线包/升级/备份/告警/TLS/安全清单 |
| [TAKEOVER_OPERATIONS.md](TAKEOVER_OPERATIONS.md) | 存量应用导入运维与端到端手动验证手册 |
| [TAKEOVER_GO_LIVE_CHECKLIST.md](TAKEOVER_GO_LIVE_CHECKLIST.md) | 存量应用导入上线检查清单 |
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

代码侧：v2.0 全栈架构重构与迁移 `0001`～`0088`（共 87 个脚本，`0050` 历史永久缺号）已全量落地——全面去 Helm 化收敛至原生 Kustomize GitOps（`envs/<env>/<app>/` + `krusty` 试渲染），交付生产配置变更审批 Diff、零读 SSA 加密业务 Secret、跨仓 `crane` 晋升、1-Pod 金丝雀、组合发版单、非生产定时休眠、常驻 `buildkitd` 守护池与 `unideployctl.sh` 双形态一键部署/全离线包体系。UAT 现网切换遵循 [V2_ARCHITECTURE_UPGRADE_PLAN.md](V2_ARCHITECTURE_UPGRADE_PLAN.md) §10.3 六步零停机重纳管 SOP；生产线剩余环境类门槛为 E2 企业 CA、E3 真异地对象存储与 E6 有状态组件选型拍板。
