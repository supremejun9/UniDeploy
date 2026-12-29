# 多副本部署验证操作手册

> 目标：按步骤验证 UniDeploy 多副本形态下各共享机制的正确性。每个验证项含可复制命令、
> 明确断言（预期输出）、失败判定与回滚方法。不假设操作者熟悉 K8s/Redis，命令均可直接粘贴。
>
> 适用形态：K8s 部署（`POD_NAMESPACE` 非空，Lease 选主启用）、backend `replicas>=2`、
> Redis 已按 `deploy/components/redis/redis.yaml`（内置 1Gi PVC + `Recreate`，或外置企业 Redis）部署并启用密码。Compose/单实例形态仅适用验证 6 的单实例分支。
>
> 本手册只覆盖 **k8s 选主租约**（15 s/10 s/2 s）。DAG 运行另有**独立的一套租约**
> （心跳 10 s / TTL 30 s / `lease_generation` fencing），其跨副本取消、接管与并发重试
> 见 `docs/archive/E5_DRILL_RECORD.md` E5-3 节，两套参数与判据不可互相套用。

## 0. 前置条件与环境变量

```bash
# 全文统一替换：<ns> = 平台 namespace（dev/prod overlay 为 unideploy-dev / unideploy-prod）
export NS=unideploy

# 确认 2+ 副本全部 Running
kubectl -n $NS get pods -l app.kubernetes.io/name=unideploy-backend
# 预期输出（示例）：
#   NAME                                  READY   STATUS    RESTARTS   AGE
#   unideploy-backend-7d9f8b6c5-abcde     1/1     Running   0          1h
#   unideploy-backend-7d9f8b6c5-fghij     1/1     Running   0          1h

# 确认 Redis 已启用且带密码（backend 启动日志无「REDIS_ADDR 未配置」告警）
kubectl -n $NS get deploy unideploy-redis
kubectl -n $NS logs deploy/unideploy-backend | grep -c "REDIS_ADDR 未配置"
# 断言：输出 0（0 条未配置告警 = Redis 已接入）

# 取 Redis 密码到变量（后文 redis-cli 使用）
export REDIS_PASS=$(kubectl -n $NS get secret unideploy-secrets -o jsonpath='{.data.REDIS_PASSWORD}' | base64 -d)

# 准备两个测试账号 + 两个已配置 GitOps 的测试应用（管理员界面创建，用于验证 2）
```

---

## 验证 1：Lease 选主（后台任务只在 leader 运行）

```bash
# 1.1 查看当前 leader
kubectl -n $NS get lease unideploy-backend-leader -o jsonpath='{.spec.holderIdentity}{"\n"}'
```

**断言 1**：输出唯一且非空，如 `unideploy-backend-7d9f8b6c5-abcde`（identity = `os.Hostname()`，
即 Pod 名，**不带端口后缀**）。该 Pod 即 leader。

```bash
# 1.2 证明后台任务只在 leader 运行：leader 日志含启动恢复与扫描器，非 leader 不含
kubectl -n $NS logs <leader-pod> | grep -c "在途部署恢复完成"
# 断言：>= 1（leader 启动时执行 RecoverActiveDeployments）

kubectl -n $NS logs <非leader-pod> | grep -c "在途部署恢复完成"
# 断言：0（非 leader 从不执行后台任务装配）
```

```bash
# 1.3 优雅删除 leader，观察接管（ReleaseOnCancel=true → 主动退出立即释放租约，
#     接管只等一个 RetryPeriod；E5-2 实测 6.27~8.24s，不是 15~30s）
kubectl -n $NS delete pod <leader-pod> --wait=false
sleep 15
kubectl -n $NS get lease unideploy-backend-leader -o jsonpath='{.spec.holderIdentity}{"\n"}'
```

**断言 2**：holderIdentity 变为**另一个** Pod 名，且期间 GET `/healthz`（经 Service `http://unideploy-backend:8080/healthz`）始终 200。
E5-2 四轮优雅删除实测：请求零失败、p95 4.1~4.8 ms、端点摘流 +0.41 s、进程退出 +11 s。

**崩溃场景不要用断言 2 判定（E5-2 发现 31）**：进程被 SIGKILL 后 kubelet 约 1 s 重启容器，
新进程以**同一 Pod 名**重获租约，`holderIdentity` / `acquireTime` / `leaseTransitions` **全不变**，
另一副本不会接管。此时正确的判据是：

```bash
# 崩溃后应看到 restartCount +1、lastState.exitCode=137，且 renewTime 持续刷新（无 >3s 空档）
kubectl -n $NS get pod <leader-pod> -o jsonpath='{.status.containerStatuses[0].restartCount}{" "}{.status.containerStatuses[0].lastState.terminated.exitCode}{"\n"}'
kubectl -n $NS get lease unideploy-backend-leader -o jsonpath='{.spec.renewTime}{"\n"}'
```

因此**基于 `leaseTransitions` 的「leader 切换次数」告警会漏掉全部崩溃重启**，须另配
「租约 renewTime 陈旧 > 15 s」与「无 leader」告警。

**历史缺陷回归确认（E5-2 发现 30，已于 `091c9610` 修复）**：早期版本失主副本（如宿主机卡顿冻结 > 15 s）不会重新参选；现 `leader.Run` 已内置退避重参选循环，失主副本恢复后会在下一轮租约到期时自动重新参选并接管（实测 17.2 s 接管），无需人工删 Pod：

```bash
# 验证失主副本在现任 leader 故障后可再次输出 successfully acquired lease
kubectl -n $NS logs <原失主-pod> | grep -E "failed to renew lease|successfully acquired"
```

**失败判定与排查**：holderIdentity 超过 60s 不变 / 出现两个 Pod 同时输出恢复日志 →
见 `TROUBLESHOOTING.md`「Lease 选主失败」。

**回滚**：无需回滚；选举自愈。若误删两个 Pod，Service 由 PDB（minAvailable=1）保障滚动重建。

---

## 验证 2：Redis 分布式锁（GitOps 写互斥）

GitOps 锁 key 为 `gitops:lock:<规范化仓库地址>#<分支>`（未指定分支时为 `gitops:lock:<规范化仓库地址>`，TTL 30s，等待上限 10s）。

```bash
# 2.1 并发部署两个应用（同一 Git 仓库最严格；不同仓库各自持锁也应互不干扰）
#     在两个终端同时执行（<app1-id>/<app2-id> 为测试应用 ID，<env-id> 为目标环境 ID）：
curl -s -X POST http://<平台地址>/api/v1/deployments \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"application_id":"<app1-id>","environment_id":"<env-id>","image_tag":"v1.0.0"}'
curl -s -X POST http://<平台地址>/api/v1/deployments \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"application_id":"<app2-id>","environment_id":"<env-id>","image_tag":"v1.0.0"}'
```

**断言 1**：两个请求均返回 `code: 0`（201 创建成功），无 40901 / Git conflict 字样；ArgoCD 中两个应用最终同步成功。

```bash
# 2.2 主动占锁验证互斥语义（比并发更可控）：手动写入一把 25 秒的锁
export LOCK_KEY=$(redis-cli -h <redis-host> -a "$REDIS_PASS" --scan --pattern 'gitops:lock:*' | head -1)
# 若 2.1 后 key 已清理，用应用仓库规范化地址（无末尾 .git / 斜杠）+ 分支手工构造：
# export LOCK_KEY="gitops:lock:https://git.example.com/team/<repo>#main"
redis-cli -h <redis-host> -a "$REDIS_PASS" SET "$LOCK_KEY" manual-test EX 25

# 立即触发该仓库应用的部署，应在约 10 秒后失败（等待锁超时）
curl -s -X POST http://<平台地址>/api/v1/deployments \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"application_id":"<app1-id>","environment_id":"<env-id>","image_tag":"v1.0.1"}'
```

**断言 2**：响应含锁等待超时语义（`ErrLockTimeout` 文案，HTTP 409/500 系列），而非静默并发写入。

```bash
# 2.3 清理手动锁后重试，应成功
redis-cli -h <redis-host> -a "$REDIS_PASS" DEL "$LOCK_KEY"
# 重新触发部署 → code: 0

# 2.4 操作全部完成后锁应自动释放（TTL 到期或操作结束删除）
sleep 35
redis-cli -h <redis-host> -a "$REDIS_PASS" --scan --pattern 'gitops:lock:*'
# 断言：输出为空
```

**失败判定与排查**：并发写入报 Git 冲突 / 手动占锁未触发超时 →
见 `TROUBLESHOOTING.md`「Redis 锁失效/泄漏」。

**回滚**：`redis-cli DEL "$LOCK_KEY"`；误写入的锁 30s 内自动过期，无持久影响。

---

## 验证 3：WS 票据跨副本共享

票据存 Redis（`ws-ticket:<ticket>`，60s TTL，GETDEL 一次性），签发与消费可落在不同副本。
将两个副本分别转发到本地不同端口，验证「A 签发 → B 消费」：

```bash
# 3.1 双端口转发（各开一个终端，保持运行）
kubectl -n $NS port-forward pod/<pod-a> 8081:8080
kubectl -n $NS port-forward pod/<pod-b> 8082:8080

# 3.2 经副本 A 登录并签发票据
curl -s -c /tmp/cookie-a -X POST http://127.0.0.1:8081/api/v1/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"<密码>"}'
TICKET=$(curl -s -b /tmp/cookie-a http://127.0.0.1:8081/api/v1/ws-ticket | python3 -c "import sys,json;print(json.load(sys.stdin)['data']['ticket'])")
echo "ticket=$TICKET"

# 3.3 断言 1：票据已在 Redis（共享存储的直接证据）
redis-cli -h <redis-host> -a "$REDIS_PASS" EXISTS "ws-ticket:$TICKET"
# 预期输出：1

# 3.4 经副本 B 消费同一票据（SSE 端点与 WS 共用票据鉴权，HTTP 可直接验证）
curl -s --max-time 5 -N "http://127.0.0.1:8082/api/v1/events/stream?ticket=$TICKET" | head -3
```

**断言 2**：curl 输出 SSE 流数据（`data:` 或注释行），HTTP 200——副本 B 消费了副本 A 签发的票据。

```bash
# 3.5 断言 3：票据一次性（GETDEL 已删除；重复使用应 401）
redis-cli -h <redis-host> -a "$REDIS_PASS" EXISTS "ws-ticket:$TICKET"
# 预期输出：0
```

**失败判定与排查**：3.3 输出 0（票据不在 Redis）→ 两个副本连的不是同一个 Redis 或 Redis 认证失败，
见 `TROUBLESHOOTING.md`「WS 票据跨副本失败」。

**回滚**：无需回滚；票据 60s 自动过期。

---

## 验证 4：登录限流跨副本共享

限流键 `rl:<用户名>:<客户端IP>`（5 次失败 / 15 分钟窗口，锁定 15 分钟），Redis 计数跨副本共享。

```bash
# 4.1 经副本 A 连续输错密码 5 次
for i in 1 2 3 4 5; do
  curl -s -o /dev/null -w "第${i}次: %{http_code}\n" -X POST http://127.0.0.1:8081/api/v1/login \
    -H "Content-Type: application/json" -d '{"username":"admin","password":"wrong-pass"}'
done
# 预期输出：前 5 次均 401（或 4xx 未锁定码）

# 4.2 断言 1：Redis 中计数与锁定键已生成
redis-cli -h <redis-host> -a "$REDIS_PASS" --scan --pattern 'rl:*'
# 预期输出（示例）：
#   rl-lock:admin:127.0.0.1
#   rl:admin:127.0.0.1

# 4.3 经副本 B 再试一次（换端口即换副本）
curl -s -w "\nHTTP:%{http_code}\n" -X POST http://127.0.0.1:8082/api/v1/login \
  -H "Content-Type: application/json" -d '{"username":"admin","password":"<正确密码>"}'
```

**断言 2**：即使密码正确也返回 **429**（响应含剩余锁定时长文案）——B 副本读到了 A 副本累计的计数。

```bash
# 4.4 清理锁定（验证后恢复账号可用）
redis-cli -h <redis-host> -a "$REDIS_PASS" DEL "rl-lock:admin:127.0.0.1" "rl:admin:127.0.0.1"
```

**失败判定与排查**：4.2 为空（无键）/ 4.3 返回 200 → 副本未共享 Redis，
见 `TROUBLESHOOTING.md`「限流计数不一致」。

**回滚**：4.4 的 DEL；未清理也会在 15 分钟后自动过期。

---

## 验证 5：高可用（杀副本不中断）

```bash
# 5.1 起一个持续探活循环（保持运行，观察整个杀 Pod 过程；集群内或经 port-forward 访问后端 /healthz）
while true; do
  date +%H:%M:%S; curl -s -o /dev/null -w "healthz=%{http_code} 耗时=%{time_total}s\n" \
    http://<后端Service或本地转发地址>/healthz; sleep 1
done

# 5.2 另一终端杀掉非 leader 副本（leader 保留，避免后台任务切换叠加变量）
kubectl -n $NS delete pod <非leader-pod> --wait=false
```

**断言 1**：探活循环中仅出现**个位数次**失败或全部 200（滚动重建期间 PDB minAvailable=1 保底），
30 秒内副本数恢复 2：

```bash
kubectl -n $NS get pods -l app.kubernetes.io/name=unideploy-backend
# 断言：2 个 Running
```

**断言 2**：Prometheus 无该实例长期 target down（`up{job="unideploy-backend"}` 短暂 0 后恢复 1）；
告警侧因 `for: 1m`/`for: 5m` 窗口不会误发。

**失败判定与排查**：探活持续失败超过 30s / PDB 拦截删除 → 检查 readiness 探针阈值与 PDB 配置
（`deploy/k8s/backend-pdb.yaml`）。

**回滚**：无需回滚，Deployment 自动补齐副本。

---

## 验证 6：Redis 故障降级（形态相关，分支执行）

```bash
# 6.1 多副本形态（K8s，POD_NAMESPACE 非空）：
kubectl -n $NS delete pod -l app.kubernetes.io/name=unideploy-redis --wait=false
sleep 20
kubectl -n $NS get pods -l app.kubernetes.io/name=unideploy-backend
```

**断言 1（多副本）**：backend Pod 进入 `CrashLoopBackOff`（RESTARTS 递增）——
多副本下 Redis 不可用必须拒绝启动（分布式锁/票据/限流的共享语义不可静默丢失）；
Prometheus `up{job="unideploy-backend"}` = 0，target down 告警触发。

```bash
# 恢复 Redis，backend 自动恢复
kubectl -n $NS rollout restart deploy/unideploy-redis
sleep 30
kubectl -n $NS get pods -l app.kubernetes.io/name=unideploy-backend
# 断言：全部 Running，RESTARTS 稳定不再增长
```

**断言 2（单实例形态，Compose/本地，POD_NAMESPACE 为空）**：

```bash
docker stop unideploy-redis
# 平台存活，日志出现 Warn 降级（WS 票据 fail-closed / 限流降级内存），
# Prometheus：unideploy_redis_up == 0 → RedisDown 告警（for 1m）触发
curl -s http://127.0.0.1:8080/healthz | grep status   # 断言：{"status":"ok"}，服务存活不崩溃（/readyz 按会话策略摘流）
docker start unideploy-redis
# 恢复后 unideploy_redis_up 回 1，日志出现 "redis recovered"
```

**失败判定与排查**：多副本杀 Redis 后 backend 仍 Running（未 Fatal）→
检查启动日志是否有「REDIS_ADDR 未配置」——副本没拿到 Redis 配置，跨副本共享实际未生效；
见 `TROUBLESHOOTING.md`。

**回滚**：6.1 的 rollout restart；恢复顺序为先 Redis 后 backend（backend 启动 Ping 依赖）。

---

## 验收标准汇总

| # | 验证项 | 通过判定（必须全部满足） |
|:--|:--|:--|
| 1 | Lease 选主 | holderIdentity 唯一；非 leader 无恢复/扫描日志；杀 leader 后 30s 内切换 |
| 2 | 分布式锁 | 并发部署无 Git 冲突；手动占锁触发超时；完成后锁键为空 |
| 3 | WS 票据 | A 签发的票据 Redis EXISTS=1；B 副本消费成功；消费后 EXISTS=0 |
| 4 | 登录限流 | A 错 5 次后 B 正确密码也 429；`rl-lock:` 键存在 |
| 5 | 高可用 | 杀 1 副本探活中断 ≤30s；副本数自动恢复 2 |
| 6 | Redis 故障 | 多副本 CrashLoopBackOff + target down 告警；单实例 Warn 降级 + `unideploy_redis_up=0` 告警 |

任一项失败：按该项「失败判定与排查」处理，修复后**整项重验**（不是只重跑失败步骤）。

## 定期演练建议

- **每季度一次**全量走完验证 1~6（约 1 小时）；生产大版本升级（PG/Redis/backend 镜像）后加跑一次
- 与恢复演练（`docs/DEPLOYMENT.md`「备份与恢复」，每月）错开：恢复演练每月、多副本每季度
- 演练结果记录模板：

| 日期 | 执行人 | backend 镜像 | Redis 版本 | 验证 1 | 验证 2 | 验证 3 | 验证 4 | 验证 5 | 验证 6 | 发现的问题 | 备注 |
|:--|:--|:--|:--|:--|:--|:--|:--|:--|:--|:--|:--|
| 2026-Q1 | | | | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | 无 | |
