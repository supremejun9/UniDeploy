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
