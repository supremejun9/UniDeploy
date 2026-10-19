# Changelog

本项目遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 格式。

## [Unreleased]

### 安全

- **移除 `repro-decrypt` 诊断工具**（P0-1）：该工具可将任意密文解密为明文直出 stdout，无审计/无确认/无访问控制。诊断场景改用"DB 查密文 + 一次性脚本解密"。
- **SECRET_ENCRYPT_KEY 格式校验前置**（P0-2）：新增 `crypto.ParseKey` 统一解析规则，config 启动校验复用之——格式非法（解码后非 32 字节）在 release/dev 两种模式都拒绝启动（与运行时 `crypto.Init` 行为一致）；release 缺失拒绝启动为既有行为，本次补齐可测化与文档（`.env.example` 占位值改注释态并修正生成命令）
- **/metrics 加可选 Token 鉴权**（P0-5）：新增 `METRICS_TOKEN`，配置后无 `Authorization: Bearer <token>` 的请求一律 401（常量时间比较防时序）；未配置保持网络层隔离假设（release 启动 Warn）。原 NetworkPolicy 方案因集群 CNI（kindnet）不支持策略引擎降级为 Token 兜底，网络隔离增强方案在 `docs/DEPLOYMENT.md` 留痕
- **补 platform_events 3 条告警**（P0-6）：事件积压（>50）、最老 pending 滞留（>10 分钟）、10 分钟派发失败（>10 次），消除事件总线（SSE 推送/出站 Webhook/通知转写上游）停摆的告警盲区；告警规则 9 → 12 条

### 修复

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

[1.2.0]: https://gitlab.bitv-ex.com/devops/UniDeploy/-/compare/1.1.0...1.2.0
[1.1.0]: https://gitlab.bitv-ex.com/devops/UniDeploy/-/compare/1.0.0...1.1.0
