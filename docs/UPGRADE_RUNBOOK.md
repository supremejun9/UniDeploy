# 平台自身升级 Runbook

> 面向运维：把 UniDeploy 平台从版本 A 升到版本 B 的标准流程与回滚方法。安装首次部署见 [DEPLOYMENT.md](DEPLOYMENT.md)；数据库迁移器语义细节见 DEPLOYMENT.md「数据库迁移」。UAT 阶段每次升级仍按本 Runbook 执行并留痕（操作者/版本/时间/结果）。

## 0. 关键事实（决定流程形态）

- 迁移 SQL **内嵌在二进制/镜像里**，与代码版本严格配套——「回滚镜像」必须回滚到当时配套的旧镜像，旧镜像不会执行新迁移，但**迁移是前向的**：已经应用到新版本（当前 v2.0 最新 `0088`，共 **87 个迁移文件**，其中 `0050` 为历史永久缺号，详见 `backend/migrations/README.md`，**勿因缺号误判漏执行**）的库不能被旧版本"降级"。
- 迁移幂等、单事务原子（`CONCURRENTLY` 索引文件走词法安全非事务切分路径）；多副本由 advisory lock 串行；迁移失败进程 Fatal，K8s 重启重试。
- 版本回滚 = **恢复升级前备份 + 回滚镜像**（或接受新迁移保留、仅回滚应用镜像——仅当新迁移对旧代码无害时，须逐版本判断）。
- 配置强校验：升级引入的新必填配置（如新增 `METRICS_TOKEN` 类）会让 release 直接拒启——**先看 CHANGELOG「安全/新增」节确认新增必填项，再动镜像**。

## 1. 升级前置检查（D-1 天）

| # | 检查 | 通过标准 |
|---|---|---|
| 1 | 目标版本在 UAT 环境先升级并跑冒烟（登录→环境→Git→构建→部署→回滚→审计） | 全部通过 |
| 2 | 读 CHANGELOG Unreleased：新增必填配置 / 迁移清单 / 行为变更 | 已列入本次变更项 |
| 3 | 新迁移评审：`git diff <旧版本>..<新版本> -- backend/migrations/`，确认幂等、无破坏性 DDL、无数据回填意外 | 评审留痕 |
| 4 | 当前库版本确认：`SELECT max(version) FROM schema_migrations;` 与目标版本迁移号差值 | 记录 |
| 5 | CI 全绿（backend/frontend/e2e/config-scan） | build-images 产出目标 tag 镜像 |

## 2. 备份（升级窗口第一步，必做）

```bash
# 推荐（Compose / K8s 统一入口）：将 PostgreSQL dump 与 deploy/.unideploy.secrets 加密种子捆绑打包并生成 SHA256SUMS
./deploy/unideployctl.sh backup

# 或手动触发验证：
#   compose：执行 scripts/db-backup/ 三脚本（backup → verify → restore 验证到隔离库）
#   k8s：触发 CronJob unideploy-db-backup 一轮，确认 last_local_success / last_remote_success 刷新
```

- 备份必须**同时包含当时的 `SECRET_ENCRYPT_KEY`**（`unideployctl.sh backup` 自动捆绑 `.unideploy.secrets`），并验证到"恢复进隔离库且行数一致"（[RESTORE_DRILL.md](RESTORE_DRILL.md) 口径）才算有效备份点。
- 记录恢复点（bundle / dump 文件名 / S3 对象 / sha256）。

## 3. 升级执行（按形态）

### 3.1 `unideployctl.sh` 一键平滑升级（Docker Compose / K8s 推荐）

```bash
cd /opt/unideploy/app && git fetch && git checkout <目标 tag/commit>

# Compose 模式：若使用源码现场构建（image_tag: local）附加 --build；离线机先执行 offline-bundle --load 后直接 upgrade
./deploy/unideployctl.sh upgrade --build

# K8s 模式：先在 deploy/unideploy.yaml 更新 platform.image_tag 为目标版本标签，再执行 upgrade
# （严格只读保留 deploy/.unideploy.secrets，自动合并 deploy/.env.local 扩展变量并滚动更新）
./deploy/unideployctl.sh upgrade
./deploy/unideployctl.sh status
./deploy/unideployctl.sh logs unideploy-backend
```

### 3.2 原生 systemd

```bash
cd /opt/unideploy/app && git checkout <目标 tag/commit>
cd backend && CGO_ENABLED=0 go build -ldflags="-s -w" -o /opt/unideploy/unideploy ./cmd/server
sudo systemctl restart unideploy && journalctl -u unideploy -f   # 同样观察迁移日志
cd ../frontend && npm ci && npm run build && sudo cp -r dist/* /var/www/unideploy/
```

### 3.3 K8s（CI 镜像，禁手工 build）

```bash
# 镜像 tag = commit SHA；改 overlay 镜像 tag 后
kubectl -n unideploy rollout status deploy/unideploy-backend --timeout=660s
kubectl -n unideploy logs deploy/unideploy-backend | grep -E 'applied=|migrat'
```

仅在新旧行为可以混跑时采用滚动更新：旧副本继续服务，新副本先跑迁移（advisory lock 串行，后到者等待）；迁移失败直接走 §4 回滚。

### 3.4 跨 0060/0064 的构建切换（Compose、systemd、K8s 通用）

旧构建 Job 即使平台副本退出也可能继续推送镜像，且不受新版预留表约束。跨 0060/0064 时本节覆盖 §3.1–§3.3 和 §4 的通用启动顺序，不允许新旧后端混跑：

1. 关闭所有入口（含 Webhook、API、队列、定时触发及自动重试），排空旧副本的在途构建。在**每个构建集群和命名空间**核对旧 Job、Pod 和孤儿任务，及时保全 Job 回执与仓库证据，不等 Job TTL 到期后再取证。不能确认排空则保持暂停。
2. 停止**所有旧后端和执行副本**，禁止编排器或自动扩缩容将其拉起，保持新版后端为零副本。停稳后再次核对所有构建集群的 Job 与 Pod；如还有活动或无法确认对象，停止切换。
3. 预先准备并记录目标镜像摘要或二进制校验和；迁移和启动使用同一份产物。数据库须已就绪。用目标版本执行 `unideploy --migrate-only`（`DB_MIGRATE_ENABLED=true`、`DB_AUTO_MIGRATE=false`）。Compose：确认 `unideploy-backend` 指向已准备的目标镜像后运行 `docker compose run --rm --no-deps unideploy-backend --migrate-only`。systemd：以相同执行用户、后端配置及数据库 TLS 设置运行目标二进制。K8s：用同一镜像、后端环境和 TLS 挂载的一次性 Job，具备数据库网络访问权限，设置 `args: ["--migrate-only"]`。要求退出 0 并核对目标库迁移账本已记录 0064；此模式不启动 HTTP、恢复任务或执行器。
4. **仍不启动后端**：对照所有已落库的 BuildKit `IMAGE_REF`、各构建集群 Job 和仓库回执核对 `build_image_reservations`。0064 只回填运行时已落库的输出，不会在重启时再执行。对缺失的完整带 tag 镜像引用，由两人复核后补登（`ON CONFLICT (image_ref) DO NOTHING`，不改现有归属，不为无法确认的节点或轮次分配归属）。保存原 Job、仓库证据、补登清单与核对结果；有未确认项就维持零副本。
5. 排空、迁移和补登均通过后，才启动已记录的目标产物（启动后会自动恢复运行）。确认无旧执行副本再恢复接单。若需回滚，继续封停构建并保持执行者停止，核对实际已应用迁移和恢复点；旧镜像不能保证已用 tag 不被再次分配，不能直接起旧执行者恢复构建。

升级包含 DAG 审批轮次变更时，后端与前端一并切换，审批操作者须刷新页面。旧运行若有成功审批但无法证明对应轮次，禁止恢复或原地重试；先核对已经发生的外部操作，再决定是否重新发起。

### 3.5 跨 0073～0079 升级专项注意事项

跨 `0073`～`0079`（v1.3.0-rc.12 → v1.4.0）包含多项不可逆结构变更、历史数据回填与生产 K8s 清单调整，升级前请逐项核对：

| 迁移 / 变更 | 影响与必检项 |
|---|---|
| `0073`（部署失败原因独立列） | 为 `deployment_records` 新增 `error_message TEXT`，存量记录无破坏性变更，可安全前滚。 |
| `0074`（构建模板版本快照） | 新建 `build_template_versions` 并为存量模板回填当前版本快照、为模板构建配置回填钉住版本号；升级后编辑构建模板只影响新版本，存量应用需在构建配置中显式切换版本。 |
| `0075`（删除死表 `credentials`） | **不可逆 DDL（`DROP TABLE IF EXISTS credentials`）** 并放宽 `environments.registry_url` 默认值；虽然全仓业务早已零引用，但若需回滚到依赖该表的极早期版本，必须依赖升级前数据库备份恢复，不能仅回滚镜像。代码克隆凭证已收敛至「系统设置 → 构建凭证（Git Token）」。 |
| `0076`（软删唯一索引与性能索引） | 将 `roles(name)` 与 `artifact_repositories(name)` 切换为 `WHERE deleted_at IS NULL` 部分唯一索引，并补充 `pipeline_runs` 租约恢复复合索引（`CONCURRENTLY` 非事务执行）。若历史库内存在多条**未软删**的同名角色或制品库，索引创建会失败，升级前先检查去重。 |
| `0077`（多环境流水线隔离） | 流水线按「应用 × 环境」独立拆行并回填 `environment_id`；升级后请按环境核对各应用流水线配置及 Git Push 分支过滤规则。 |
| `0078`（`takeover_items` 归属列转原生 UUID） | 先释放非空/默认约束并清洗历史空串/非法值为 `NULL`，再将 `application_id`/`environment_id` 转为原生 `UUID`。如原表有异常脏数据会被规范化为 `NULL`（未登记语义）；此变更同样属于前向结构升级，回滚需走备份恢复。 |
| `0079`（GitOps 绑定回填校验） | 幂等复跑 `0068` 的守卫式回填，确保所有 `applications.gitops` 主绑定均在 `application_gitops_bindings` 存在对应行；本版本保留 `applications.gitops` 列作为回退读源，不删列。 |
| **K8s prod Redis PVC + Recreate** | `deploy/overlays/prod` 将 `unideploy-redis` 卷从 `emptyDir` 改为 `PersistentVolumeClaim`（`unideploy-redis-data`）并设定 `strategy.type: Recreate`。首次 apply 会触发 Redis 短暂重建（先杀旧 Pod 再挂载 RWO 卷起新 Pod），请确认集群存在可用默认 StorageClass（或按需在 `redis-pvc.yaml` 指定 `storageClassName`），避免在业务高峰无窗口直接 apply。 |
| **新增/收紧的环境变量核查** | 升级前对照 `deploy/unideploy.yaml.example`（及 `backend/.env.example`）与 [DEPLOYMENT.md](DEPLOYMENT.md)「生产配置强校验」逐项核对：`JWT_SECRET` / `METRICS_TOKEN` / `REDIS_PASSWORD` 不得为弱值或占位符；`JWT_TTL <= 24h`；反向代理部署补配 `TRUSTED_PROXIES`；内网 Harbor 补配 `REGISTRY_ALLOW_PRIVATE_ENDPOINTS=true`；内网通知/回调补配 `OUTBOUND_WEBHOOK_ALLOWLIST`；自定义扩展环境变量（`OAUTH2_*`、`BUILDKITD_TOML`、`ARGOCD_WEBHOOK_TOKEN` 等）放入 `deploy/.env.local` 跨升级持久化；目标集群 K8s RBAC 应用最新 `deploy/k8s/target-cluster-rbac.yaml`。 |

### 3.6 跨 0080～0088（v1.4.0 → v2.0.0）去 Helm 化大版本升级专项注意事项

**高危警告**：从 `v1.4.0`（公共 Helm 模板 `templates/*` + `apps/<env>/<app>/values.yaml`）升级至 `v2.0.0`（原生 Kustomize `envs/<env>/<app>/`）包含**不可逆 DDL 与 GitOps 仓库目录契约切换**，**严禁在未拆除非级联 ArgoCD Application 的情况下直接原地滚动升级后端或直接清空旧 GitLab 仓库**！

1. **不可逆结构迁移（`0085_v2_gitops_foundation.sql`）**：
   - `0085` 执行 `ALTER TABLE applications DROP COLUMN IF EXISTS takeover, DROP COLUMN IF EXISTS gitops, DROP COLUMN IF EXISTS graduation_attempted_at`，彻底移除旧版双 JSONB 列与毕业状态机，仅保留 `application_gitops_bindings` 为唯一事实源，并将 `notification_outbox.deployment_id` 拓宽为 `VARCHAR(255)`；
   - `0086`～`0088` 新增 `project_groups`、`project_group_members`、`application_secrets`、`release_trains`、`release_train_items` 等表及定时休眠、归档 Git Tag、Tag/Monorepo 流水线触发、镜像仓自签 TLS 等列；
   - 一旦执行 `0085` 之后若需回退 `v1.4.0`，**必须使用升级前备份包执行 `./deploy/unideployctl.sh restore <bundle.tar.gz> --yes` 恢复数据库与密钥种子**，绝不可仅回退后端镜像。
2. **现网真实业务 100% 零中断、零 Pod 重启切换 SOP（必读）**：
   - 若旧环境已纳管现网运行业务负载（如 UAT 切换或存量平台迁移），**必须严格遵循 [V2_ARCHITECTURE_UPGRADE_PLAN.md](V2_ARCHITECTURE_UPGRADE_PLAN.md) §10.3「UAT 下线旧平台、清库重装与真实业务无损重纳管完整操作手册」的 4 条红线与 6 步拆弹顺序**（先停旧 `unideploy-backend` → 三步物理拆弹法置空 `syncPolicy` 与 `finalizers` 后 `--cascade=orphan` 摘除旧 ArgoCD Application → 反查 0 引用后再切换/清空 GitLab 配置仓 → 仅清理业务负载顶层旧追踪标签、不动 `spec.template` 与 `unideploy-regcred-*` → 部署 v2.0 并以首同步零差异 0 重启重新导入）；
   - 同步在被管理目标集群更新 `kubectl apply -f deploy/k8s/target-cluster-rbac.yaml`（补齐零读 Secret SSA、1-Pod 金丝雀 `apps/deployments` 写权限与 CronJob 手动触发 `batch/jobs create` 权限），在构建集群更新 `kubectl apply -f deploy/k8s/native-builder-rbac.yaml`（含 `unideploy-target-operator` 借用构建主体）。

## 4. 回滚

| 场景 | 动作 |
|---|---|
| 新副本迁移失败、旧副本未重启 | 先从账本核对前序已提交的迁移，再判断旧版本是否可用或需恢复备份；跨 0060/0064 继续按 §3.4 停止构建 |
| 服务升级后功能异常，新迁移**已应用** | 首选：恢复升级前备份到隔离库验证 → 停服 → 恢复备份 → 回滚镜像 → 起服。数据丢失窗口 = 备份点到回滚时刻，事先评估 |
| 新迁移对旧代码无害（纯加列/索引类，逐版本判断） | 仅回滚应用镜像、保留新 schema；在 CHANGELOG 标注「库版本领先应用版本」 |

**禁止**：手工 DROP/改写 `schema_migrations` 制造"降级"；对已应用新迁移的库直接上旧镜像并期待其处理新列（GORM 模型漂移测试会拦，但运行时行为不可预期）。

## 5. 升级后验证（冒烟清单）

1. `./deploy/unideployctl.sh status`、`curl /healthz`、`/readyz` 与前端首页 200；
2. 迁移日志 `applied=N skipped=M` 与预期一致（当前最新迁移 `0088`，全量共 **87 个文件**，因 `0050` 为历史永久缺号，全量已应用时 `skipped=87`）；二次重启 `applied=0 skipped=87`；
3. 登录 → 环境 test-connection → 构建一次 → 部署一次（`envs/<env>/<app>/` Kustomize 提交 + 目标镜像收敛）→ 回滚一次（核对 `krusty` Diff 预览）；
4. SSE/事件：部署页实时状态刷新；Webhook 订阅端收到 `deployment.succeeded`（验签）；
5. 监控：`/metrics` 200（带 `METRICS_TOKEN`）、Grafana 面板有新数据点、无新告警 firing；
6. 备份 CronJob / `postgres-backup` 侧车或 `./deploy/unideployctl.sh backup` 正常产出非空归档。

## 6. 留痕模板

```
日期/操作者：
升级版本：A (<sha>) → B (<sha>)
新增必填配置：
迁移范围：<旧版本>..<新版本>（applied=N；当前最新迁移 0088，共 87 个文件含 0050 历史缺号）
备份点：<bundle.tar.gz 或 dump 对象 / sha256>
冒烟结果：
回滚预案是否 rehearse：
```

UAT 阶段可简化为 §1.1/§2/§3/§5/§6 五步；生产阶段的正式变更窗口另按 [PRODUCTION_READINESS_PLAN.md](PRODUCTION_READINESS_PLAN.md) E7 执行。
