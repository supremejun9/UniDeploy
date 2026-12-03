# UniDeploy 平台全景快照

> **快照版本**：v2.1（基于 2026-12-03 代码库状态，`master @ 886c42f3`（v1.3.0-rc.10））
> **生成方式**：从代码库反向统计（不依赖历史文档），逐项核对模块/迁移/端点/指标/CI/测试
> **用途**：给新人和评审一个「平台现在长什么样」的准确全景；细粒度设计见 [ARCHITECTURE.md](ARCHITECTURE.md)，逐项门槛见 [PRODUCTION_READINESS_PLAN.md](PRODUCTION_READINESS_PLAN.md)

## 1. 总量统计

| 维度 | 数值 |
|---|---|
| 后端 Go 文件 / 行数 | 496 / 125,543（含测试） |
| 后端内部模块（internal/） | 31 |
| 通用库（pkg/） | 8（crypto / database（含迁移器）/ errx / jwtx / logger / response / rt / safego） |
| SQL 迁移 | 67 个（0001～0068，缺 0050 编号，`embed.go` 内嵌） |
| API 路由注册 | 168 条（`/api/v1`，Gin） |
| handler 文件 | 28 |
| DAG 执行器 | 7（shell / git_clone / buildkit / argocd_deploy / ssh_deploy / notify / approval） |
| Leader 周期任务 | 13（见 §5） |
| Prometheus 指标 | 30 个 `unideploy_*`（见 §6） |
| 前端 TS/TSX 文件 / 行数 | 237 / 41,825 |
| 前端页面（pages/） | 27 |
| 前端组件测试 | 82 文件 / 634 用例（4 跳过；Vitest，2026-12-03 基线） |
| 后端测试 | 46 包默认并行全绿（2026-12-03 复核；integration 335.9s / e2e 12.3s 为 2026-11-16 基线） |
| CI Job | backend / frontend / e2e / config-scan / build-images（5 个） |
| 部署形态 | Docker Compose（8 服务）· K8s Kustomize（base + dev/prod overlay）· 原生 systemd |
| Helm 模板种子 | 4 套（java-springboot / go-generic / node-generic / generic） |

## 2. 核心能力清单

| 能力 | 关键实现 | 状态 |
|---|---|---|
| 应用部署（ArgoCD GitOps） | Application 创建/更新、5s 轮询 + Webhook + reconciler 三入口统一目标镜像判定（spec tag ∧ live images） | ✅ |
| 回滚 | 先落库 `rollback_from` 新记录再执行；回滚可独立要求审批 | ✅ |
| 部署审批 | 单/多级审批链（any/all）、超时过期、终态守卫（ensureDecidable）、悬挂审批单清理器 | ✅ |
| 存量应用接管 | 只读扫描 → values 反推 → 渲染一致性校验 → GitLab 原子写入 → ArgoCD 纳管；批量/重试/回滚；占用判定与挂靠守卫按环境绑定表（4a512b36） | ✅ |
| 流水线（三引擎） | jenkins / native（单节点）/ dag（可视化编排，7 种节点、并行分支、变量优先级） | ✅ |
| DAG 可靠性 | 运行定义冻结（0052）、租约单执行者 + fencing（0053）、argocd_deploy 幂等键（0054） | ✅ |
| 构建凭证 | 应用流水线级绑定，保存/执行期同源校验；触发入参不可注入；构建配置（镜像仓库/Dockerfile）按环境隔离（bb031384） | ✅ |
| 制品库 | 仓库/制品 CRUD、SHA256 校验、S3/local 双后端、删除同事务软删收敛、墓碑 GC、用量导出 | ✅ |
| 多环境 | kubeconfig/ArgoCD Token 加密落库、连通性测试、显式 `is_production` 门禁（无名称推断）；GitOps 绑定按环境独立成行（0068），毕业不消失 | ✅ |
| 认证 | 账号密码 / LDAP（集成级 fake 测试）/ OAuth2（issuer+subject 绑定）/ 个人 API Token（SHA256） | ✅ |
| 会话 | 短效 JWT + jti 吊销（登出即 401、续期轮换）、WS 一次性票据、Redis 故障 fail-closed | ✅ |
| 审计 | 可靠 outbox（0055）：同步入队、dedupe 幂等投递、退避补派、积压/终态 failed 指标 | ✅ |
| 事件总线 | platform_events outbox：SSE 实时推送、出站 Webhook（HMAC + 重放防护）、通知 outbox | ✅ |
| 通知 | 钉钉 / 飞书 / 企业微信（审批与结果推送） | ✅ |
| 监控告警 | 30 指标 + compose/k8s 双规则集（14+5 条），备份新鲜度按最近成功时间 + absent 守卫 | ✅（送达值班端未验证） |
| 备份恢复 | CronJob pg_dump→PVC→S3（rclone），失败语义独立、恢复走产品 restore-job | ✅（真异地未达成） |
| 测试隔离 | `internal/testdb`：每包独立 schema（ut_<pkg>）+ advisory lock 重置，CI 默认并行 -race | ✅ |
| SSRF 防护 | netguard 三段校验（入口/重定向/拨号），内网/回环/元数据/CGNAT/DNS rebinding 全拒 | ✅ |
| 配置强校验 | release 拒绝弱默认密码/占位符、DB TLS 非法 sslmode、S3 凭证缺失、METRICS_TOKEN 缺失 | ✅ |

## 3. 模块地图（backend/internal，31 个）

| 分层 | 模块 | 一句话职责 |
|---|---|---|
| 接入 | `router` `handler` `middleware` `docs` | 路由与 Swagger、REST/SSE/WS 处理器、JWT+RBAC+限流+审计+票据 |
| 业务 | `service` `dashboard` `takeover` | 部署/审批/回滚/恢复/制品/流水线服务、DORA、存量接管 |
| 流水线 | `pipeline`（engine + executors）`native` | DAG 引擎与 7 执行器、原生构建 Job 装配（K8s Job） |
| 集成 | `argocd` `gitops` `gitlab` `jenkins` `k8s` `registry` `webhook` `poller` | 外部客户端、Application 渲染、模板仓写入、状态轮询 |
| 数据 | `repository` `model` `storage` `artifact` `artifactmigrate` `reencrypt` | GORM 仓储、S3 双客户端（workspace/artifacts）、密钥再加密 |
| 平台 | `leader` `eventbus` `notification` `metrics` `config` `netguard` `ldap` | K8s Lease 选主、事件 outbox、通知、指标、配置校验、SSRF、LDAP |
| 质量 | `testdb` `testsupport` | 每包独立 schema 测试隔离、测试支撑 |

前端分层：`src/{api,components,pages,router,stores,types,theme,utils}`；流水线画布（editor）与运行视图（view）为最大组件簇。

## 4. 迁移清单（54 个）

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
| 0051–0055 | OAuth 身份绑定（0050 缺号）、DAG 快照冻结、运行租约、部署幂等键、审计 outbox |
| 0056–0068 | 构建模板、接管毕业/操作状态、部署目标、构建镜像预留（+catchup）、应用删除、生命周期重试、接管登记评审、流水线审批尝试、环境级构建配置、节点外部引用索引、按环境 GitOps 绑定（0068） |

迁移统一由内嵌 SQL 迁移器执行（advisory lock 串行化），GORM AutoMigrate 仅用于测试建库与漂移门禁比对。

## 5. Leader 周期任务（13 个，K8s Lease 选主）

| 任务 | 职责 |
|---|---|
| `deployment.recoveryScanner` | 60s 扫描孤儿部署：幂等 apply-and-track 恢复 / 超时收敛释放互斥（发现 42） |
| `deployment.staleActiveCleaner` | 超期在途记录强制 failed（最后兜底） |
| `deployment.terminalReconciler` | pollTimeout 超时记录按 ArgoCD 实际状态补收敛 |
| `pipeline.dagTakeoverScanner` | DAG 过期租约接管与重放（fencing 防双写） |
| `approval.autoExpireScanner` | 审批过期 + 终态 run 悬挂审批单/节点收敛 |
| `outbox.dispatcher` / `eventbus.dispatcher` | 通知 outbox 与平台事件 outbox 派发 |
| `audit.outboxDispatcher` | 审计 outbox 补派（dedupe 幂等） |
| `retention.cleaner` | 7 张表保留策略清理 |
| `artifact.storageMetrics` | 制品用量统计导出 |
| `application.configSnapshotSyncer` | 部署配置快照后台刷新（SWR） |
| `environment.healthProber` | 环境探活（有界并发 8，45s 超时） |
| `takeover.staleSyncRecover` | 接管同步任务恢复 |

另含墓碑 GC / 工作区补偿 GC（挂在 retention 周期内）与构建恢复。

## 6. Prometheus 指标（30 个）

`deployment_duration_seconds` / `deployment_result_total` / `deployment_stale_approved_total` / `pipeline_run_duration_seconds` / `pipeline_run_result_total` / `active_pollers` / `approval_wait_seconds` / `argocd_drift_apps` / `artifact_storage_bytes` / `artifact_download_corruption_total` / `outbox_pending` / `outbox_oldest_pending_age_seconds` / `outbox_dispatch_failures_total` / `outbox_failed` / `audit_outbox_pending` / `audit_outbox_oldest_pending_age_seconds` / `audit_outbox_dispatch_failures_total` / `audit_outbox_failed` / `platform_events_pending` / `platform_events_oldest_pending_age_seconds` / `platform_events_dispatch_failures_total` / `db_pool_in_use` / `db_pool_max_open` / `db_pool_wait_count_total` / `redis_up` / `sse_clients` / `sse_events_dropped_total` / `retention_deleted_total` / `external_api_duration_seconds` / `external_api_errors_total`（均带 `unideploy_` 前缀）。

`/metrics` 在 release 模式强制 `METRICS_TOKEN` Bearer 鉴权。

## 7. CI 流水线（5 Job）

| Job | 内容 |
|---|---|
| backend | gofmt / golangci-lint / vet / govulncheck / trivy fs / `-race` 默认并行全量测试（每包独立 schema）/ 漂移比对 |
| frontend | eslint / tsc / vitest（634 例 + 覆盖率门禁）/ build |
| e2e | 后端 e2e 冒烟（登录→构建→审批→部署→回滚）——发布门禁依赖 |
| config-scan | `kubeconform -strict`（全 overlay + 未知字段负向样例）/ promtool check（14+5 规则）/ 备份脚本 22 项回归 |
| build-images | `main` 分支且 E2E 门禁通过后构建推送 GHCR（backend/frontend） |

## 8. 部署形态

| 形态 | 组件 | 适用 |
|---|---|---|
| Docker Compose | postgres / redis / minio / backend / frontend / prometheus / alertmanager / grafana（+mgmt 侧车） | 单机 UAT/小规模 |
| K8s Kustomize | backend ×2（grace 40s + preStop 6s + PDB）/ frontend / postgres StatefulSet（TLS）/ redis / minio / ingress / secrets / NetworkPolicy / native-builder 隔离（RBAC + NetPol + Token 自动挂载关闭）/ backup CronJob / restore Job | 集群形态（生产候选） |
| 原生 systemd | Nginx + systemd 服务 | 传统主机 |

配置强校验（release）：JWT_SECRET、SECRET_ENCRYPT_KEY 格式、INIT_ADMIN_PASSWORD 非 admin123/占位、DB sslmode + CA、S3 凭证、METRICS_TOKEN、OAUTH2_ISSUER（启用时）全部 fail-fast。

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

代码侧：批次 A～D（生产路线图 1～25 项）全部实现并推送，20/25 勾选（4/5/8/17/18 未收口、12 部分达成）；全量测试绿。UAT 线：代码/测试门槛已达标，待真实环境部署冒烟后接入应用。生产线：E2～E7 六个真实环境门槛未闭（企业 CA / 真异地 / 告警送达 / 发现 36 / 对象存储决策 / 变更窗口）。
