# Changelog

本项目遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 格式。

## [2.0.1] - 2026-12-31

> DevSecOps 原生安全扫描闭环与全栈质量加固版本（迁移 `0090`，全量 89 个 SQL 迁移脚本）：在 DAG 引擎中新增 4 类原生编译与安全扫描节点（彻底脱离 Jenkins 运行时），新增 3 种 Dockerfile 构建方式与便携扫描器镜像封装体系，完成全库审计修复与旗舰官网/在线文档中心升级。

### 新增

- **DevSecOps 4 大原生 DAG 节点与全局安全扫描集成**（迁移 `0090`）：
  - 新增 `java_compile`（单次编译 + InitContainer 无侵入采集 CodeQL 数据库 + `COMPILED_WORKSPACE_REF` 下游复用）、`murphysec_scan`（墨菲安全 SCA 开源依赖扫描）、`codeql_scan`（CodeQL 深度数据流分析 + SARIF 2.1.0 持久化归档鉴权下载 + 华为云 OBS / MonkeyCode AI 联动，支持多副本 Redis 分布式并发限流）与 `sonarqube_scan`（SonarQube 代码质量分析 + 自动挂载上游 SARIF + 无 `java_compile` 时 Java 源码级自动降级）；
  - 新增旁路告警终态 `warning`（对齐 Jenkins `UNSTABLE`）与 `outputs.__warning_reason` 真实原因直出卡片，以及条件透传跳过（`SkipNodePassThrough`，不连坐跳过下游汇聚节点）与后置扫描抢占；
  - 流水线「触发运行」弹窗支持三项扫描独立精细开关（`RUN_COMPONENT_SCAN` / `ENABLE_CODEQL_SCAN` 三态 / `RUN_SONARQUBE_SCAN`）与 **按「用户 × 应用 × 环境 × 流水线」四维独立记忆上次选择**（绝不跨应用串扰、绝不记忆紧急跳过、`enforcing` 策略自动兜底锁定、一键「恢复默认」）。
- **Dockerfile 三种构建方式、跨环境便携扫描器封装与旗舰官网/文档中心**：
  - 支持「仓库内文件 / 平台构建模板 / 平台托管自定义内容（自动解析 ARG）」三选一构建配置，新增 [docs/BUILD_DOCKERFILE_GUIDE.md](docs/BUILD_DOCKERFILE_GUIDE.md) 与 [docs/PORTABLE_IMAGES_AND_YAML_GUIDE.md](docs/PORTABLE_IMAGES_AND_YAML_GUIDE.md)；
  - 4 个 DevSecOps 扫描器与 `ud-transfer` 解除内网硬编码（支持位置/Flag 双参解析与 `UD_TRANSFER_TIMEOUT` 超时配置），`build-and-push.sh` 支持联网一键自建与 `--export` 纯内网离线导出；
  - 升级旗舰产品官网（`/home`）与内置 Mintlify 风格在线文档中心（`/docs`，含 7 套可交互架构/操作演练动图与 `⌘K` 全文搜索）。

### 修复与加固

- 补齐 `alertgw` 镜像 `ca-certificates` / `tzdata` / 非 root 用户与 Compose 健康检查；统一 Dashboard 日界与审批/凭证到期通知业务时区标注；补齐会话内 `fetchProfile` 权限刷新、流水线列表后端 `search` / `created_before` 过滤、`SetExternalRef` 持久化防丢、`gitops/lock` 续租抖动重试与 `external_git` 部分唯一索引防重。

## [2.0.0] - 2026-12-29

> 全栈架构重构大版本（迁移 `0080`～`0089`，全量 88 个 SQL 迁移脚本）：全面废除共享 Helm 基础模板仓与旧版“接管毕业”双 JSONB 状态机，统一收敛至**原生 Kustomize GitOps（`envs/<env>/<app>/` + `krusty` 纯内存试渲染校验）**，并交付生产配置变更审批 Diff、零读权限 SSA 加密业务 Secret、跨仓 `crane` 无特权晋升、轻量 1-Pod 金丝雀、组合发版单（Release Train，支持先构建再按波次发）、非生产定时休眠（FinOps）及 `unideployctl.sh` 单机 Compose / K8s 双形态一键装机与全离线包体系。

### 破坏性变更（升级必读）

- **去 Helm 化与单一绑定事实源（迁移 `0085`）**：
  - 彻底下线共享 Helm 模板（`templates-seed/*`、`scripts/upload-templates.sh`、Values 反推引擎）及 `applications.takeover` / `applications.gitops` 双 JSONB 列与毕业状态机（`graduationReconciler`）；`application_gitops_bindings` 成为唯一绑定事实源；
  - GitOps 配置仓强制采用 **4 层环境强隔离规范**：目录一级环境置顶 `envs/<env>/<app>/`（单文件含环境身份横幅与显式 `metadata.namespace`，Git Commit 统一 `<action>(<env>/<app>): ...` 前缀）；
  - 从 `v1.4.0` 升级前必须按 [docs/V2_ARCHITECTURE_UPGRADE_PLAN.md](docs/V2_ARCHITECTURE_UPGRADE_PLAN.md) §10.3「六步零停机无损重纳管手册」执行。

### 新增

- **原生 Kustomize GitOps 与多工作负载纳管**（迁移 `0085`）：
  - 后端内嵌 `sigs.k8s.io/kustomize/api/krusty` 纯内存试渲染门禁（写入 GitLab 前毫秒级语法与合并校验，非法直接 `400` 拦截）；容器级 Strategic Merge Patch 精准锚定 `target_container` 镜像、配额、探针、`env`（支持 `$patch: delete` 与 `valueFrom: null` 互斥清理）及 `configMapGenerator` 配置文件哈希联动；
  - 支持平台应用名与集群 `workload_name` 异名映射，工作负载类型扩展覆盖 `Deployment`、`StatefulSet` 与 `batch/v1 CronJob`（含页面手动立即触发一次性 Job）；
  - 存量导入支持 **HPA 副本托管态无损兼容**（自动省略静态 `replicas` 并注入 ArgoCD `/spec/replicas` `ignoreDifferences`）与**首同步零差异铁律**（不注入 `restartedAt`，现网业务 Pod 100% 零重启），支持同步导入伴生 `Service` / `Ingress`。
- **生产配置变更审批（`Config-Change Deployment`）、双模式回滚与漂移双层回填**（迁移 `0084` / `0085` / `0086`）：
  - 生产或开启审批的环境修改运行配额、环境变量、配置文件或原生 YAML 时，自动生成 `change_type = config / restart` 的 `pending_approval` 审批单（携带 `pending_files` 快照、`krusty` 最终渲染态 YAML Diff 与 `base_commit_sha` 乐观锁，批准瞬间才落 GitLab）；
  - 回滚升级为「仅回滚镜像」与「双向 Git Tree Diff 整目录完整还原」双模式，内嵌 `krusty` 回滚前后 Diff 预览；`configSnapshotSyncer` 自动识别外部直改 GitLab 提交并生成 `trigger_source = external_git` 溯源记录；漂移一键回填升级为 `kustomization.yaml` + 基线清单双层协同回填。
- **跨仓 `crane` 无特权镜像晋升、华为云 SWR 协议修复与发版前 Manifest 预检**（迁移 `0082` / `0088`）：
  - 修复华为云 SWR `SDK-HMAC-SHA256` 签名与 Tag 列表协议；支持从内网自建 Harbor（含 `insecure_skip_tls_verify` 自签证书支持，`0088`）经 `crane` 纯内存流式同步镜像至华为云 SWR 并强校验 `sha256 Digest`；
  - 发版写 GitLab 前执行目标仓库轻量 `HEAD Manifest` 真实存在性预检，生产拦截 `:latest`，非生产同名浮动 Tag 支持强制滚动重拉；晋升弹窗自动执行跨环境缺失 `env` Key 差异预警。
- **加密业务 Secret 零读权限 SSA、项目组批量继承与三级权限矩阵**（迁移 `0085` / `0086` / `0087`）：
  - 新增应用环境级加密业务 Secret（`application_secrets`，AES-256-GCM 落库、只写不回显、严禁入 Git），通过目标集群零读权限 Server-Side Apply（`FieldManager: unideploy-app-<appID>`, `Force: false`）安全下发，并纳入 `cmd/reencrypt` 9 表轮换清单；
  - 新增项目/业务组（`project_groups` + `project_group_members`，`ON DELETE SET NULL`）按组批量继承授权与应用列表「标准列表 / 多环境版本矩阵」双视图；
  - 环境新增 `argocd_destination_server`、`argocd_project`（默认 `default`）、生命周期排序 `sort_order`、晋升流向、变更封网（`is_frozen`）、允许发布角色门禁、上线成功自动给源码补打归档 Git Tag（`0088`）及基础设施凭证 7 天到期预警与集群 `PullSecret` 一键批量重推。
- **高阶 CD 护栏、组合发版单（Release Train）、定时休眠（FinOps）与流水线增强**（迁移 `0080` / `0081` / `0087` / `0088` / `0089`）：
  - 支持轻量 **1-Pod 金丝雀验证**、多服务分波次 **组合发版单**（支持**「先构建再按波次发」**与「已有镜像实时下拉」混编：并行触发各服务环境流水线且自动跳过部署/审批节点，全部构建成功后自动提取产物镜像 Tag 并按 Wave 1 → 2 → … 依次部署，任一构建失败自动熔断；支持 `auto_advance` 波次自动推进与联动回滚）、发布失败**一句话自动根因诊断**，以及发版变绿后 **5 分钟异步稳定观察窗**（异常重启/OOM 自动投递高优 IM 卡片告警）；
  - 非生产环境支持一键停机休眠（`Scale to 0` 记忆 `last_nonzero_replicas`）与 Cron **定时自动休眠/唤醒**（`0088`）；
  - 流水线新增编排模板库（`0081`）、Git `tag_push` 标签过滤触发与 Monorepo `watch_paths` 变更路径过滤（`0088`）；部署主机资源池（`0080` `deploy_hosts`）支持 Host 环境运维。
- **Pod 排障四件套与 Native BuildKit 守护池架构**（迁移 `0087`）：
  - 生产环境只读 Pod 日志（新增 `--previous` 上次崩溃日志与 `initContainers` 分组）及 K8s Events 解绑 `POD_PROD_OPERATIONS_ENABLED`（仅由 RBAC `pods:logs` 控制；高危 `exec`/`network-test` 仍受 `allow_pod_exec` 或 `POD_PROD_OPERATIONS_ENABLED` 严格门禁）；新增 Pod 实时 CPU/内存水位（`metrics.k8s.io` 优雅降级）与单异常 Pod 安全驱逐重建；
  - 全环境开放 `build_env_id` 构建集群借用（生产集群 0 特权构建 Pod），支持 Harbor/SWR 自适应远端层缓存、三档构建资源规格（`small`/`medium`/`large`）与可选常驻 `StatefulSet/buildkitd` 守护进程池（50Gi 本地缓存 PVC，构建 Job Pod 降为完全非特权）。
- **存量接管批量同步、发布模板批量下发与应用详情信息架构升级**：
  - 接管任务明细页新增跨页勾选、**「全选待同步」**与**「一键同步全部」**（`POST /api/v1/takeover/tasks/:id/sync`，后台 5 并发受控推进 + 审计 `takeover.batch_sync`），并支持识别接管后已发生的后续发布/配置变更（`has_subsequent_changes`），同步前给出滚动更新预警；
  - 流水线模板库新增**按环境批量受控下发**（`GET/POST /api/v1/settings/pipeline-templates/:id/batch-{targets,apply}`，审计 `pipeline_template.batch_apply`）：自动校验 K8s/主机环境类型匹配、默认跳过已手工自定义或已绑定其他模板的流水线、默认智能保留各应用私有构建/部署参数（Git 分支、Dockerfile、构建参数、构建凭据、主机/环境变量等）；
  - 应用详情页一级页签收口为 5 项（**概览与实例** / **流水线** / **发布记录** / **配置与密钥**（整合配置文件、加密密钥与部署清单 YAML） / **应用设置**），头部操作栏改为左右分区与「更多」分组收纳，概览页将 **运行实例（Pods）** 置顶并重构为 5 列双行聚合表（1280px/1440px 零横向滚动条）。
- **一键部署 CLI（`deploy/unideployctl.sh`）与全离线安装闭环**：
  - 唯一主配置文件 `deploy/unideploy.yaml` 统一驱动 `mode: compose | k8s` 及四大基础设施（PostgreSQL / Redis / S3 / 监控）内外置可插拔，支持 `deploy/.env.local` 跨升级持久化自定义扩展环境变量；
  - `unideployctl.sh` 提供 `preflight`（含宿主机端口冲突实测）/ `install` / `upgrade`（支持 `--build` 与 `--render-only`）/ `status` / `logs` / `stop` / `restart` / `uninstall` / `backup` / `restore`（自动停后端放锁）/ `offline-bundle`（自动制备辅助镜像，`--load` 支持 `docker` / `nerdctl -n k8s.io` / `ctr -n k8s.io` 回退）/ `install-buildkitd`（自动放宽 PVC 配额并适配 `storage_class`）；
  - K8s `deploy/components/*` 内置 Redis 1Gi PVC + `Recreate`、Grafana 数据源与总览大盘自动供应、纯 HTTP Ingress（`tls_secret_name: ""`）及构建池企业内网出站开关 `build.allow_private_egress`。

### 安全与修复

- **目标集群与构建池最小 RBAC 闭环**：`deploy/k8s/target-cluster-rbac.yaml` 保持对 `secrets`/`configmaps` 零读权限，补齐 `secrets` SSA `create/patch`、1-Pod 金丝雀 `apps/deployments` 管理动词与 CronJob 手动触发 `batch/jobs create`；`deploy/k8s/native-builder-rbac.yaml` 补齐 `unideploy-system/unideploy-target-operator` 主体消除借用构建集群 `403`；
- **GitOps 仓库锁细化与备份云存储兼容**：GitOps Redis 锁细化至 `gitops:lock:<repo>#<branch>` 分支粒度；`db-backup-cronjob.sh` 在 `S3_BUCKET_LOOKUP=dns`（阿里云 OSS / 腾讯云 COS）下自动关闭 `FORCE_PATH_STYLE`，消除同源脚本重复并扩充至 32 项自动化回归断言；`notification_outbox.deployment_id` 拓宽为 `VARCHAR(255)` 修复聚合键类型报错。

## [1.4.0] - 2026-12-21

> 汇总 `1.3.0-rc.12` 之后合并至 `master`（`d10a1e82`）的 S1～S13 全部里程碑交付、迁移 `0073`～`0079`、产品信息架构升级、多环境流水线与存量接管深度护栏、以及生产部署/K8s 安全加固。

### 新增

- **S2 凭证中心收敛与 DAG BuildKit 构建补链**（`ff90490c`，迁移 `0074` / `0075`）：
  - 代码克隆凭证统一收敛至「系统设置 → 构建凭证（Git Token）」，模板仓更名为 **「GitOps 模板仓库」**；移除零引用历史死表 `credentials` 并取消废弃列 `environments.registry_url` 必填约束（0075）；
  - **构建模板版本快照**（0074 `build_template_versions`）：应用/环境构建配置按「模板 ID + 版本号」钉住历史快照，模板更新不再静默波及存量应用；
  - DAG `buildkit` 节点新增 `context_dir`（构建上下文子目录）与 `build_credential_ids`（私有依赖凭证绑定）字段。
- **S3 应用交付主路径打通与两段式「接入环境」预检**（`cd25cf81`、`0f187277`、`709a4b22`，迁移 `0079`）：
  - 新增两段式「接入环境」API（`GET /api/v1/applications/:id/environments/:envId/preflight` + `POST /api/v1/applications/:id/environments`），接入前预检目标环境命名空间、GitOps 路径兼容性与存量工作负载，杜绝盲写覆盖；
  - 废除 `scopeAppToTargetEnv` 就地变异模式，GitOps 绑定解析收口为按目标环境显式查表传递（`0079` 复跑幂等回填校验）。
- **S4 审批中心统一与多角色并集匹配**（`3dfc767e`、`82d90d64`）：
  - DAG 流水线审批节点统一接入顶部「待审批」中心、侧栏未处理角标与 SSE 实时推送；
  - 部署与流水线审批均支持按用户主角色与 `user_roles` 关联角色的**多角色并集匹配**，并在审批人选择器提供实时下拉联想。
- **S5 纯 GitOps 单一真相源**（`d4243bd3`）：
  - 部署/回滚链路改为 **Git 优先**：先原子更新 Git 仓库对应环境的 `values.yaml` 镜像 Tag，再同步清除 ArgoCD `image.tag` Helm 参数覆盖，彻底消除 Git 与集群 live spec 的长期漂移。
- **S6 运行详情三形态互通与构建记录收口**（`1af82c8c`）：
  - 应用详情、发布记录、DAG 运行视图三形态互通跳转，构建记录收敛为只读明细视图并修复 `⌘K` 全局快捷跳转。
- **多环境流水线隔离与 Git Push 分支过滤**（`2bdd79de`，迁移 `0077`）：
  - 流水线从应用级拆分为按「应用 × 环境」独立隔离配置（支持自动克隆历史配置并回填环境绑定），支持按分支模式过滤 Git Push 自动触发。
- **存量应用接管独立工作台与深度护栏**（`893a0b68`、`645e29d3`、`94666af7`、`0f334df5`，迁移 `0078`）：
  - 接管功能迁出系统设置，升格为侧边栏独立一级入口 **「接管工作台」**（`/takeover`）；
  - 新增 **深度护栏**：① HPA 副本管理冲突阻断，且支持 `autoscaling/v2`→`v1` 自动降级，**HPA 探测失败（如缺权限）时执行阶段 fail-closed 拦截**；② 明文敏感环境变量阻断（含数据库连接 URI 凭据与 JVM/CLI 内联密钥参数，跳过 `*_length`/`*_timeout` 等非敏感配置减少误报）；③ 伴生工作负载（StatefulSet/CronJob）识别告警；④ sidecar 容器识别提示；
  - 批量外部回滚接口暂停（返回 `409 Conflict`）并从界面移除，已派发过清理的历史任务改为在原任务明细内走只读核验收尾；
  - 迁移 `0078` 将 `takeover_items` 归属列统一升级为原生 UUID，以 `NULL` 表达未登记语义。
- **S9 审计日志 Web UI 与防 CSV 公式注入导出**（`2e47d50e`、`82d90d64`）：
  - 新增「系统设置 → 审计日志」审查页面，支持多维检索与防 Excel/CSV 公式注入的安全导出。
- **应用级 Pod 网络测试与轻量用户搜索目录**（`82d90d64`）：
  - 新增 `POST /api/v1/applications/:id/pods/:namespace/:name/network-test` 允许应用成员在非生产环境执行网络探测；生产环境全量 Pod 运维动作（logs / events / exec / network-test）统一受 `POD_PROD_OPERATIONS_ENABLED` 保护；
  - 新增 `GET /api/v1/users/options` 轻量用户搜索目录，应用成员管理与审批人配置支持关键字自助搜索（不再手动输入 UUID），且多位应用负责人允许移除、仅唯一负责人禁止删除并展示原因。
- **S8/S13 产品信息架构打磨与特性开关**（`b529d07f`、`5a4d1ed3`、`56f3ffb5`）：
  - 新增 `ARTIFACTS_ENABLED`（默认 `false`，控制侧边栏「制品管理」入口）与 `SSH_DEPLOY_ENABLED`（默认 `false`，禁止新建 `ssh_deploy` 节点同时保留存量只读回看）；
  - 菜单术语统一收敛（「GitOps 模板仓库」、「部署配置」、「最近活动」、「触发运行」）；DAG 编排画布撤销/重做按钮提升至顶部工具栏并补充返回首页入口；部署记录首列拓宽防折行、接管表固定列宽防长镜像撑爆；前端大文件模块拆解（`Dashboard` / `PipelineEditor` / `Environments` / `ApplicationDetail`）与后端三大核心 service 同包按领域拆解。

### 安全与加固

- **release 启动强校验全面收紧**（`80fd1907`、`372111f4`、`82d90d64`）：
  - `JWT_SECRET`、`METRICS_TOKEN`、`REDIS_PASSWORD`（启用 Redis 时）弱默认/占位值拒绝启动；`JWT_TTL` 超 24h 上限拒绝启动；通知 Webhook 非 `https://` 拒绝启动；`OUTBOUND_WEBHOOK_ALLOWLIST` 配置非法前缀拒绝启动；非法 bool/int/duration 环境变量 fail-fast；
  - `TRUSTED_PROXIES` 可信反代配置落地，防反向代理后限流误杀；`OUTBOUND_WEBHOOK_ALLOWLIST` 精准放行受控内网通知/Webhook 回调；
  - **LDAP 软删防复活**：管理员软删的 LDAP 账号在登录与定时同步时按 Unscoped 查库拦截，杜绝自动复活；
  - DAG `argocd_deploy` 节点运行时强制校验 `ApplicationID` 与 `EnvironmentID` 防跨应用/跨环境篡改；DAG 全节点 `webhook_url` 与 SSH 凭证统一加密脱敏；
  - `alertgw` 新增 `ALERTGW_SHARED_TOKEN` 共享令牌鉴权。
- **迁移引擎与数据库约束加固**（`8c0ec94c`、`e3c2c173`、`5ca67db7`，迁移 `0073` / `0076`）：
  - `0073` 拆分部署失败原因独立列 `deployment_records.error_message`（不再与发布备注混用）；
  - `0076` 将 `roles(name)` 与 `artifact_repositories(name)` 对齐为 `WHERE deleted_at IS NULL` 部分唯一索引（解决软删同名重建冲突）并补齐租约恢复扫描索引；
  - 含 `CONCURRENTLY` 的非事务迁移路径升级为词法安全 SQL 语句切分器（`pkg/database/sql_split.go`），正确处理字符串/注释/dollar-quote 内的分号；补充 `backend/migrations/README.md` 明确 `0050` 历史缺号规范。
- **部署与 K8s 生产清单加固**（`666111cd`、`ffb6d5b1`、`b69f4035`、`099baddf`、`89116c30`）：
  - `deploy/overlays/prod` 为 Redis 启用 PVC 持久化（`unideploy-redis-data`）并显式配置 `strategy: Recreate`（防止 RWO 卷滚动更新 Multi-Attach 卡死）；
  - 默认 `ALPINE_IMAGE` 升级为预装 `openssh-client`/`sshpass` 的 `unideploy/alpine-ssh:v1`（可经 `deploy/prepare-images.sh` 本地制备）；
  - 构建轮询超时 `PipelineService.pollTimeout` 改为随 `BUILD_TIMEOUT_MINUTES + 5m` 动态热更新；
  - `deploy/k8s/native-builder-rbac.yaml` 补齐跨环境主体与 Secret 权限，新增目标集群最小权限参考清单 `deploy/k8s/target-cluster-rbac.yaml`（含 `autoscaling` HPA `list` 权限）与 `unideploy-builds` → `unideploy-minio:9000` 网络放行指引。

### 修复

- **S11/S12 稳定性与状态隔离全量收口**（`82d90d64`、`31b8af66`、`76f4306d`、`891ba61f`、`74b37621`）：
  - 修复已删应用/流水线历史回看 500/404、软删级联清理、弹窗状态串扰、SSE/QueryKey 失效键对齐、DORA CFR 口径、暗色模式残余对比度及多副本部署边界；
  - 前端自动化测试扩充至 91 文件 / 776 用例（vitest setup 拦截未 mock XHR 杜绝 401 污染），后端 36 包单测 + 全量集成测试 `-race` 全绿。

## [1.3.0-rc.12] - 2026-12-16

### 新增

- **GitOps 漂移治理三层**（2134e92a/966c0520/0a4e7bed）：漂移归因（managedFields 写入者分析 + 旁路写入企微通知，签名去重）、一键回填（以集群为准反推 values 回写 Git，回填后复检 no_change 闭环）、接管设置免管字段透传 ArgoCD ignoreDifferences（Rancher live-only 元数据免管）
- **alertgw 告警适配层**（ed118ef8）：Alertmanager→IM 群机器人通道，E4 前置（12-16 起平台侧渠道暂摘，恢复见 deploy/.env）
- **仪表盘合并方案 8 面板改版**（402b6f3a）+ **逐项对齐 12-10 预览原型**（4278c710）：指标条、固定渐变表盘、流水线列（pipeline_name）、全站背景渐变与侧栏密度
- **编排画布节点卡片精修（方案 A）**（500ca007）
- 流水线引擎选项隐藏「原生构建」（24acb940）：历史 native 流水线回看与 DAG buildkit 节点链路全保留

### 修复

- **优雅关闭消除间歇性 10s 停顿与 SSE 排空阻塞**（be4f1ab2，E5 发现 27/36）
- **创建请求未落地超宽限自动收敛失败并释放互斥**（0793a6d6）
- **GitOps 一致性占比公式修正**（40e95486，漂移≥1 不再负分）、ArgoCD 应用集群归属过滤认 in-cluster 地址（f17f3e17）、漂移检测不可用显式化 + 健康分少样本护栏（e51f4574）
- **交付健康度维度列表窄屏溢出**（d0ce5330）
- API 语义收敛：Pod 终端缺 environment 参数 400（e8856af8）、通知测试发送失败 400（77921de0）、default_approvers 保存校验（3ac3b5f0）、通知 Webhook 空值=清空渠道（19995b52）、Pod 日志容器名无效 400（ca62655e）、Deployment 不存在返回空态而非 500（6aab2c3d）
- UI 精修：12-11 走查批 tab 按钮化/三按钮内联/部署记录列对齐/设置分组层级（88766337）、详情页选项卡分段控件（786cb7d0）、构建详情与 DAG 日志失败紧凑条（9ed7e445/c47a53d0）、全站巡检 13 项（1a3797c6）、应用详情三处误报样式（06e3dfe1）、已处理审批不再显示倒计时（fbbb0fd5）
- 测试：MainLayout 待审批角标 flaky 根治（634081f8，本机栈真 401 污染 authStore）

### 文档

- E4/E7 生产就绪勾选与演练记录（0001006c/1b2c5e6b/2d7be278）、12-10/12-11 前端走查台账归档（d3f98446）

## [1.3.0-rc.11] - 2026-12-09

### 新增

- **删除应用可选实时清理**（aab798c7/ee69e3d2）：删除时勾选清理 ArgoCD Application 与 GitOps 目录，二者独立勾选（`cleanup_argo_env_ids` / `cleanup_git_env_ids`）；同名同环境重建时 GitOps 校验通过直接复用旧目录
- **构建在途互斥（应用级并发=1）**（55bc19a6，迁移 0070）：触发预检同应用存在 pending/running run 即 409，单构建/DAG/webhook 全覆盖；部分唯一索引硬约束兜底并发竞态，存量重复在途 run 迁移收敛 aborted
- **流水线目标环境快照**（55bc19a6，迁移 0071）：触发时按编排部署节点解析环境 ID 定死 run 归属（环境改名不影响历史），流水线 tab 环境过滤改「快照命中 OR 部署记录推导」双路，构建中的 run 即可在环境视图可见
- **inline Dockerfile ARG 参数注入**（6969aa0c，迁移 0072）：自定义 Dockerfile 获得与模板同级的参数通道——ARG 声明解析自正文，参数值按环境存构建配置（仅非空值注入，空值=ARG 默认生效），未知键/保留键保存即拒；修复 kr-fe-pro-beta NPM_REGISTRY 空值回落公网源被 pnpm 锁文件策略拒绝的构建失败
- **DAG 泳道画布重构**（4280c766 + f6af1990）：纯 DOM 泳道 + 日志 Dock + 同阶段竖直连线（SameStageEdge）；节点卡片放大 184×120、名称/摘要两行截断，修复长名称显示不全；运行详情三处 P3 修复

### 修复

- **实时清理两处热修**（ad2b542f/3c1b9549）：spec 校验回退读取 spec.project（真实 ArgoCD 响应必不一致）；删除请求补传 `cleanup_argo=false` 修复删除参数无效
- **SSE 取票竞态与错误重连退避失效**（e662a986）
- **期望 vs 实际对比表误报配置漂移**（9debce7e）：values 接口静默回退时结果不可信，改为显式报错
- 构建记录保留应用名快照，应用删除后历史构建仍可读（c99afcea）
- UI 收敛：Header 状态胶囊行高与构建记录操作列防换行（776e2642）、发布记录表格化+构建记录表格/卡片切换（9a2c40c8）、全站主题系统与视觉优化（13254727）、应用详情环境选项卡胶囊分段+运行状态灯（11335e4c）、应用列表移除冗余列（3e487dc4）、对比表固定布局（0a981771）
- chore：本地 minio 预签名地址修正（25a72c8e）、e2e TLS CA 固化目录（6fb1567f）、12-07 UAT 审查记录归档（52c57fbf）

## [1.3.0-rc.10] - 2026-12-03

### 新增

- **多绑定模型：GitOps 绑定按环境独立成行**（7609fe32，迁移 0068 `application_gitops_bindings`）：应用 × 环境各持一份 binding（namespace / 仓库 / 分支 / values 路径），读取以绑定表为权威、主绑定兜底。毕业语义改为「毕业不消失」：已毕业环境保留绑定，dev/uat 可同时处于毕业态、环境数量任意增加；跨环境毕业三分支——首次转正、跨环境转正保留（默认）、显式「解除离开」；接管扫描占用与挂靠守卫同口径接入（4a512b36）
- **应用详情页环境选项卡**（3436d513）：概览 / 部署历史 / 流水线 / Pods / GitOps 配置 / 环境配置按环境页签隔离；构建配置 / 制品 / 成员管理为应用级共享区
- **构建配置按环境隔离**（bb031384）：镜像仓库、Dockerfile 等按环境存储，流水线与部署历史支持环境过滤
- **应用管理首页环境筛选重构**（b45cac2f）：移除首页环境下划选项卡（应用内环境选项卡保留），搜索与命名空间之间新增环境下拉，命名空间按环境级联，默认每页 20 条
- **DAG 编排默认与护栏**（b45cac2f）：节点库新建 buildkit 默认 `source=upstream`（消费上游节点工作区）；从应用环境页签进入画布时，argocd_deploy 目标应用/环境锁定为当前应用与进入环境（从 uat 进入只能发 uat），无环境上下文的入口保持可编辑
- **跨环境毕业弹窗显式化**（bcf15df6）：跨环境毕业可选择「转正保留」或「解除离开」，解除须勾选确认；首次毕业显式拒绝 `unbind_only`（db46d0ce）
- Dashboard 改版与视觉收敛：Hero KPI + 趋势并列细柱、DORA 空样本解释、环境概览双栏等高布局

### 修复

- **跨环境接管应用 Pod 按部署位置聚合**（cc4052b7）：此前只查询接管环境，毕业环境页签 Pod / 镜像显示为空；现按接管环境 / 部署记录 / 主绑定 / 绑定行四段位置聚合并行读取，毕业页签可见集群实际
- **解除离开二次确认**（1bf2f614）：毕业弹窗选「解除离开」须勾选确认才可提交（默认仍为转正保留），防止误丢环境绑定
- **pull secret 按环境兜底**（1bf2f614）：空 namespace 旧记录改按目标环境绑定解析，跨环境多绑定不再误用他环境主绑定的 namespace
- **部署目标解析防串环境静态守卫**（1bf2f614）：`resolveDeploymentTarget` / `deploymentTargetForRecord` / `deploymentObservationTarget` 调用点所在函数必须先 `ScopeAppToEnv`，AST 测试防回归
- 隔离与健壮性收口：删除应用同步软删按环境绑定行、构建配置读取 fail-closed、环境 values 写门禁与生产审批、租约续期命中判定与注册并发窗口收敛、Pod 状态对齐 kubectl 并按环境过滤

## [1.3.0-rc.9] - 2026-11-26

### 新增

- **接管渲染差异四类模式全量修复**（74853911，模板仓 gitops-configs `ccde779`）：UAT 63 个存量应用预览 12 重大 + 6 轻微 → 全部渲染一致。反推采集新增 pod 模板注解（`extraPodAnnotations`，yangtse/opentelemetry 等 webhook 注入）、pod 模板 `metadata.name`（`podTemplateName`，Rancher 形态）、`minReadySeconds`/`progressDeadlineSeconds`（滚动发布节奏参数显式渲染回）与 `selectorOmitApp`（Rancher workload selector 不含 `app` 键形态，渲染与现网逐键一致，消除 selector immutable 接管失败风险）；比对侧对称剔除 `affinity: {}` 空对象；5 套通用模板同步渲染分支（含测试 chart），向后兼容旧 values。**模板仓需先于后端部署**
- **接管 checksum/* 注解 ArgoCD 差异免管**（80349fc6）：反推模板无法复现原 chart 的内容哈希注解（随 ConfigMap 变化）。`ApplicationSpec` 支持 `ignoreDifferences` 透传，接管创建 Application 时从现网快照逐键生成 jsonPointer 免管规则（仅新登记生效；存量 Application 需手动 patch）
- **接管 selectorLabels——selector 不可变附加标签反推与渲染**（28475062）：Rancher 等工具创建的 Deployment 在 `spec.selector.matchLabels` 常带 Pod 模板用户标签（如 `version: secondary`），selector 为 immutable 字段，此前反推产物缺这些标签会导致预览重大差异、带病接管后首次 ArgoCD sync 即失败。现在反推提取非 `app` 标签写入 values 的 `selectorLabels`，4 套通用模板（templates-seed + gitops-configs 模板仓 `ec5b87e`，两者须同时就位：先同步模板仓再部署后端）渲染回 selector；自建应用默认 `{}` 渲染结果不变。含真实 Rancher 存量应用形态端到端一致性测试（渲染差异收敛为 none）
- 接管手动验证文档新增形态 D（selector 附加标签回归场景）与对应 FAQ

### 修复

- **netguard（出站 Webhook SSRF 防护）代理豁免收紧**（2ccd1b7a）：代理地址豁免由仅按主机名匹配改为 host:port 精确匹配——代理落在环回/内网主机时，原实现会让发往该主机任意端口的直拨绕过拨号层守卫（等于对该主机整机的 SSRF 放行）；同时每次拨号现读环境变量支持代理热更新，测试隔离代理环境变量做到环境无关
- **前端 antd 废弃 API 迁移**（dccbb6ce）：`Statistic.Countdown` → `Statistic.Timer type="countdown"`（审批倒计时）、`Modal destroyOnClose` → `destroyOnHidden`（12 处），消除控制台废弃警告，行为无变化
- 服务测试 `requireEventCount` 改为等待收敛（d68a0a6c）：状态收敛不代表事件已异步落库，全量并发下即时断言会偶发误报

## [1.3.0-rc.5] - 2026-11-17

### 新增

- **UAT 上线部署通用化**（2026-11-17）：compose 五个服务镜像引用参数化（联网机默认保留 digest 锁定，离线机 `.env` 纯 tag 覆盖绕开 digest 拉取）；`prepare-images.sh` 升级多源回退链（dockerproxy.net/daocloud/1ms/1panel）与 minio **源码自重建兜底**（clone 锁定 tag → Go 交叉编译 → alpine/git 底座打镜像，无 Go 工具链时输出手工指引）；DEPLOYMENT.md 入册离线 `docker save` 直传清单、GitLab Deploy Key 配置与证书生成路径

### 修复

- DEPLOYMENT.md `SECRET_ENCRYPT_KEY` 生成命令位数错误：`openssl rand -hex 16` 仅 16 字节，达不到 32 字节要求（会被启动强校验拒绝），修正为 `openssl rand -base64 32`

## [1.3.0-rc.4] - 2026-11-17

### 新增

- **镜像制备脚本与文档**（aecdcfc0）：`deploy/prepare-images.sh` 一条命令制备私有镜像（unideploy/minio retag、git-curl 执行器镜像），直连失败自动回退镜像源；新机部署不再依赖手工 retag，DEPLOYMENT.md §2.1 与 UAT_LAUNCH_PLAN 同步收口

## [1.3.0-rc.3] - 2026-11-17

### 新增

- **仪表盘改版方案 A**（7d56cd81/8628a772）：顶部态势条 + 指标语义色顶带；环境卡网格点名、DORA 评级降噪、活动分布条、趋势头摘要

### 修复

- 态势条异常应用计数与应用管理列表同口径（db53d473）；Pods 表格去除常驻横向滚动条、发布记录 DAG 构建号文案对齐（ca74990f）

## [1.3.0-rc.2] - 2026-11-17

### 修复

- **审计覆盖与豁免表校正**（2026-11-17）：`/ldap/sync` 顶层别名与 `/settings/ldap/sync` 同义但绕过审计——别名路径纳入审计同动作；豁免表失效键 `/settings/pipelines/notify/test` 修正为实际路由 `/pipelines/notify/test`，补 `/ldap/test` 别名与接管预览（只读干跑不落任何目标）豁免，启动时审计覆盖告警清零
- **部署凭据引导与 release 强校验对齐**（2026-11-17）：compose 插值报错与 `.env.example` 此前引导用户填 change-me/unideploy 类占位值，会被 release 强校验拒绝启动——全部改为强随机值生成指引；顺修 `.env.example` JWT 行注释粘连

## [1.3.0-rc.1] - 2026-11-16

### 安全

- **认证与授权边界收口**（生产就绪批次 B，2026-11-16）：①WS ticket 权限旁路封闭（ac7e087e）——ws-ticket 加入敏感 GET 拒绝列表、handler 再拒 API Token、票据绑 token_version、消费时重校验用户状态；②OAuth2 以 issuer+subject 唯一绑定外部身份（c203085f/c791bf79），同名不串号、改名不新建；③自定义角色生产部署/回滚按显式权限判定、未知角色默认拒绝（b6ca6433）；④出站外呼统一 netguard 三段校验（35fbe3ea）——入口/重定向/拨号时刻拒绝内网、回环、云元数据、CGNAT 与 DNS rebinding；⑤生产标记仅认显式 `is_production` 字段（85a14f40），名称含 prod 不再推断
- **生产配置启动强校验**（d45e6916，生产就绪第 20 项）：release 拒绝非法 DB sslmode（verify-* 必配 CA）、S3 凭证缺失/默认/占位、`INIT_ADMIN_PASSWORD` 弱默认 admin123 与占位符；错误输出只含变量名不含凭据
- **构建凭证应用级绑定**（94e87722，生产就绪第 12 项）：凭证收敛到应用流水线配置，保存/执行期同源校验，触发入参不可注入；环境级隔离仍为生产前置项

### 新增

- **集成对接与运维文档补全**（2026-11-16）：应用接入 Onboarding（docs/APP_ONBOARDING.md，接入前清单/步骤/验收）；出站 Webhook / 事件契约（docs/WEBHOOK_EVENTS.md，topic 清单、payload、HMAC-SHA256 验签、退避 1m/5m/15m/30m×5 次与重放防护语义）；平台自身升级 Runbook（docs/UPGRADE_RUNBOOK.md，前置检查/备份点/三形态升级步骤/迁移回滚矩阵）；DAG 节点 config 字段参考（docs/DAG_NODE_REFERENCE.md，7 种节点）；开发规范 CONTRIBUTING.md（每包 schema 测试约定、迁移规范、提交规范）与前端设计规范 frontend/DESIGN.md（令牌/七态色/暗色机制/测试坑）；ARCHITECTURE.md 新增第 12 张图「审批链状态机」（any/all 链式推进、ensureDecidable 守卫、重试重开语义）
- **部署正确性与目标镜像判定统一**（b6ca6433/496cce96，E5-4 发现 41 修复 8f7988d4）：轮询/Webhook/reconciler 三入口共用 `recordReachedTargetImage`——ArgoCD `image.tag` 参数命中 **且** `status.summary.images`（live 镜像列表）含目标 tag 才收敛；旧版本 Healthy 不再误判成功（坏镜像假成功窗口消除），Degraded 即 failed；kind 双副本真集群回归通过
- **多副本可靠性与租约体系**（fd6f7a19/33b6e1dc/c0ff2310/d22879ce）：Pod 优雅退出 40s + preStop 6s（E5-1 两轮 1502 请求零失败）；DAG 租约三列 0053（generation CAS 认领、心跳自杀、跨副本取消、周期接管）；DAG 运行定义冻结 0052（触发后编辑不影响在跑 run）；ArgoCD 节点恢复复用原部署记录 + 幂等键 0054（崩溃窗口不产生第二条发布）；失主副本重参选（发现 30 修复 091c9610）与事件发布 fencing（发现 38 修复 012762e8，假失败窗口消除）
- **审计与会话可靠性**（061b5472/60e9dd95/5e7c1f9f，生产就绪第 15/16 项）：审计可靠 outbox 0055（同步入队、dedupe 幂等投递、退避补派、积压/终态 failed 指标与告警）；短效 JWT + jti 会话吊销（登出即 401、续期轮换、Redis 故障鉴权 fail-closed 503）
- **剩余加固五项**（生产就绪第 19 项）：19a 密钥轮换运维手册（27df86f2）；19b Redis 锁失锁即停（be7bbf52）；19c 下载流式 SHA-256（cf0ec538）；19d DAG 变量优先级与未定义显式失败（1de3eead）；19e 工作区终态回收 + 补偿 GC（db594575）
- **备份/告警/CI 闭环**（4841748e/62c60ff2/221706b3/99d281dd，生产就绪第 20~24 项）：备份失败语义独立（缺 bucket/凭证/空 dump 非零退出）、本地/远端成功分开记录；告警按 K8s 拆分并实测 firing/resolved 全链；CI E2E 纳入发布门禁 + `kubeconform -strict` 全 overlay 负向样例；测试库每包独立 schema（6a5ed57d），CI 恢复默认并行 `-race`
- **部署配置增强**（c6310587/7b94177d/cd720093/54858207/4dace1db，生产就绪第 17/18 项）：NetworkPolicy 默认拒绝入站与构建命名空间隔离（CNI 需支持，kindnet 不生效）、构建 Pod 关闭 SA Token 自动挂载、HPA 2→4 副本与连接预算（扩缩实测待 metrics-server）、容量基线与人工扩容方案
- **文档体系重整**（2026-11-16）：UAT/生产双线口径（docs/UAT_LAUNCH_PLAN.md）；架构文档重写并重做全套 11 张 mermaid 图（旧 PlantUML 全部废弃删除）；PLATFORM_SNAPSHOT 重生成 v2.0（463 Go 文件/54 迁移/159 端点/30 指标实测）；已完成记录归档 `docs/archive/`；README/USER_GUIDE/CHANGELOG 全面更新
- **制品与流水线修复**（9d5b32e5/dd44f3e7，生产就绪第 8/13 项）：制品覆盖上传 Save 恰好一次（事务重试不重读流）；仓库删除同事务收敛子制品（软删一致、上传/删除互斥）

### 修复

- **前端静态检查清零与废弃 API 收敛**（2026-11-16）：eslint 0 错误 0 警告（react-refresh/only-export-components 六处按仓库既有 disable 注释模式登记；PipelineRunView 的 reload/nodeActions 依赖改为解构 refetch/mutate 保稳定引用的真修）；antd Modal `destroyOnClose` → `destroyOnHidden`（10 处，antd 5.29）；React Router opt-in `v7_startTransition`/`v7_relativeSplatPath`（v7 升级前噪音清零）；后端 15 个文件 gofmt 对齐（结构体 tag 对齐与文件末尾换行，纯格式）
- **E5 演练必修缺陷修复**（发现 30/35/38/39/40/41/42/43/44，全部回归）：失主副本重参选（091c9610）；环境探活有界并发 8（aae907f8，30 环境整轮 ≤3min）；失租旧主不再发布假失败事件（012762e8）；审批接口终态/过期守卫 + 悬挂审批单清理（a85c9c2f）；失败重试重新开放审批并恢复 external_ref 关联（68b97603）；部署孤儿周期恢复扫描（7c34c0cb，互斥占用 7 天→≤10min）；认证存储故障不再伪装 token 失效（591f9fae，503/50301）；DAG 终态孤儿三层收敛（a85c9c2f）。详见 docs/archive/E5_DRILL_RECORD.md
- **E2E 假 ArgoCD 语义对齐**（6a5ed57d 附带修复）：fake ArgoCD 实现 manifest 存储与 live 镜像 summary（`/sync` 空体不再覆盖清单），集成/e2e 成功判定回归到「live 真切换」口径

### 安全（2026-11-13 之前，P0/P1 审查批次）

- **compose 内置凭证缺省收紧**（P1-5.7）：docker-compose.yml 中 POSTGRES_PASSWORD/REDIS_PASSWORD/METRICS_TOKEN 三类 7 处插值从 `${VAR:-dev默认}` 改为 `${VAR:?拒绝启动}`——未在 deploy/.env 配置即拒绝启动，杜绝「忘了配就带着弱默认上生产」；.env.example 补三变量说明（本地开发公开默认值 `change-me-strong-password`/`unideploy-redis-dev`/`unideploy-metrics-dev`，生产必须覆盖）。`docker compose config` 双向验证（带 .env 通过/不带报缺失）

- **LDAP 集成级测试**（P2-8）：内置最小 LDAP 协议 fake server（BER 编解码，Bind/Search/Unbind，真实 TCP 往返不 mock 客户端内部），覆盖认证全链路——服务账号→(uid=%s) 搜索→用户 DN 两段式绑定语义、属性回填、用户密码错误统一文案、未知用户、空密码前置拒绝（防匿名 Bind 旁路）、服务账号密码失败、连通性测试、同步列表、连接拒绝退避重试，共 8 例；`go-asn1-ber` 随测试转直接依赖

- **SSRF 拨号时刻复查**（P2-1）：registry http.Client 在 release 模式替换 DialContext 为 `guardedDialContext`——URL 校验与实际建连之间的 DNS rebinding TOCTOU 窗口，在 dial 时刻对候选 IP 重过黑名单，任一命中整体拒绝（不静默跳到下一候选）；IP 字面量目标无 DNS 环节不做复查（入口校验已覆盖），TLS SNI/证书校验不受影响；`isBlockedIP` 补 CGNAT（100.64/10）、IETF 基准段（198.18/15）、0.0.0.0/8 与组播网段；dev 模式保持直连语义（本地 Harbor 形态不变）

- **outbox 终态 failed 告警 + compose Redis 认证**（P2-12）：新增 `unideploy_outbox_failed` gauge（派发循环每轮刷新）与两条告警规则（10m 派发失败 >10、终态 failed >20）——pending 类告警不覆盖重试耗尽的行，超限即通知已永久丢失；compose redis `requirepass` 与 backend `REDIS_PASSWORD` 缺省改用 `unideploy-redis-dev`（原为空密码仅靠 compose 网络隔离，k8s 形态本就必配），生产经 `.env` 覆盖

- **SIGTERM 主动摘流**（P1-8）：新增 `router.DrainAwarePing`——SIGTERM 置位排空标志后 `/readyz` 立即 503 让 LB/Service 摘流，未排空时保持原 DB 连通性语义；main 关停序列改为"置位→Shutdown→排空"。k8s backend-deployment 增加 preStop sleep 6s 对齐 readiness 传播窗口，消除滚动更新瞬窗 502；readiness_drain_test 补 3 个排空语义用例
- **SSH host key 校验确认**（P1-7）：known_hosts 预登记模式（`StrictHostKeyChecking=yes` + Secret 挂载）与默认 TOFU 模式的切换已实现且有测试覆盖（TestSSHDeployKnownHostsConfig，本次回归全绿）；残余为运营项——为存量 SSH 部署节点登记 known_hosts 后即自动切换严格模式

- **前端覆盖率门禁**（P2-3/P2-4）：vite.config 启用 coverage-v8 与 40% 起步阈值（statements/branches/functions/lines），CI 与本地 `npm test -- --coverage` 生效；补测 ErrorBoundary（兜底/重置跳转）、ProtectedRoute（守卫/replace 语义）、OAuthCallbackPage（错误 fragment/success 落库跳转/解析容错/profile 失败）、PipelineConsole（空态/列表渲染/URL 过滤透传/流水线过滤），前端全量 506 用例全绿
- **依赖审计阻断化 + trivy**（P2-5）：CI 的 `npm audit --omit=dev --audit-level=high` 去掉 `|| true` 改为阻断（HIGH+ 即失败，经 npm audit fix 清零存量 HIGH：follow-redirects）；backend job 新增 trivy fs 扫描（HIGH/CRITICAL 且存在修复版本即阻断，misconfig 待基线清理后启用）
- **shell 执行器测试**（P1-4）：Job 装配契约（脚本经 `/bin/sh -c` 独立参数传递的注入面锁定、失败不重试、30min 硬超时、TTL 自清理、资源限额）、缺 script 前置拒绝、提交失败上抛、ExternalRef 回写；native-builder SA 权限审计确认 Role 与代码实际动词逐一对齐、无多余授权

- **接管任务/条目不存在返回 404**（缺陷修复，handler 契约测试发现）：`FindTaskByID`/`FindItemByID` 此前返回裸哨兵 error，经 `response.Fail` 兜底为 500——接管任务的查询/重试/回滚对不存在 ID 全部误报服务器内部错误。repo 层改返回 `errx.NotFound`，三个消费入口一次到位；删除不再使用的 `ErrTakeoverTaskNotFound` 哨兵
- **三大 handler 契约测试**（P0-3）：新增 `tests/integration/handler_contract_test.go`，基于全量真实装配（newTestServer）覆盖 auth（登录 400/401/限流 429、改密/ws-ticket 认证前置、票据服务未装配 fail-closed 500）、deployment（未认证 401、参数 400、归属不可见统一 404、未知记录 404、回滚 Reason 必填）、takeover（补登记仅管理员、空载荷 400、未知任务 404）、webhook 重放去重的端到端接线验证

- **Webhook 投递重放防护**（P1-1）：新增 `webhook.ReplayGuard` 投递一次性消费判定（内存 TTL 24h，race 检测通过）——ArgoCD/Git Webhook 按 GitHub `X-GitHub-Delivery` / GitLab `X-Gitlab-Event-UUID` 强制去重，抓包重放同投递 ID 窗口内必拦截；Jenkins/通用 CI 回调支持可选 `X-UniDeploy-Delivery` 头（Jenkins Notification 插件无法自定义头，存量调用方行为不变，重放由回调幂等语义兜底：只推进在途构建）

- **E2E 冒烟进 CI**（P1-3）：新增独立 `e2e` job（postgres service + go 后端 dev 模式自举 8081 + Playwright chromium），`test:e2e` script 入 package.json；playwright baseURL 支持 `E2E_BASE_URL` 覆盖。顺带修复冒烟 spec 与路由收敛漂移（/deployments/history→/records?tab=deploys）与 SSE 用例的 running 断言竞态（SSE 响应改闸门延迟放行）

- **审计盲区修补**（P1-2）：auditRoutes 补 5 条漂移写路由——改密（PUT /profile/password）、应用成员增删（POST/DELETE /applications/:id/members）、**流水线节点审批 approve/reject**（部署审批有审计而节点审批没有）；新增 `ValidateAuditCoverage` 启动自检：写路由未同步审计表且未显式豁免（外部回调/连通性探测共 10 条）时启动即 Warn 列出，消除映射表与 router.go 靠注释人工同步的漂移风险

- **多副本 Redis 强制化**（P0-1）：release 模式下启用选主的多副本部署（POD_NAMESPACE 已配置且 LEADER_ELECTION≠off）未配置 `REDIS_ADDR` 直接拒绝启动——WS 票据/登录限流/GitOps 分布式锁依赖 Redis 共享，静默降级进程内存会使限流阈值、跨副本票据、并发写仓互斥全部失效且无运行时症状。选主启用判定收敛为 `Config.IsLeaderElectionEnabled()`（与 main 装配一致），Redis 连接失败在多副本形态下 Fatal 拒启为既有行为，本次补齐「未配置」分支的可测化（`ValidateRedisRequirement` 表驱动测试）

- **移除 `repro-decrypt` 诊断工具**（P0-1）：该工具可将任意密文解密为明文直出 stdout，无审计/无确认/无访问控制。诊断场景改用"DB 查密文 + 一次性脚本解密"。
- **SECRET_ENCRYPT_KEY 格式校验前置**（P0-2）：新增 `crypto.ParseKey` 统一解析规则，config 启动校验复用之——格式非法（解码后非 32 字节）在 release/dev 两种模式都拒绝启动（与运行时 `crypto.Init` 行为一致）；release 缺失拒绝启动为既有行为，本次补齐可测化与文档（`.env.example` 占位值改注释态并修正生成命令）
- **/metrics 加 Token 鉴权**（P0-5）：新增 `METRICS_TOKEN`，配置后无 `Authorization: Bearer <token>` 的请求一律 401（常量时间比较防时序）。原方案为可选+release 启动 Warn，评测后收紧为 **release 模式强制配置**（`ValidateMetricsToken` 拒启；指标含部署量/队列深度等业务面，端点误暴露即泄露）；k8s 部署经 envFrom(unideploy-secrets) 注入不受影响，Prometheus 侧需同步配 bearer_token。原 NetworkPolicy 方案因集群 CNI（kindnet）不支持策略引擎降级为 Token 兜底，网络隔离增强方案在 `docs/DEPLOYMENT.md` 留痕
- **补 platform_events 3 条告警**（P0-6）：事件积压（>50）、最老 pending 滞留（>10 分钟）、10 分钟派发失败（>10 次），消除事件总线（SSE 推送/出站 Webhook/通知转写上游）停摆的告警盲区；告警规则 9 → 12 条

### 新增（2026-11-13 之前，P0/P1 审查批次）

- **备份任务失败/停滞告警**（P1-5.2）：prometheus 新增 `unideploy-backup` 告警组——`DatabaseBackupJobFailed`（kube_job_status_failed 10m，critical）与 `DatabaseBackupStale`（CronJob 26h 未调度，warning）；S3 备份在 DEPLOYMENT.md 升级为「生产必配」。备份脚本三件套此前只能静默失败，告警是「恢复能力可信」的最后一环（备份演练已验证脚本本身可用，见修复段）。promtool 校验 16 条规则通过

- **前端暗黑模式**（P1-5）：全局主题切换（顶栏「切换主题」按钮，`data-theme` 落 localStorage 刷新保持）+ Ant Design dark algorithm 接入 ThemeContext；落地方式为 `--ud-mix-base` 随主题互换（浅色纯白/暗色深板岩），既有 `color-mix(... var(--ud-mix-base))` 的 tint 背景（表格斑马纹、pill 底色、卡片渐层等）零改动自动适配；暗色下逐页排查修补硬编码浅色残留（DORA 变更失败率告警卡改 color-mix 随主题自适应；登录页按设计保持浅色）。前端全量 546 用例 + `tsc -b --force` 全绿，镜像重建后浏览器实测：暗色文字/菜单/状态色对比正常、主题刷新持久化、浅暗双向切换
- **Grafana 总览仪表盘**（观测栈收尾，评估结论：24+ 指标族已全量暴露但零消费面，最小落地为 provisioning 自动装配）：compose 新增 grafana 服务（127.0.0.1:3000，`GRAFANA_ADMIN_PASSWORD` 缺省 `unideploy-grafana-dev`），数据源与「UniDeploy 总览」仪表盘开箱即用（`deploy/grafana/`）——5xx 错误率、SSE 连接、DB 连接池、HTTP/部署/流水线速率、部署耗时与外部 API p95、outbox/platform_events 积压、ArgoCD 漂移、Redis 存活共 14 面板；compose 实测面板渲染正常（HTTP 面板可见 k6 压测尖峰）
- **文档再同步**（P2 文档漂移修复，评测遗留最后一项）：PLATFORM_SNAPSHOT 迁移计数 38→48、repro-decrypt 残留引用清理（工具已移除）、制品存储 S3 现状与 artifact-migrate 入表、「上生产前必做」P0 六项逐项复核后全部标记闭环（🐛1/2/3/4/6/8 均已修，含本会话的 METRICS_TOKEN 与告警规则）；DEPLOYMENT.md 监控栈段落补 Grafana 与告警规则 12→14 条；CHANGELOG 补迁移 0039~0048 台账（原「缺 0040+」缺口闭环）
- **迁移 0039~0048 台账补记**（P2 文档漂移修复）：Native 构建引擎（0039 provider/native_config）、构建凭证库（0040 build_credentials，AES-GCM 落库）、基础镜像库（0041）、DAG 编排数据模型（0042 pipeline_nodes / 0043 节点 archived / 0044 pipeline_approvals）、性能索引四件（0045~0048 platform_events status/created、deployments app_env_created、takeover_items sync_status，均 CONCURRENTLY 不锁写、不能在事务块内执行）此前无 CHANGELOG 记录；PLATFORM_SNAPSHOT 迁移计数同步 38→48
- **k6 造数与首轮基线**（P2-11）：`setup/seed-baseline.sql` 一次性灌入 K1~K7 数据规模基准（用户 500 / 应用 1k / deployment 10w / artifacts 5w / platform_events 50w，全部 `k6_` 前缀可重置、全终态不触发后台任务）；新增 sse.js（K4 400 连接挂住）、ws-logs.js（K5 日志流建连）、pipeline-storm.js（K6 constant-arrival-rate 触发风暴）、approval-takeover.js（K7 审批+接管读混合）四个脚本；首轮基线 6/7 场景全过（p95 9~25ms、SSE/WS 零失败），结果与局限记入 `docs/K6_BASELINE.md`。**基线揪出列表延迟真坑**：应用列表对 `deployment_config_snapshot` 缺失的应用同步拉 Git（不可达仓库即等满 10s 超时），造数补快照后 K2 p95 从 10.02s 降到 25.26ms——真实环境快照回填不及时同样踩中，已在基线报告标注运营注意项

- **制品存储迁移工具 + k8s 切换清单**（P1-5）：新增 `cmd/artifact-migrate`（以 DB artifacts 记录为对账锚点：`--dry-run` 规划 / 正式迁移 / `--verify-only` 复核三态，逐对象 sha256 强校验、桶内一致幂等跳过、不一致自动重拷修复、孤儿文件只统计不删除、并发 worker 可控）并纳入 backend 镜像构建；k8s backend-deployment 启用 `ARTIFACT_STORAGE_BACKEND=s3` 并解除 PVC 挂载（PVC 对象保留为回滚数据源，观察期后单独删除），backend 增加 ephemeral-storage 限额（S3 上传先落 /tmp 临时文件，上限对齐 ARTIFACT_MAX_SIZE_MB）；runbook 落 `docs/DEPLOYMENT.md`「制品存储切换」。验证：单测 7 例 + compose 全链路演练（2MB 制品 dry-run→复制 1→verify-only 全一致→s3 模式 API 读回 sha256 一致→回切 local 正常）
- **制品存储后端可切换（P1-5 前置）**：compose 支持 `ARTIFACT_STORAGE_BACKEND` 环境变量覆盖（默认 local）；双副本 S3 演练通过——2MB 制品上传/下载/删除、跨副本内容 sha256 一致、副本重启后制品保留、本地目录零写入。k8s 清单切换、历史数据迁移工具与停机窗口另行执行

### 修复（2026-11-13 之前，P0/P1 审查批次）

- **Webhook 集成测试夹具对齐**：fake ArgoCD 保留并返回提交的应用清单，覆盖目标 image.tag 校验；发送 Webhook 前等待异步清单写入，避免 started_at 已落库但外部写入尚未完成的窗口。fake GET 不提供成功健康状态，确保成功断言来自 Webhook 而非轮询。
- **统一 SQL 迁移启动路径（P2-5.11）**：开发、compose、K8s 默认均由内嵌 SQL runner 与 schema_migrations 管理版本；运行时拒绝 DB_AUTO_MIGRATE=true，AutoMigrate 仅保留测试用途。新增存量 AutoMigrate schema 接管、历史数据回填与重复启动测试；K8s startupProbe 提供约 660 秒启动窗口。无版本表库升级前须备份并在副本演练，历史 SQL 回放会执行数据回填。
- **Executor 统一 Cancel 语义（P2-4.3）**：①运行中取消——shell/ssh_deploy 执行器的 watch 收到取消信号后原样返回，已提交的 K8s Job 滞留至 ActiveDeadline（30min）/TTL（1h）才回收；改为与 git_clone 同款 deleteJobOnCancel（独立短超时 ctx + 幂等容 NotFound），取消即删 Job 并留痕节点日志。②恢复重放——进程重启前 running 节点拉起的 Job 成孤儿（watch goroutine 已消亡）只能等 TTL；新增可选 ResourceCanceler 接口（CancelExternal），引擎重放恢复时凭落库 ExternalRef 统一代调回收，shell/ssh_deploy/git_clone/buildkit 四执行器全部实现，未实现/未注册静默跳过由 TTL 兜底。注意：取消中断 ssh_deploy 远端 docker 滚动替换属预期语义，目标机状态以节点重跑为准
- **部署终态收敛 reconciler（P2-3.5）**：部署 running 超过 pollTimeout（10min）后原逻辑判 failed 即停止跟踪，其后集群实际同步成功也无对齐（状态永久停在 failed）。新增领导者周期任务 ReconcileTimedOutDeployments（每 10min）：started_at 超过 pollTimeout+5min 宽限的 running 记录按 ArgoCD 实际状态补收敛——目标镜像匹配且 live 为 success 终态 → CAS success（回滚历史结算 + 终态事件 + 耗时指标），否则 CAS failed；ArgoCD 不可达跳过本轮下轮重试；既有 7 天 FailStaleActiveDeployments 保留为最终兜底。GitOpsImage 存量记录维持 live 镜像匹配路径
- **部署链路正确性三修（P2-3.4/3.6/3.7）**：①3.4 Webhook 收敛校验目标镜像——started_at 已写、ArgoCD 镜像参数未写完成的窗口内，外部 sync 的旧 Healthy/Synced 事件会把部署误标 success；收敛 success 前改读 ArgoCD 应用 `image.tag` 参数与记录目标镜像比对（`argocd.HelmParameterValue` 支持 source/sources 双形态），不匹配视为外部 sync 不收敛（带 GitOpsImage 的存量记录原按 live 镜像校验，不受影响）；②3.6 回滚审批开关独立判定——`rollback_require_approval` 原须叠加 `require_approval` 才生效，只开回滚审批的环境回滚被静默直接执行；改为独立判定（审批流入口与 developer 生产回滚申请授权两处），默认免审批语义不变；③3.7 审批链 order 校验——链判定原依赖 `current_step > 0`，数据旁路写入 order=0 首步即整链退化为单级审批（任何单级审批人一票通过全链）；ApproveTx/RejectTx 改按步骤行存在性判链，迁移 0049 清理存量 order ≤ 0 非法配置（置空回退单级，写入侧 Validate 本就要求正整数）。测试：三场景 RED→GREEN 各 1 例 + 全量回归
- **部署配置快照改 stale-while-revalidate（P2-4.2）**：应用列表/详情此前在快照缺失时同步拉 GitLab（仓库不可达即阻塞至 10s 超时——k6 基线实测 K2 p95 10s→25ms 的差距全在这），后台任务再每 5 分钟对全部应用无差别全量拉取。改为：请求路径只读库内快照（纯内存装配），缺失返回「尚未同步」提示并触发异步补齐（single-flight 去重、30s 超时、失败仅日志不阻断）；快照缺失/超过 24h TTL 才刷新，后台周期任务跳过新鲜快照——Git 请求量从「应用数 × 每 5 分钟」降为「变更驱动的少量补齐」。SaveValues 落快照的即时刷新路径保留
- **镜像变更 Git 双写一期（D1，发布流程改造 R-一期）**：部署/回滚/审批执行此前只把 `image.tag` 写入 ArgoCD Helm 参数——Git 里 `apps/<app>/values.yaml` 停在旧 tag，Git 与 live spec 持续漂移（「按 Git 重建得旧版本」「ArgoCD 对 image 永久 drift」）。新增 `CommitImageTag`：ArgoCD 写入成功后 best-effort 提交同一 tag 到 values 文件（仓库锁 + last_commit_id 乐观锁与在线编辑/接管写入互斥；YAML Node 原地改 tag，注释/键序/其余字段保留；tag 已一致 no-op）。提交失败不回滚部署——ArgoCD 参数仍是事实来源（patch 优先、双写为对账），仅告警日志提示 values 落后。单测 3 例（分离结构/整串镜像/no-op）+ 部署/回滚/审批三条链路集成断言
- **备份恢复演练首次全流程通过**（上线判定门槛达成）：compose 网络内一次性 postgres:15 容器挂载真实三脚本（backup→verify→restore --clean）对开发库全量演练——28 张业务表恢复+逐表行数一致、restore --clean 幂等重放通过、演练库零残留，记录落 docs/RESTORE_DRILL.md（季度演练制）。**演练当场揪出两个脚本真缺陷并修复**：①backup.sh 库名提取 `${DATABASE_URL%%\?}` 仅匹配单字符后缀，带 `?sslmode=disable` 查询串时漏进备份文件名（改 `%%\?*`）；②verify.sh `dropdb` 位置参数遇带查询串 URI 回落本地 socket 致临时库残留（改 psql `DROP DATABASE WITH (FORCE)` 与建库同连接方式）；backups/ 入 .gitignore
- **5.1 API token read scope 收敛**（P0-B）：原实现 read scope 放行全部 GET——只读 token 即可横读用户列表/审计日志/系统设置/凭证等管理合规面。改为 `sensitiveReadPrefixes` 管理面/合规面 GET 前缀清单（/users、/roles、/settings、/audit-logs、/credentials、/tokens）对 API Token 一律 403；业务只读（应用/环境/部署/流水线/制品等）不受影响。有意不新增「管理 scope」：API Token 面向自动化集成，管理操作应经人登入执行（偏离清单原文「独立 scope」方案，更简更严）。scope 门单测补 7 例
- **5.4 RBAC 未知角色 fail-closed**（P0-B）：`BuiltinPermissions` 对未知角色原回退 developer 全套 11 项权限——未知角色只可能来自数据旁路（直改库/JWT 篡改），fail-open 使旁路身份获得全功权限。改为返回空权限集并拒绝；合法主角色恒为内置四角色，自定义角色走 user_roles 显式分配不受影响（fallbackRole=users.Role 主角色列的合法解析路径保留）
- **3.2 Cancel 环境授权与审批人校验**（P0-B）：原实现仅路由层 PermDeploymentsCreate+成员可见性——developer 可取消他人已 approved 的生产部署（否决审批的旁路）。新增 `authorizeCancel`：approved 取消限管理员/运维/该部署审批人（403）；pending_approval 发起人本人可撤回、他人需过环境部署授权（与发起同门槛）。集成测试锁定 developer 拒绝→管理员放行→互斥释放全链路
- **3.3 审批执行先落库后调外部**（P0-B）：原实现先调 ArgoCD 再 `TransitionStatus(approved→pending)`——迁移失败/0 行命中（记录被并发取消）时部署已在集群发生而平台显示 failed 且轮询不启动，违反自身「先落库后调外部」原则。改为 `TransitionApprovedToPending` 单条 CAS（approved→pending+started_at 原子写入）：**兼执行互斥**——并发重复执行（多副本恢复/重复触发）仅一个命中，0 行命中显式 409 放弃且绝不触碰集群；ArgoCD 调用移到落库之后，失败收敛兼容 approved/pending 双来源；恢复路径 CAS 冲突（另一副本已受理）改记 info 不再误计 expired。新增 failpath 测试断言「ArgoCD 失败时 started_at 已写」锁定顺序
- **3.1 回滚历史预污染补偿**（P0-B 首项）：CreateRollbackTx 不再在落库事务内预写「其后成功部署标记 rollback」——原实现回滚尚未发生即改写历史，ArgoCD 调用失败后旧版本实际仍在运行而台账永久显示已回滚、无补偿回写。改为历史改写延迟到回滚记录**真实收敛 success 之后**（`settleRollbackHistory`，轮询 finish 与 ArgoCD Webhook 两条终态路径同权触发），回滚失败历史保持原样；标记查询排除回滚记录自身防自我改写。存量两条 failpath 测试断言从「失败保留预标记」翻转为「失败不预污染历史」（旧断言即旧缺陷的契约化），成功路径补「发起时未标记→收敛后才标记」时序断言
- **P0-A 设计审查修复四件**（docs/DESIGN_REVIEW_FIX_PLAN.md 第 1 批）：①**4.7 节点状态落库错误上抛**——引擎对 UpdateNodeStatus/SaveNodeOutputs 三处 `_ =` 静默吞错改为带重试上抛：执行前 running 写失败拒绝执行节点（防副作用后断跟踪重复执行）、终态写失败收敛 failed 显式暴露、产出写失败先存产出后落终态（产出失败→节点 failed→重试重跑再生产出，防 DB 已 success 而产出缺失下游变量静默为空）；②**D2 制品物理清理闭环**——TTL 清理（CleanArtifacts）同步物理删除本批软删对象（原只软删 DB 行，S3/PVC 对象永久累积），新增 `GcArtifactTombstones` 墓碑对账 GC（软删满 24h 宽限期的记录逐条物理删除、成功即硬删墓碑、失败保留下轮重试），接保留策略周期任务（与 TTL 开关无关）；③**4.6 制品删除顺序**——`Delete`/`DeleteRepository` 改先软删记录后物理清理（原先删物理文件后删记录，DB 删除失败即「记录在文件无」永久 404；物理失败降级告警不阻塞用户意图）；④**D3 密钥轮换盲区**——reencrypt 补 build_credentials.secret（0040 AES-GCM 落库，原轮换即全部构建凭证不可解密），新增 `CoveredColumns` 覆盖注册表防复发；reencrypt 包补测试基建（每测试专属临时库隔离）
- **运行视图 API 错误兜底 + 审批节点画布高亮 + SSH 表单校验与连通测试**（P0 三项体验修复）：
  - **运行视图加载失败误导性空态**：viewsQuery/runQuery 报错时此前直接落入「没有 DAG 节点」空态文案，网络抖动被误读为流水线未编排。改为 Result warning「加载失败」+ 重试按钮（refetch 自愈）；runQuery 失败单独以 Alert 提示且画布仍以最近一次数据渲染；画布区域包 ErrorBoundary（key epoch 重挂载恢复渲染错误），节点 data 补 run_id 供审批倒计时拉单
  - **审批节点挂起不可感知**：approval+running 的画布节点此前与普通运行节点无差别，审批人不知道在哪等。新增黄色呼吸灯动画（`.ud-approval-pulse`，CSS 动画覆盖内联样式）与真实倒计时文案（「剩余 X 小时 Y 分钟」/「审批已超时」），RunNode 内轻量轮询审批单（10s 重试节流，30s 时钟），不依赖 react-query 以兼容裸渲染测试
  - **ssh_deploy 表单零校验 + 连通性无验证手段**：host/port/username/password/private_key 此前无任何即时校验（antd inputs 非受管 Form 不吃 rules），错误只在运行时被后端拒绝。前端失焦即时校验（与后端 executors 白名单同源正则：域名/IPv4、端口 1-65535、用户名字符集、凭证按认证方式二选一），新增「测试连接」按钮联动 `POST /api/v1/pipelines/ssh/test`（后端起临时 alpine K8s Job 试连一次目标机，远端仅执行 echo 探针；复用部署白名单、凭证走 Secret 挂载不落日志、Job+Secret 用后即焚、审计豁免清单登记无状态探测）；接口超时放宽到 150s（探测 Job 最长 120s），前端测试 19 例全绿
- **应用列表「资源限制」列崩溃**（现网截图复现）：库内 `deployment_config_snapshot` 残缺（如 `'{}'::jsonb`）时 Go 端 containers 零值序列化为 `null`，前端 `LimitsCell` 直接 `cfg.containers.length` 抛 TypeError 落 ErrorBoundary 整页白屏。前端补空值守卫（containers 缺失/null/空数组统一按「未同步」Tooltip 展示）；k6 seed 快照改真实形态（`{"replicas":1,"containers":[{"name":"app","cpu_limit":"500m","memory_limit":"1Gi"}]}`）消除造数与现网形态偏差；ApplicationListPage.test 补 null/undefined 两例回归（matchMedia stub 需放行 lg 断点）
- **审查修复（第五批复核）**：CI e2e 后端启动补 `SERVER_PORT=8081`（CI 干净 checkout 无本地 .env，godotenv 落空回退默认 8080，健康检查/vite 代理对不上必挂）；seed-baseline.sql 行级 DELETE 统一前置满足 FK 顺序（artifacts.application_id 无 CASCADE，二次执行原顺序必违例，已实测连跑两次通过）；registry release 模式 Transport 改包级单例（原每次调用新建 client 独占连接池，idle 连接/FD 随调用频率累积）；出口代理形态显式处理——走 HTTP(S)_PROXY 时 DialContext 收到的是代理地址，代理作为受信基础设施跳过内网黑名单（经代理流量的目标 IP 拨号时刻不可见，注释声明该边界）；测试恢复进入时旧值防 CI release 模式泄漏、慢速 resolver 才真正验证 dnsResolveTimeout；pipeline-storm 阈值改 storm_failures 承担（http_req_failed 对业务 4xx 误报）+ 死分支清理
- **GitLab push 自动触发从未生效**（缺陷修复，P2-7 补测发现）：`ParseGitPushPayload` 以 `repository` 键存在与否区分 GitHub/GitLab——GitLab push payload 同样带 `repository` 对象，恒被 GitHub 分支截胡得到空 RepoURLs，`HandleGitPush` 永远匹配不上仓库。改为以 GitLab 专有的 `object_kind` 字段判定提供方；新增 `git_webhook_test.go` 锁定解析与签名（含 GitLab 真实形态回归锚点）；`registry_webhook_test.go` 更名 `argocd_webhook_test.go`（实测 ArgoCD，命名与内容对齐）
- **审计中间件截断请求体**（缺陷修复，制品 S3 演练发现）：`Audit` 为生成摘要只读取前 64KB 后把 `c.Request.Body` 整体替换为截断缓冲，导致任何超过 64KB 的请求体在 handler 侧解析失败——制品 multipart 上传返回 400「缺少制品文件」，大体量 JSON 同样被截断。改为只缓存前缀、剩余流经 `io.MultiReader` 原样接回，multipart 整体跳过缓存（文件二进制对摘要无意义且 `c.FormFile` 依赖完整流）；新增 `TestAuditBodyPassthrough`（128KB multipart + 100KB JSON 回归）
- **反向代理请求体上限**（缺陷修复，P1-5 演练发现）：frontend nginx 与 k8s ingress 均未配置请求体上限，nginx 默认 1m 使超过 1MB 的制品上传在网关即 413（后端 512MB 上限形同虚设）。`nginx.conf` 加 `client_max_body_size 512m`，ingress 加 `proxy-body-size: "512m"`，与 `ARTIFACT_MAX_SIZE_MB` 默认值对齐
- **compose/Prometheus 补齐 METRICS_TOKEN**：P1-6 收紧为 release 强制后，compose（`APP_MODE=release`）旧清单直接拒绝启动；补 `METRICS_TOKEN` 注入与 Prometheus 启动时 sed 渲染 bearer 令牌（真实令牌只存 `.env`），k8s 侧 ServiceMonitor 启用 `bearerTokenSecret`、`prometheus-k8s.yml`/`prometheus-scrape.yml` 改 `bearer_token_file`；`.env.example` 与 `docs/DEPLOYMENT.md` 同步「未配置拒绝启动」语义
- **合并 0028/0029 同号迁移文件**（P0-3）：`0028_deployment_and_takeover.sql`、`0029_gitops_and_retry.sql`，消除 golang-migrate 类工具 duplicate version 风险；全部语句幂等，已过漂移门禁
- **README 迁移计数修正**（P0-4）：`0001~0036` → `0001~0038`，目录树与生产执行说明同步

## [1.2.0] - 2026-10-11

### 新增

- 数据库迁移 0033~0036：DORA 指标与审计查询复合索引——`pipeline_runs (pipeline_id, status, finished_at)`（lead time）、`deployment_records (application_id, status, started_at)`（MTTR LATERAL）、`takeover_items (status, finished_at)`（接管落地聚合）、`audit_logs (action)`（审计过滤）；全部 `CREATE INDEX CONCURRENTLY` 不锁写，迁移文件按单语句拆分并同步调整漂移测试为逐语句执行
- 镜像 Tag 列表 30s TTL 缓存：部署表单/详情页高频刷新不再每次直连镜像仓库

### 性能

- K8s clientset 全链路共享缓存（10 分钟 TTL，kubeconfig 变更自动重建）：Pod 列表/日志/资源树/workload/namespace 等此前每次请求重建 RESTConfig 与连接的 9 处路径全部接入
- 仪表盘 Overview 的 9 个独立聚合查询并行执行，接口耗时从串行累加降为最慢一路
- 应用 Pod 列表多环境并行查询，延迟不再随环境数线性叠加
- 通知 outbox 派发批量预载部署记录：单条 `IN` 查询替代每条通知逐次 `FindByID`
- 前端路由全量懒加载 + vendor 分包（react/antd/echarts/xterm 独立 chunk）：首屏 JS 从 3.2MB 单文件降至约 342KB，echarts/xterm 仅在用到时加载，vendor 长效缓存
- 前端轮询治理：Pod 日志抽屉 SSE 事件按应用过滤（不再被无关应用事件触发重拉）、失败部署面板轮询对齐 60s 兜底约定、仪表盘 overview/trends 统一为 TanStack Query `refetchInterval`

### 修复

- `gitops.PatchFile` 返回语义反转的存量缺陷：`withLockRetry` 的 `unchanged`（true=无变化）被直接透传为对外的 `changed`，与接口注释及调用方约定相反，导致无变化时误报"已提交"、有变化时误报"未变更"（现取反转换，三个 writer 测试恢复通过）
- `TestGitOpsDeploymentLifecycle` 自「GitOps 并发线」提交后从未跑绿：测试构造的 ApplicationService 缺 GitOps 锁装配；conflict 场景仍校验旧架构「提交前重读拒绝」语义，现对齐新契约——GitLab 400 乐观锁过期触发写入器重读重试，第二次提交基于最新内容且部署链路最终成功

### 文档与清理

- README 精简重写（53KB → 约 13KB）：修正 migrations 数量、Go 版本、设置聚合页路径、发布记录菜单等 8 处过时描述，去除与 Swagger/CHANGELOG 重复的 90 行 API 清单与功能进度表
- 删除一次性/交接/过程类文档：docs/handoff/（10 个任务包）、docs/superpowers/（7 个实施计划与 spec）、版本对比说明、P0 交付报告、takeover-registration/workbench、功能变更流水账
- 清理构建产物与残留：frontend/dist、*.tsbuildinfo、根目录孤儿 node_modules/.vite、.superpowers 预览残留、已合并的 charm-today worktree

## [1.1.0] - 2026-09-23

### 新增

**存量应用自动接管功能（Phase 5.8）**——将集群中已存在的 Deployment 纳入 GitOps 管理，全程不修改集群负载：

- 扫描指定环境的 Deployment，自动判定可接管 / 已纳管 / 被管理，并按镜像特征匹配模板
- 自动反推 values（镜像/副本数/端口/env/资源限额/探针等）并生成 Chart.yaml 与 meta.yaml
- 渲染一致性验证：本地 `helm template` 渲染与现网 Deployment 结构化 diff，差异分级 none/minor/major（major 拒绝接管）
- 写入 GitLab 应用模板仓：三件套（values/Chart/meta）单次 commits API 原子提交，冲突需显式 overwrite
- 创建 ArgoCD Application（multi-source `$values` 引用）：创建时 auto-sync 关闭，首次 Sync 确认 Synced/Healthy 且无资源变更后再开启（prune/selfHeal 均 false）
- 支持批量接管、失败重试（任务级）、整批回滚（删 Application 与 Git 文件，集群 Deployment 保留）
- GitLab 仓库配置管理：CRUD + 测试连接（purpose=template），Token AES-GCM 加密落库
- 4 套通用 Helm 模板（java-springboot / go-generic / node-generic / generic）与上传脚本 `scripts/upload-templates.sh`
- 前端：接管扫描/预览/任务三页面（3s 轮询）与 GitLab 仓库设置页
- 文档：架构文档、运维手册、用户手册、上线检查清单、手动验证文档

### 修复

- GitLabRepo / TakeoverTask / TakeoverItem 模型缺 `TableName()`，GORM 默认复数化生成 `git_lab_repos` 等错误表名，与 `0026_takeover.sql` 迁移不一致
- `gitlab.NewClient` 未剥离 URL 中的项目路径（如 `.../group/repo.git`），导致后续 API 拼接出错误路径返回 404
- `DB_AUTO_MIGRATE=true` 时 AutoMigrate 缺少 takeover 相关模型，开发环境建表不完整
- 通用模板渲染完整度不足导致接管误判 major：补齐 Deployment 元数据用户标签（`extraMetaLabels`，如 business/team）、`spec.strategy` 滚动更新策略、initContainers 的 `imagePullPolicy`（按容器自身镜像推导）与 `securityContext` 渲染；容器字段白名单同步扩展
- 模板匹配新增 Java 运行时环境变量特征（`JAVA_OPTS`/`JAVA_HOME`/`SPRING_PROFILES_ACTIVE`/`JAVA_TOOL_OPTIONS`/`CATALINA_HOME`），镜像名无特征的自研镜像不再落到 generic 兜底
- `upload-templates.sh` 使用 GitLab commits API 不存在的 `upsert` action（改为按文件存在性选择 `create`/`update`）、变量引用紧邻全角括号导致 bash 解析失败
