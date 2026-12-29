# UniDeploy 故障排查手册（TROUBLESHOOTING）

> 按症状定位。覆盖：Docker Compose 部署网络、LDAP 登录与软删防复活、出站 Webhook 与反代限流、生产环境 Pod 运维门禁、存量接管深度护栏、数据库备份与恢复、多副本与 K8s Redis PVC 挂载问题。

## Docker Compose 部署网络

### 容器访问内网服务超时（Harbor / LDAP / GitLab 等内网域名）

Docker 网桥网段与公司内网真实网段重叠时，容器发出的包会被本机直连路由截进网桥黑洞，表现为超时而 DNS/放行开关均正常。

```bash
route -n                          # 看 docker0 / br-xxx 占用的网段
dig +short <内网服务域名>          # 看服务真实 IP
ip addr show                      # 全部本地接口网段
```

**判断**：服务真实 IP 落在任一 docker 接口的网段内即冲突。处理（示例迁到 10.201，须避开公司内网全部已用段）：

```bash
cat > /etc/docker/daemon.json <<'EOF'
{
  "bip": "10.200.0.1/24",
  "default-address-pools": [
    {"base": "10.201.0.0/16", "size": 24}
  ]
}
EOF
cd <deploy 目录> && docker compose down    # down 才会删除旧 compose 网络（仅 up -d 不会重新分配网段）
systemctl restart docker && docker compose up -d

# 容器内验证通路（backend 镜像自带 nc）
docker compose exec unideploy-backend nc -zv -w3 <内网服务域名> <端口>
```

注意：`bip` 管 docker0，`default-address-pools` 管新建网络；两者都要避开冲突段。

### 内网 Harbor 凭证验证报「域名解析到内网/回环地址」

SSRF 防线：release 模式下解析到私网/回环的仓库端点默认拒绝（内网自建 Harbor 是预期部署形态，需在 `.env` 加 `REGISTRY_ALLOW_PRIVATE_ENDPOINTS=1` 显式放行；debug 模式默认放行）。链路本地/云元数据地址（如 `169.254.169.254`）任何模式都拒绝。开关仅作用于镜像仓库链路（ListTags/凭证探测）；拉取镜像发生在目标集群节点上，不经本开关。

## LDAP 登录排查

按报错分层：

| 报错 | 层次 | 处置 |
|:--|:--|:--|
| `请先配置 LDAP 服务器地址` | 未保存 | 「测试连接」只读已保存配置（不带表单值）——先「保存」成功再测试 |
| `Unknown scheme '<host>'` | 客户端缺陷 | 镜像需包含 commit `6aff6bee`（dialURL 补 scheme）之后 |
| `连接 LDAP 服务器失败`（超时） | 网络 | 容器内 `nc -zv -w3 <host> 389`；不通按上文网段冲突排查；宿主机 nc 通而容器不通即防火墙按源 IP 拦截，放行 docker 网段 |
| `Bind DN 认证失败 (49)` | 凭据 | Bind 密码不回显，每次保存需重新输入；宿主机 `ldapsearch -x -H ldap://<host>:389 -D '<Bind DN>' -w '<密码>' -b '<Base DN>' '(uid=x)'` 独立验证；49 亦可能是账号锁定/过期（FreeIPA 密码策略） |
| 已删除的 LDAP 账号无法再次登录或定时同步未重建 | 软删防复活（设计行为） | 平台启用了 **LDAP 软删防复活**保护（Unscoped 查重）：管理员软删除后的 LDAP 账号不会因定时同步或用户重试登录自动复活。如确认需要恢复该员工权限，请由管理员核实审计记录后按规范恢复账号记录（或重新分配新用户名），不要期待 LDAP 同步覆盖 |

配置口径：端口 389 + 不勾 TLS = 明文/StartTLS；LDAPS 用 636 + 勾选 TLS；服务器为自签证书时勾选跳过证书校验（SkipVerify）。

## 高频运行时门禁与网络拦截

### 生产环境 Pod 在线终端 / 网络测试返回 403（只读日志已独立放行）

- **症状**：在标记 `is_production=true` 的环境点击 Web 终端（`exec`）或应用级网络探测（`network-test`）及主机 Docker 容器操作，返回 `403`。
- **原因**：v2.0 已实现**生产排障读写权限分离**——应用维度的生产只读 Pod 日志（含 `--previous` 崩溃日志、`initContainers`）与诊断事件已完全解绑全局开关，具备 `pods:logs` 权限即可查看；而高危在线终端（`exec`）与网络探测（`network-test`）默认关闭（需环境开启 `allow_pod_exec=true` 或全局 `POD_PROD_OPERATIONS_ENABLED=true`，且用户具备 `pods:exec` 权限）。
- **处置**：优先在「环境管理」仅为需要临时排障的单个环境开启 `允许 Pod 终端`（`allow_pod_exec`）；若需全局放开，可在 `deploy/unideploy.yaml` 设置 `platform.pod_prod_operations_enabled: true` 后执行 `./deploy/unideployctl.sh upgrade`，排障完毕后及时关闭。

### 存量导入（接管）被深度护栏拦截或 K8s 权限不足

| 报错 / 护栏提示 | 原因 | 处置 |
| :-- | :-- | :-- |
| 负载带 HPA 标识、导入后副本输入框置灰 | v2.0 已将 HPA 从“阻断”升级为 **自动兼容（`hpa_managed=true`）**：`kustomization.yaml` 自动省略 `replicas` 且 ArgoCD 注入 `/spec/replicas` `ignoreDifferences`，防止与 HPA 抢副本 | 正常设计行为，副本扩缩由集群 HPA 管理，无需人工干预 |
| 扫描提示 `HPA 探测失败`、执行阶段被拦截 | 后端查询 `autoscaling/v2` 与 `autoscaling/v1` 均失败，执行阶段触发 **fail-closed** 保护（目标集群 kubeconfig 缺少 `autoscaling` 组 `horizontalpodautoscalers` 的 `list` 权限） | 在目标集群应用最新 `deploy/k8s/target-cluster-rbac.yaml`；用 `kubectl auth can-i list horizontalpodautoscalers.autoscaling -A` 验证通过后重扫 |
| 1-Pod 金丝雀发布或手动立即触发 CronJob 报 `403 Forbidden` | 目标集群 `unideploy-target-operator` 为旧版只读 ClusterRole，缺少 `apps/deployments` 金丝雀写权限或 `batch/jobs` `create` 权限 | 在目标集群重新执行 `kubectl apply -f deploy/k8s/target-cluster-rbac.yaml` 幂等升级 RBAC |
| 借用目标集群做构建池（`build_env_id`）报 `jobs.batch is forbidden` | 构建集群 `unideploy-builds` 的 `RoleBinding` 未包含 `unideploy-system/unideploy-target-operator` 主体 | 在该构建集群重新执行 `kubectl apply -f deploy/k8s/native-builder-rbac.yaml` |
| 部署常驻 `buildkitd` 报 `exceeded quota: unideploy-builds-quota, requested: persistentvolumeclaims=1` | 单次 Job 模式默认限制 `persistentvolumeclaims: "0"`，手工 apply `buildkitd-daemon.yaml` 未放宽配额 | 改用 `./deploy/unideployctl.sh install-buildkitd`（自动 patch `persistentvolumeclaims: "2"` 并适配 `storage_class`） |
| 命中 `明文敏感环境变量`（如 `main/DB_PASSWORD`、`init/JAVA_OPTS`） | 容器或 InitContainer 的 `env.value` 直接明文写了敏感键、带口令的连接 URI（`postgres://user:pass@...`）或 JVM/CLI 内联密码参数（`-D...password=...`） | 先在目标集群将敏感值迁移至 K8s Secret 并改为 `envFrom` / `valueFrom.secretKeyRef` 引用，再重新扫描导入 |

### 纯 HTTP 内网部署登录后立即闪回登录页

- **症状**：账号密码验证返回 200，但浏览器刷新后未携带登录态立即回到登录页。
- **原因**：当请求经反向代理误判或强制开启 `Secure` Cookie 时，纯 HTTP 地址下浏览器拒绝存储会话 Cookie。
- **处置**：生产推荐配置 HTTPS；纯 HTTP 内网环境在 `deploy/unideploy.yaml` 设置 `platform.cookie_secure: "false"`（或 `COOKIE_SECURE=false`）后运行 `./deploy/unideployctl.sh upgrade`。

### 反向代理后多人/全员被登录限流误杀（429）

- **症状**：少数用户输错密码后，同网段其他正常用户甚至全员登录都返回 `429` 触发 15 分钟锁定。
- **原因**：平台部署在 Nginx / Ingress / SLB 之后，但后端未配置 `TRUSTED_PROXIES`（默认空 = 不信任任何 `X-Forwarded-For` / `X-Real-IP` 头），导致所有请求来源 IP 都被识别为反代节点本身，共享同一 IP 限流桶。
- **处置**：在 `.env` 或 K8s Secret 配置真实反代入口 IP/CIDR（例如本机 Nginx 设 `TRUSTED_PROXIES=127.0.0.1`，K8s 设 Ingress Controller Pod CIDR，逗号分隔；切勿配置 `0.0.0.0/0`），重启后端；必要时按本文「限流计数不一致」清理 Redis 中误锁定的 `rl-lock:*` 键。

### 出站 Webhook / 通知渠道 / DAG 通知节点报「出站目标地址不允许」

- **症状**：保存系统设置通知渠道、出站 Webhook 或运行 DAG `notify` 节点时被拒，提示目标地址不允许或被 SSRF 防线拦截。
- **原因**：`netguard` 出站防线在所有模式均默认拦截私网 IP、回环与未授权内网域名（无全局关闭开关）。
- **处置**：确需向内网网关/自建告警中转（如 `alertgw` 或公司内网机器人网关）发请求时，在后端环境变量配置 `OUTBOUND_WEBHOOK_ALLOWLIST`（逗号分隔 CIDR/IP/精确主机名，例如 `10.20.0.0/16,hook.corp.example.com`），按最小范围精准放行并重启后端。注意：配置中含非法 CIDR/主机名会导致后端启动 fail-fast；云元数据段（`169.254.169.254`）任何情况下均不可放行。

## 备份与恢复

### 备份 Job 失败（CronJob `unideploy-db-backup`）

```bash
kubectl -n <ns> get pods -l job-name --sort-by=.status.startTime | tail -5
kubectl -n <ns> logs job/unideploy-db-backup-<id>
```

| 症状（日志关键词） | 原因 | 处置 |
|:--|:--|:--|
| `pg_dump: error: connection failed` | Postgres 不可达/密码错误 | 查 postgres StatefulSet 状态与 `DB_PASSWORD` Secret；`kubectl exec` 进 backup 镜像 `pg_isready` |
| `pg_dump: error: server version mismatch` | pg_dump 15 与 PG 服务器大版本不一致 | CronJob 镜像与 PG 大版本必须一致（当前 15），升级 PG 时同步改镜像 |
| `rclone: ... AccessDenied` / `NoSuchBucket` / `SecondLevelDomainForbidden` | S3 凭证/桶名错误，或阿里云 OSS / 腾讯云 COS 强制 Virtual-Hosted 寻址拒绝了 Path-Style | 核对 `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` / `S3_BUCKET` / `S3_ENDPOINT`；对接 OSS/COS 时在 `unideploy.yaml` 设 `s3.bucket_lookup: "dns"`（备份脚本会自动设置 `RCLONE_CONFIG_BACKUP_FORCE_PATH_STYLE=false`） |
| `rclone: ... dial tcp ... i/o timeout` | endpoint 不可达/网络策略拦截 | 从 backup Pod 所在网络探测 endpoint 连通性；检查 NetworkPolicy/出网代理 |
| 请求打到 `<bucket>.s3.amazonaws.com` / `fetching region failed` | S3 客户端没拿到自定义 endpoint，回落 AWS 官方端点（E3 演练用 s5cmd 实测：它只认 `S3_ENDPOINT_URL`，不认平台的 `S3_ENDPOINT`；配了真 AWS 凭据会把内网备份传出去） | 现清单改用 rclone 并在脚本内显式导出 `RCLONE_CONFIG_BACKUP_ENDPOINT`（endpoint 非空时同时设 `PROVIDER=Other` + `FORCE_PATH_STYLE=true`）。核对：`kubectl get cronjob unideploy-db-backup -o yaml \| grep RCLONE_CONFIG_BACKUP_ENDPOINT` 应有命中；自建客户端务必显式传 endpoint，别信默认推断 |
| `Init:0/1` 长期 `Pulling`，Job 既不 Complete 也不 Failed | 客户端镜像拉不到：s5cmd 只发布在 ghcr（受限网络不通）；MinIO 官方已归档开源 Server/mc 并停止分发（`dl.min.io` 返回 410 Gone，Docker Hub/quay 的 minio 仓库不可匿名拉取，2026-11-15 实测） | 现清单用 `rclone/rclone:1.76.0`（公开维护、静态单二进制）。受限网络须预加载或收入私有仓库；两份清单已加 `activeDeadlineSeconds`（备份 1800s / 恢复 3600s），到点强制 Failed 让 `KubeJobFailed` 能触发 |
| PVC 写满（`No space left on device`） | 备份体积增长超 5Gi | 扩 PVC：`kubectl -n <ns> patch pvc unideploy-db-backup -p '{"spec":{"resources":{"requests":{"storage":"10Gi"}}}}'`（需 StorageClass 支持 online expand）；或确认对象存储上传已启用 |

注意：**上传失败时本地 dump 不清理**（防丢备份），PVC 占用会上升直到人工补传/清理。

### 恢复 Job（`unideploy-db-restore`）失败

```bash
kubectl -n <ns> logs job/unideploy-db-restore
```

| 症状 | 原因 | 处置 |
|:--|:--|:--|
| 立即 Failed，日志含「BACKUP_FILE 未指定」 | apply 时没替换占位值 | 按 manifest 头注释 sed 替换后重新 apply |
| `备份文件不存在` | PVC 中无该文件名 | `kubectl run` 临时 Pod 挂 PVC `ls /backups` 确认文件名；或改用 `s3://` 路径 |
| `pg_restore 失败` | 版本不匹配 / 备份损坏 / 扩展缺失 | 确认恢复镜像与备份时 PG 大版本一致；`pg_restore --list <file>` 可读性检查；换更早一份备份重试 |
| 恢复成功但业务异常 | 备份点之后的写入丢失（预期行为） | 恢复是回滚到备份时刻，之后的部署记录/审批需重放；回滚保险在 PVC `/backups/pre_restore_<ts>.dump`，再走同一 Job 即可还原 |

Job 不可变：**重跑前必须 `kubectl delete job unideploy-db-restore`**。

### 备份文件清单确认

```bash
# PVC 内备份（挂载只读查看）
kubectl -n <ns> run ls-backup --rm -it --restart=Never \
  --overrides='{"spec":{"containers":[{"name":"ls","image":"postgres:15","command":["ls","-1t","/backups"],"volumeMounts":[{"name":"b","mountPath":"/backups"}]}],"volumes":[{"name":"b","persistentVolumeClaim":{"claimName":"unideploy-db-backup"}}]}}'
# 对象存储内备份（rclone 远端配置走环境变量，凭证不进 argv；与两份清单同一套配置）
export RCLONE_CONFIG=/dev/null RCLONE_CONFIG_BACKUP_TYPE=s3
export RCLONE_CONFIG_BACKUP_ENDPOINT="$S3_ENDPOINT" RCLONE_CONFIG_BACKUP_PROVIDER=Other
export RCLONE_CONFIG_BACKUP_FORCE_PATH_STYLE=true RCLONE_CONFIG_BACKUP_NO_CHECK_BUCKET=true
export RCLONE_CONFIG_BACKUP_ACCESS_KEY_ID="$AWS_ACCESS_KEY_ID"
export RCLONE_CONFIG_BACKUP_SECRET_ACCESS_KEY="$AWS_SECRET_ACCESS_KEY"
rclone ls "backup:<bucket>/unideploy/"
```

### 恢复演练（每月）

```bash
# 测试环境对最近一份备份走完整流程（恢复 Job 自带安全备份 + 验证），
# 记录：备份文件名、耗时、表数量、users/roles 行数、执行人
```

完整策略见 `docs/DEPLOYMENT.md`「备份与恢复」。

---

## 多副本问题

> 验证流程见 `docs/MULTI_REPLICA_VERIFICATION.md`；以下为验证失败时的逐项排查。

### Lease 选主失败（后台任务不运行 / 双 leader）

症状：`kubectl -n <ns> get lease unideploy-backend-leader` 不存在或长期不变；backend 日志反复出现 lease 操作报错。

```bash
kubectl -n $NS logs deploy/unideploy-backend | grep -iE "lease|leader|forbidden|cannot get" | tail -10
```

| 日志特征 | 原因 | 处置 |
|:--|:--|:--|
| `forbidden ... coordination.k8s.io` / `cannot get resource "leases"` | Pod 用默认 ServiceAccount，未授权 Lease 操作 | 确认已部署 `deploy/k8s/rbac.yaml` 且 backend 挂了 `serviceAccountName: unideploy-backend`（kustomization 已含，手工 apply 时勿漏）；`kubectl auth can-i get leases -n <ns> --as=system:serviceaccount:<ns>:unideploy-backend` 应为 yes |
| `POD_NAMESPACE` 为空导致的选主静默未启用（日志无 leader 相关内容） | Deployment 未注入 `POD_NAMESPACE` | 确认 `backend-deployment.yaml` 的 `POD_NAMESPACE` fieldRef 存在；Compose 形态属预期（单实例无选主） |
| leader 存在但后台任务日志缺失 | 任务装配异常 | leader Pod 日志搜 `safego` / `审批超时扫描` / `deployment.staleActiveCleaner`；对照验证手册验证 1 |

回滚：无需回滚。修复 RBAC 后 leader 会在 15~30s 内完成选举，后台任务随新任期启动。

### Redis 锁失效 / 泄漏（GitOps 并发写冲突或部署卡超时）

锁语义：key `gitops:lock:<规范化仓库地址>#<分支>`（未指定分支时为 `gitops:lock:<规范化仓库地址>`），TTL 30s（须大于单次 Git 提交耗时），等待上限 10s（超时报 `ErrLockTimeout`）。按分支细化锁粒度后，使用独立配置分支的各环境并发发布互不阻塞；持锁进程崩溃时锁在 TTL 到期后自动释放。

```bash
# 查看当前锁与剩余 TTL
redis-cli -a "$REDIS_PASS" --scan --pattern 'gitops:lock:*' | while read k; do
  echo "$k ttl=$(redis-cli -a "$REDIS_PASS" ttl "$k")"
done
```

| 症状 | 原因 | 处置 |
|:--|:--|:--|
| 并发部署报 Git 冲突 | 两副本未共享同一 Redis，或 Redis 未接入（内存锁仅单副本安全） | 确认两副本 `REDIS_ADDR` 一致且启动日志无降级 Warn；对照验证手册验证 2 |
| 部署偶发锁等待超时 | 单次 Git 操作耗时超过 TTL，锁被提前过期后二次获取，或单锁被并发等待挤占 | 调大 `GITOPS_LOCK_TIMEOUT`（默认 30s，须覆盖最慢一次提交；锁内预算 = TTL - margin） |
| 怀疑锁泄漏（锁键长期存在） | TTL 内操作未结束（卡死的网络 IO） | 键在 TTL 到期后自动消失；紧急处置可 `DEL` 该键（正在写 Git 的操作会被后续校验兜底，不会损坏仓库） |

回滚：`redis-cli DEL <key>`；锁丢失的写操作由 Git 仓库实际状态兜底，重试部署即可。

### WS 票据跨副本失败（握手 401）

票据语义：`ws-ticket:<ticket>`，SETNX 写入 60s TTL，GETDEL 消费（一次性）。

| 症状 | 原因 | 处置 |
|:--|:--|:--|
| A 副本签发的票据在 B 副本 401 | 副本连了不同 Redis（各退化为本地内存票据） | `redis-cli EXISTS ws-ticket:<ticket>` 应为 1；为 0 即两副本 Redis 不一致，核对 `REDIS_ADDR`/`REDIS_PASSWORD` |
| 偶发 401，重试即成功 | 票据超过 60s TTL 或已被消费过一次（GETDEL 一次性语义） | 预期行为：前端过期自动重新换票；排查签发到消费之间超过 60s 的链路延迟 |
| Redis 不可用期间全部握手 401 | fail-closed（设计行为，防票据伪造） | 恢复 Redis 后自愈；多副本形态 Redis 挂掉时 backend 会拒绝启动（见下） |

### 限流计数不一致（B 副本未延续 A 副本的锁定）

限流语义：`rl:<用户名>:<IP>` 计数 + `rl-lock:<用户名>:<IP>` 锁定键，5 次失败 / 15 分钟，跨副本共享。

| 症状 | 原因 | 处置 |
|:--|:--|:--|
| A 副本锁了、B 副本还能登 | 两副本走了不同 Redis / 任一副本降级内存限流（各副本独立计数） | 日志搜「Redis 连接失败...进程内存实现」定位降级副本；核对 `REDIS_ADDR` 一致性 |
| 锁定不解除 | 锁定键 TTL 未到（15 分钟） | 紧急解锁：`DEL "rl-lock:<用户名>:<IP>"`（键名用 `--scan --pattern 'rl:*'` 确认）；正常到期自动解除 |
| Redis 故障期间锁定失效 | 降级为各副本内存实现（设计行为：不可用即放行等于关掉爆破防护，故降级而非放行） | 恢复 Redis 后计数回到 Redis；故障窗口的爆破成本仍受单副本内存限流约束 |

### Redis 故障引发的启动问题

| 症状 | 原因 | 处置 |
|:--|:--|:--|
| 多副本 backend CrashLoopBackOff，日志「多副本部署下 Redis 连接失败，拒绝启动」 | 设计行为：共享语义不可静默丢失 | 先恢复 Redis（`rollout restart deploy/unideploy-redis` 或检查其 PVC/资源），backend 自动恢复；不要通过清空 REDIS_ADDR 绕过 |
| 指标 `unideploy_redis_up == 0` | backend 连不上 Redis（认证/网络/宕机），或配置了但启动降级 | `redis-cli -a "$REDIS_PASS" ping` 探活；认证错误查两侧密码同源（`unideploy-secrets` 的 `REDIS_PASSWORD`）；告警规则 `RedisDown` 见 `deploy/prometheus/alerts.yml` |
| K8s 更新 `unideploy-redis` 新 Pod 长期 `ContainerCreating`，事件报 `Multi-Attach error for volume` | `deploy/components/redis/redis.yaml` 默认为内置 Redis 挂载 RWO PVC（`unideploy-redis-data`）；若自定义清单遗漏 `strategy.type: Recreate`，默认 RollingUpdate 会先在新节点起新 Pod 争抢同一 RWO 卷导致卡死 | 确认 Deployment 保持 `deploy/components/redis/redis.yaml` 中的 `strategy: { type: Recreate }`（先终止旧 Pod 释放卷再起新 Pod）；已卡死时可手动删除卡住的旧/新 ReplicaSet Pod 恢复 |
