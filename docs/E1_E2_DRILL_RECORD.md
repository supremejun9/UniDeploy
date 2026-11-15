# E1/E2 演练记录

> 方案见 `docs/E1_E2_DRILL_PLAN.md`；格式对齐 `docs/RESTORE_DRILL.md`。
> 形态裁定：本机 kind 集群（kindest/node v1.34.0）预演——K8s API 语义真实（StatefulSet/fsGroup/Secret 挂载），
> 非目标生产集群；生产集群首次安装时按同款判据复查。全程限定 `unideploy-drill` 命名空间。

## 阶段一：2026-11-14 postgres:15 TLS 实活启动（第 2 项硬门槛）

### 环境与对象

| 项 | 值 |
|---|---|
| 集群 | kind `unideploy`（v1.34.0，单节点 control-plane） |
| 命名空间 | `unideploy-drill`（新建，与存量 argocd/demo-app 隔离） |
| 镜像 | `postgres:15`（digest 1c0580e85dcf，`kind load docker-image` 注入；集群内直连 Docker Hub 被限流） |
| 证书 | 演练自签 CA（30 天）+ 服务端证书，SAN 覆盖 svc 全名/localhost/127.0.0.1 |
| Secret | `unideploy-secrets`（DB_PASSWORD / POSTGRES_SSL_CERT / POSTGRES_SSL_KEY / DB_TLS_CA），仅含阶段一所需键 |

### 清单变更（演练发现缺陷已修）

**发现：k8s 形态 postgres 仅 `ssl=on`，未强制 TLS。** 默认 pg_hba 仍接受明文 TCP（compose 形态 D20 已用
hostssl-only pg_hba，k8s 清单漏配同款语义）。修复 `deploy/k8s/postgres-statefulset.yaml`：
新增 ConfigMap `unideploy-postgres-hba`（local trust + hostssl scram-sha-256，非 TLS TCP 无匹配即拒），
挂载 `/etc/postgres-hba` 并以 `-c hba_file` 启用。kubeconform -strict 20/20 通过。

### 步骤与结果（判据逐项）

| 判据 | 方法 | 结果 |
|---|---|---|
| 1. 就绪且 ssl=on | Pod Ready + 启动日志 `database system is ready to accept connections` | ✅ |
| 2. 私钥权限 | 容器内 `ls -lL`：`tls.key` = `-rw-r-----`（0640）root:postgres，进程 uid=999 经组权限可读 | ✅ |
| 3a. sslmode=require | 跳板 Pod 跨 Pod 连 svc FQDN，`pg_stat_ssl.version` | ✅ TLSv1.3 |
| 3b. verify-full 证书校验 | `sslrootcert` 指向演练 CA，host=svc 全名（含 SAN 校验） | ✅ TLSv1.3 |
| 4. 明文被拒 | `sslmode=disable` 连接 | ✅ `FATAL: no pg_hba.conf entry ... no encryption` |

### 备注

- 首个 Pod 曾卡 Terminating（ImagePullBackOff 后沙箱清理挂起），`--force --grace-period=0` 删除后重建即正常，属 kind 节点长寿命偶发，非清单问题。
- 跳板 Pod（pg-jumper）与 CA ConfigMap 留存供阶段二使用；演练密码仅存集群 Secret，未落仓库。

### 结论

**第 2 项硬门槛（目标 postgres:15 镜像 + 实际挂载权限 TLS 启动 + 证书校验连接）在 kind 预演中达成**，
路线图第 2 项按「kind 已验 / 生产安装复查」记录勾选。清单修复（pg_hba 强制 TLS）待提交。

## 阶段二：2026-11-14 全栈安装 + 全量迁移 + 真实部署链路冒烟

### 环境与对象

| 项 | 值 |
|---|---|
| 镜像 | `unideploy/backend:drill`、`unideploy/frontend:drill`（HEAD 构建，`kind load` 注入；清单 ghcr 占位经 kustomize build 后处理替换） |
| 命名空间 | overlay `unideploy-prod` 构建产物后处理为 `unideploy-drill`（仓库 overlay 未改动） |
| Secret | `unideploy-secrets` 分四档注入（仅阶段一键 → +JWT/加密键 → +初始口令 → 全量含 S3），材料仅存集群与 /tmp |
| 外部依赖 | 集群内 MinIO（S3 后端必需）、集群内 ArgoCD v3.5.2（argocd ns 存量）、宿主机 GitLab CE 3480（部署配置仓硬依赖，见发现 3） |

### release fail-fast 负向验证（逐档拒绝，判据全部命中）

| 档 | Secret 状态 | 启动行为 |
|---|---|---|
| 1 | 缺 JWT_SECRET | 拒绝：`JWT_SECRET 必须在 release 模式下显式配置` |
| 2 | 缺 INIT_ADMIN_PASSWORD | 拒绝：`为弱默认值 admin123，禁止在 release 模式启动` |
| 3 | 缺 S3 三键（backend=s3） | 拒绝：`ARTIFACT_STORAGE_BACKEND=s3 必须显式配置 S3 连接，缺少: S3_ENDPOINT, S3_ACCESS_KEY, S3_SECRET_KEY`（逐项列出） |

### 清单变更（演练发现缺陷已修，提交 1c49ae6f / 05a12382）

1. **runAsNonRoot 数字 UID 缺失**（backend/redis/minio 三清单）：镜像 USER 为非数字用户名时 kubelet 报
   `cannot verify user is non-root` 直接拒绝启动，官方镜像同样命中。补 runAsUser/runAsGroup/fsGroup
   （backend 100/101/101，redis 999/1000/1000，minio 1000/1000/1000）。
2. **leader RBAC `resourceNames` 卡死选主**：apiserver 对 create 请求先授权后解析 body，授权时拿不到
   对象名，`resourceNames=["unideploy-backend-leader"]` 使 create 一律 403（SAR 带名查询 allowed 与
   实际 POST 被拒矛盾实证）；后台任务永不启动。去掉 resourceNames，保持 namespaced get/create/update。

### 步骤与结果（判据逐项）

| 判据 | 方法 | 结果 |
|---|---|---|
| 迁移全量 | backend 启动内嵌迁移，日志 `SQL 迁移执行完成 applied=53 skipped=0`；`schema_migrations` count=53 max=54 | ✅ |
| MigrationDrift 抽查 | information_schema/pg_indexes：pipeline_runs 租约三列（lease_owner/lease_expires_at/lease_generation）、deployment_records.idempotency_key、artifacts 部分唯一索引（repo+name+version WHERE deleted_at IS NULL） | ✅ 3/3 |
| Pod 就绪 + 探针 | backend×2/frontend×2/redis/minio/postgres 全 Running；/healthz、/readyz 200 | ✅ |
| 初始管理员 | INIT_ADMIN_PASSWORD 注入 → admin 自动创建（auth_source=local）→ /api/v1/login JWT Cookie → /api/v1/profile | ✅ |
| 多副本选主 | Lease `unideploy-backend-leader` 被单副本持有（RBAC 修复后） | ✅ |
| 对象存储 | MinIO 就绪后 backend 探测通过，`unideploy-artifacts`/`unideploy-workspace` 双桶自动创建 | ✅ |
| 指标鉴权（E2） | 无 token → 401；Bearer METRICS_TOKEN → 200 且暴露 unideploy_* 指标 | ✅ |
| 环境连通（E2） | 环境 e2-drill test-connection：K8s Discovery v1.34.0 + ArgoCD（/api/v1/version 404 走 session/userinfo 回退）双绿 | ✅ |
| 真实部署链路 | 建应用 demo-app（模板仓渲染 values 至 GitLab）→ 创建部署 → UniDeploy 写 image.tag=drill → ArgoCD Application `demo-app-e2-drill` upsert+同步 → demo-app ns Deployment 2/2 Running（镜像 demo-app:drill） | ✅ 端到端 |

### 演练发现（非缺陷修复，部署方须知）

3. **部署配置仓仅支持 GitLab REST API（v4）**：`internal/gitlab` 客户端为纯 /api/v4 实现，
   Gitea 等非 GitLab API 的 git 服务不能充当部署配置仓。生产前置检查需明确该依赖。
4. **ArgoCD v3 兼容性**：/api/v1/version 在 v3.5.2 返回 404（客户端已有回退，探活可用）；
   本地账号需 argocd-cm 声明（`accounts.<name>: apiKey`）+ argocd-rbac-cm policy 绑定角色
   （v3 拒绝为 admin 账号签发 token，且自定义 `p, role:x, *, *, */*` 行会被 casbin 判非法，
   用内置 role 绑定）；**每个环境名需预建同名 AppProject**（demo-project 缺失时部署 403/400）。
5. overlay `unideploy-prod` 构建产物中 Secret 为占位符，与已存在的真实 Secret 同名——
   `kubectl apply` 全量产物会覆盖真值；安装 runbook 应明确先建 Secret 或从产物中剔除该文档（本次已按后者执行）。

### 备注

- 宿主机演练配套：Gitea 3000（ArgoCD 存量应用仓库）、GitLab CE 3480（部署配置仓）；
  Grafana 本地栈为让出 3000 端口已暂停（演练后可恢复）。
- ArgoCD RBAC 曾两轮收紧验证：403 → policy 配置 → 撞 server 重载窗口（部署请求先于 enforcer 生效）→ 复跑通过。
- 首次部署 Demo 镜像 `demo-app:drill` 为 backend 镜像别名（`docker tag` + `kind load`），仅验证链路非业务冒烟。
- 阶段二判据全部通过；E1「建库迁移」达成，E1「升级预演」在阶段四（dump 回灌 + 0053/0054 对称回滚）。

### 结论

**阶段二通过**：全栈在 kind 真实集群安装即演练成功，fail-fast 三档逐级拒绝符合设计，
53 个迁移全量应用且模型漂移抽查一致，初始管理员登录与真实 GitLab→UniDeploy→ArgoCD→Pod 部署链路端到端打通。
两个清单级缺陷（runAsNonRoot UID、leader RBAC resourceNames）在官方镜像/真集群上同样会命中，
已修复入库（1c49ae6f、05a12382）。

## 阶段三：2026-11-15 仿真数据灌注（生产规模）

脚本入库留存：`scripts/drill/phase3_seed.sql`（generate_series 批量生成，幂等护栏：
检测到 `drill-user-*` 即中止；全部生成数据为终态 success/failed/cancelled，避免
后端派发器/租约恢复任务拾取在途记录）。执行方式：`kubectl exec -i` 经 stdin 送入 psql，
`ON_ERROR_STOP=1`，`\timing` 逐步计时。

### 目标行数 vs 实际

| 表 | 目标 | 实际 | 说明 |
| --- | --- | --- | --- |
| users | 50（含自定义角色） | 50 | 新增 3 个自定义角色（drill-qa/sre/release-manager）+ 11 条 user_roles 绑定 |
| applications | 300 | 300 | 含既有 demo-app |
| environments | 30 | 30 | 含既有 e2-drill；前 5 个标记 is_production |
| deployment_records | 50k（各状态分布） | 50,005 | success 35,001 / failed 10,004 / cancelled 5,000（≈70/20/10）+ 冒烟 5 条 |
| deployment_approvals | 5k | 5,000 | approved 70% / rejected 20% / 已过期 pending 10% |
| pipeline_runs | 20k（终态/失败分布） | 20,000 | success 80% / failed 10% / cancelled 10% |
| pipeline_run_nodes | 80k | 80,000 | 每运行 4 节点，节点状态随运行状态推导（失败节点带 failure_detail） |
| audit_logs | 200 万（最大表） | 2,000,026 | 20 批 × 100k 分批灌注，防大事务 |
| artifacts | 5k（无物理文件） | 5,000 | 仅元数据，storage_key 指向不存在的对象 |
| platform_events | 200k | ~200k | done 95% / failed 5%；failed 行 next_attempt_at 推远 +365 天防派发器重试 |

### 判据核验

| 判据 | 结果 | 状态 |
| --- | --- | --- |
| 核心列表/详情接口抽 3 个页面响应正常 | 部署列表 200（0.06s，total=50005）；部署详情 status 200（0.03s，ArgoCD 资源健康态实活返回）；应用列表 200（0.04s，total=300）；审计日志 200（热查询 0.19s，total=2000026；首查 4.1s 为冷缓存 + 全量 count） | ✅ |
| vacuum analyze 完成 | 全部 16 张表 VACUUM ANALYZE 完成 | ✅ |
| 记录灌注耗时与库体积 | 数据灌注主体约 2.5 分钟（部署记录 19.5s、审计日志 20 批合计 ~70s、平台事件 47.7s）；VACUUM ANALYZE ~3s。整库 **1034 MB**，其中 audit_logs 894 MB、platform_events 66 MB、deployment_records 27 MB。该库作为后续 E3 备份演练的数据源 | ✅ |

### 演练发现

6. **容器 /dev/shm 默认 64MB 撞并行 vacuum**：audit_logs（2M 行、5 个索引）VACUUM ANALYZE
   时并行 worker 需 64MB 动态共享内存，`could not resize shared memory segment ... No space
   left on device`。无需重启容器，`SET max_parallel_maintenance_workers = 0` 后重跑通过；
   修复已固化进脚本。生产如遇同类问题可调大容器 shm 或在维护窗口禁用并行。
7. **合成应用触发部署配置快照异步补齐 warn**：应用列表接口会异步为每应用补齐
   deployment_config_snapshot，合成应用无 GitLab values 文件 → 每应用一条 404 warn 日志。
   不影响接口响应（列表 38ms 返回），属合成数据的预期噪声；真实环境不会出现。

### 结论

**阶段三通过**：生产规模数据（含 200 万审计日志最大表）灌注完成、判据全过；
接口在 50k 部署 / 2M 审计日志规模下热查询均在 200ms 内。该库留作 E3 备份演练数据源。

## 阶段四：2026-11-15 升级路径预演（dump 回灌 + 0053/0054 对称回滚）

按方案 §6 以「dump 回灌 + 手工降级」等效覆盖增量迁移接管路径。dump 留存
`/tmp/drill-e1/unideploy-stage3.dump`（`pg_dump -Fc`，174 MB，16.3s，含阶段三全量数据）。

### 步骤与结果

| 步骤 | 操作 | 结果 |
| --- | --- | --- |
| 全量备份 | `pg_dump -Fc` 演练库（1034 MB） | ✅ 174 MB / 16.3s |
| 副本库回灌 | `createdb unideploy_restore` + `pg_restore -j2 --exit-on-error`（dump 拷入 Pod 内文件执行） | ✅ 15 表行数逐一 MATCH（部署 50,005 / 审批 5k / 流水线 20k+80k / audit_logs 2,000,026 / 制品 5k / platform_events 200,503 / users 50 / apps 300 / envs 30 …），schema_migrations=53 |
| 手工降级 | 副本库执行 0053/0054 注释内对称回滚 SQL（DROP `cancel_requested`/`lease_expires_at`/`lease_generation`/`lease_owner`、DROP `uk_deployment_records_idempotency_key`、DROP `idempotency_key`、DROP `attempt`）+ `DELETE FROM schema_migrations WHERE version IN (53,54)` | ✅ 剩 51 个迁移记录 |
| 升级接管 | backend `DB_NAME=unideploy_restore` 重启（当前版本镜像） | ✅ 第一副本日志 `迁移已应用 53 0053_pipeline_run_lease.sql`、`迁移已应用 54 0054_deploy_idempotency.sql`、**`applied=2 skipped=51`**；第二副本 `applied=0 skipped=53` |
| 数据无损 | 重灌后行数 + 回填默认值抽查 | ✅ deployment_records 50,005 / pipeline_runs 20,000 与降级前一致；`idempotency_key` 全 NULL、`lease_owner`/`lease_expires_at` 全 NULL、`lease_generation`/`attempt` 全 0、`cancel_requested` 全 false |
| 功能抽查 | 部署列表 / DAG 运行列表 / 制品列表 | ✅ 三接口 200（0.05s / 0.02s / 0.01s），total 分别 50,005 / 67 / 5,000 |
| 现场恢复 | `DB_NAME=unideploy` 切回主库重启 | ✅ 两副本均 `applied=0 skipped=53` |

### 演练发现

8. **`pg_restore -j2` 不支持 stdin 输入**：并行恢复要求 dump 为文件；首试 `kubectl exec -i …
   pg_restore -j2 < dump` 静默失败（且 stderr 流经 kubectl websocket 断流被吞，险些误判成功）。
   正确姿势：先 `kubectl cp` dump 入 Pod 再从文件恢复。备份 runbook 应固化该顺序。

### 结论

**阶段四通过**：E1「升级路径预演」达成——降级形态被当前版本迁移器完整接管，恰好两个增量
文件重放，数据与默认值回填无损。副本库 `unideploy_restore`（898 MB）暂留作 F-1/F-2 故障
注入备用；制度化路径（第二次发布起恢复真实 dump 用新版本镜像升级）成立。

## 阶段五：2026-11-15 故障注入（F-1~F-4）

### F-1 迁移中途杀 backend ✅

- **方法**：全新库 `unideploy_f1` + 占住迁移 advisory lock（`pg_try_advisory_lock(0x5544424D)`）
  将 backend 钉在「锁轮询等待」中，强杀（`--force --grace-period=0`）该 Pod，随后释放锁。
- **结果**：替换 Pod 接管，日志 `版本表为空：空库全量执行` → `applied=53 skipped=0`；
  `schema_migrations` 53 行 / 53 个 distinct version / max=54，无重复版本；应用正常。

### F-2 迁移中杀 postgres ✅

- **方法**：全新库 `unideploy_f2` + 切 `DB_NAME` + 占锁让 backend 停在迁移等待，`--force` 删 postgres Pod。
- **结果**：backend 数据库连接失败进入重试循环（重试 6 次 + readiness 失败，**无 panic**，错误日志
  逐次可见）；PG Pod 自恢复后，持锁会话随 Pod 消亡、**advisory lock 自动释放无死锁残留**，
  backend 下一轮启动接管迁移 `applied=53 skipped=0`，版本无重复。
- **附带发现（重要，见发现 10）**：PG 重建后 CrashLoopBackOff——TLS Secret 三键被历史 apply 清空。

### F-3 二次启动幂等 ✅

- 正常完成迁移后重启 backend：两副本均 `applied=0 skipped=53`（主库与 F-1/F-2 库各验一轮）。

### F-4 依赖故障可见性 ✅（注入方式偏差，见发现 12）

- **方法**：原方案「改错 ArgoCD token」因凭据操作限制改为等效注入——将演练环境
  `argocd_url` 改为不可达地址（`http://127.0.0.1:1`）后触发部署。
- **结果**：部署记录 `pending → failed`，**1 秒收敛**（duration_seconds=1，不悬挂）；
  `platform_events` 落 `deployment.failed` 事件且 status=sent；恢复 URL 后
  test-connection 双绿（K8s v1.34.0 + ArgoCD 服务可达）。

### 演练发现

9. **53 个迁移文件全量重放仅 ~200ms**：靠时间窗口轮询 `pg_stat_activity` 抓迁移中状态不可行
   （轮询间隔即 ~400ms）。确定性注入方案：占住迁移 advisory lock 钉住迁移进程再杀。
   另注意 **advisory lock 按数据库隔离**——运维会话占锁必须连到目标库，连默认库拦不住迁移。
10. **占位 Secret 覆盖真值导致 PG 重启即挂（演练发现 5 的实锤复发）**：`unideploy-secrets`
    的 `POSTGRES_SSL_CERT/KEY/DB_TLS_CA` 被清成空值（历史 apply 覆盖），运行中的 PG 不重读
    证书文件所以未暴露，节点重启/删除 Pod 后加载空文件报 `no start line` 进入 CrashLoopBackOff。
    **生产 runbook 必须在 apply overlay 前 provisioning TLS 材料，且安装后校验 Secret 非空。**
    本次已重新生成演练 CA+证书（30 天，SAN 覆盖 svc 全名）patch 修复，TLSv1.3 握手复验通过；
    `DB_TLS_CA` 已同步更新（旧 CA 的 verify-full 配置需换新 CA）。原方案 scale argocd-server
    因属存量共享负载被正确拦截，未执行。
11. `/status` 接口在依赖不可达时持续报「获取 ArgoCD 状态失败」：记录已 failed 但实时状态附加
    仍轮询依赖，前端会持续看到错误刷新。建议失败终态后停止实时状态附加（体验优化项，非缺陷）。
12. F-4 注入方式偏差已获准：凭据类注入（改 token）与停存量 ArgoCD 均被约束/拦截，
    改用环境行 `argocd_url` 指向不可达地址，语义等效（ArgoCD 不可达）。

### 结论

**阶段五通过**：迁移器崩溃接管（F-1）、依赖故障重启自愈（F-2）、二次启动幂等（F-3）、
依赖故障快速收敛不悬挂（F-4）全部达成。E1/E2 演练五个阶段全部完成；
F-2 挖出的 Secret TLS 材料缺失是本轮演练最高价值发现（生产必查项）。
