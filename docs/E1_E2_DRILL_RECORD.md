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
