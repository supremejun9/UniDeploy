# UniDeploy E5 演练记录（压测、滚动升级与故障恢复）

日期：2026-11-15 起。环境：kind `unideploy`（kindest/node v1.34.0、containerd v2.1.3）/ ns `unideploy-drill`，
backend 两副本（limits 1 CPU / 512Mi，requests 250m / 256Mi），主库 `unideploy`（1034 MB、53 迁移）。
对应门槛：`docs/PRODUCTION_READINESS_PLAN.md` 第 9 节 E5，以及批次 A 第 1/3/6/7 项的真实环境验收。
状态：**E5-1 通过、E5-2 判据达成（附必修缺陷 30）、E5-3 判据达成（附必修缺陷 38）、E5-4 判据达成（附必修缺陷 41/42）、E5-5 判据达成（附发现 43/44）、E5-6 完成**，
本文件不是 E5 已完成声明。

## 测量方法（可复用）

- 打流与探针**在 kind 节点内运行**，直连 backend ClusterIP `10.96.188.136:8080` 与各 Pod IP，
  不经 `kubectl port-forward`——隧道绑定单个 Pod，Pod 终止即断，会把隧道故障误记成平台故障
  （E2-5 期间已踩到两次）。
- 节点自带 python3 3.11.2 与 curl；**节点 `/tmp` 是 tmpfs 且 noexec**，`docker cp` 进不去（发现 29），
  文件一律用 `docker exec -i sh -c 'cat > …'` 传，脚本由解释器执行（不能放编译二进制）。
- 凭据：admin 口令从 Secret 读出后经 stdin 交给节点内登录脚本，token 落节点 `/tmp/e5/.tok`（600），
  不进 argv、不回显。
- 逐 Pod `/readyz` + `/healthz` 100 ms 粒度、1 s 超时，记录请求**发起**时刻——否则超时会把状态跳变
  时刻推后一个超时周期（轮 1 用 5 s 超时就因此漏判摘流窗口）。
- 集群**无 metrics-server**（`kubectl top` 不可用），资源占用改读容器 cgroup v2 文件。
- 故障注入在**节点侧**做：`crictl inspect <cid>` 取 `info.pid` 后 `docker exec <node> kill -<SIG> <pid>`
  （命名空间内对 PID 1 发信号会被内核忽略）；socket 追踪解析 `/proc/<pid>/net/tcp{,6}`；
  `kubectl logs -f` 不跟随容器重启，崩溃轮需事后补取日志。详见发现 37。
- DAG 租约类验证（E5-3）以**宿主侧 1 s 直读 DB** 为主证据：`lease_owner`/`lease_generation`/
  `lease_expires_at`/`cancel_requested` + 节点状态与 attempt + 审批单张数。
  因为调度器多数落库路径丢弃 store 错误（`_ =`），**fencing 拒绝在日志里基本不可见**，
  只能靠「DB 未被覆盖」+ 旧主 `Run` 返回错误这一条日志判定；事件侧矛盾另查 `platform_events`。

## E5-1 滚动更新排空与优雅退出预算 ✅（第 1 项门槛达成）

配置实测：Pod 级 `terminationGracePeriodSeconds=40`、`preStop.exec.command=["sleep","6"]`、
readiness `/readyz`（period 5 s / failureThreshold 3）、liveness `/healthz`、
strategy maxSurge 25% / maxUnavailable 25%（2 副本 → surge 1、不可用 0）。
关闭预算（`backend/cmd/server/main.go:605-619`）：SIGTERM → 置排空标志 → `srv.Shutdown` 最多 10 s
→ 后台任务 drain 最多 5 s → 退出。

两轮独立 `rollout restart`，各带持续请求流 + SSE 长连接 + 逐 Pod 探针：

| 指标 | 轮 1（10 rps） | 轮 2（5 rps + 100 ms 探针） |
|---|---|---|
| 请求总数 / 非 200 | 1087 / **0** | 415 / **0** |
| 延迟 p50 / p95 / max | 2.8 / 5.9 / 412.8 ms | 两轮合计 1502：2.8 / 5.8 / 412.8 ms（p99 9.4 ms） |
| 请求间隔 >1 s 空档 | 无 | 无 |
| 滚动完成耗时 | 35.4 s | 35.2 s |
| 无长连接副本：标记删除→消失 | 8.3 s | 7.4 s |
| 持 SSE 副本：标记删除→消失 | 22.8 s | 22.3 s |
| SSE 断开 → 重连成功 | eof 后 0.30 s（握手 1.6 ms） | eof 后 0.30 s |
| `服务关闭异常`（Shutdown 10 s 超时） | 1 次（持 SSE 副本） | 1 次（持 SSE 副本） |

判据对照：

| 第 1 项验收 | 证据 | 结果 |
|---|---|---|
| 所有 overlay 渲染后严格 schema 校验 | 批次 A 已把 kubeconform `-strict` 入 CI（dev/prod/base 各 19/19） | ✅ |
| 请求排空 | 1502 个请求零失败、零空档，滚动期间 p95 5.8 ms 与基线一致 | ✅ |
| 进程退出符合预算 | 最慢副本 22.3～22.8 s（preStop 6 + Shutdown 10 + drain 5 ≈ 21 s + 开销），**< 40 s grace**，无 SIGKILL 强杀 | ✅ |
| 长连接断开 | SSE 在旧副本进程退出时 eof，客户端 0.3 s 内重连 200；断开窗口约 15 s（发现 27） | ✅ |

演练发现：

27. **持长连接的副本必然打满 10 s Shutdown 超时**（E5-1 两轮均复现）：SSE/WS handler 不响应关闭信号，
    `srv.Shutdown` 等满 10 s 后输出 **Error 级「服务关闭异常」**，再 drain 5 s，进程在 SIGTERM 后
    约 15 s 才退出；无长连接的副本 1 ms 内退出（日志「正在关闭服务」与「服务已停止」同一毫秒）。
    仍在 40 s grace 内、请求零失败，**不阻塞上线**；但每次滚动更新固定多耗约 15 s，且 Error 日志
    会被误判为故障。建议 handler 监听 rootCtx / 关闭广播主动收尾，可把滚动耗时从 35 s 压到约 15 s
    并消除日志噪声。
    **修正（E5-2 发现 36）**：「无长连接就一定不停顿」不成立——E5-2 a 轮全程无 SSE 仍吃满 10 s，
    另四轮无 SSE 未停顿。停顿是间歇性的，长连接只是充分条件之一，根因待确认。
28. **`/readyz` 的 503 摘流窗口实测不可观测**：`DrainAwarePing`（`router.go:100`）机制在代码里成立，
    但排空标志置位与 `srv.Shutdown` 关闭监听之间没有间隔——840 次 100 ms 粒度采样只拿到 200 与
    连接拒绝，**从未拿到 503**。k8s 形态下摘流实际由 `preStop` 6 s + 探针周期 5 s + 端点收敛保证
    （1502 请求零失败证明有效）；注释「立即 503 让 LB/Service 摘流」只在直连 LB 形态有意义，
    且要真正生效需在置位与 Shutdown 之间显式等待。属注释与实现语义偏差，非功能缺陷。
29. **kind 节点 `/tmp` 是 tmpfs 且 noexec**：`docker cp` 报 `Could not find the file /tmp/e5 in container`
    （daemon 走宿主 rootfs，看不到容器内 tmpfs 挂载），必须用 `docker exec -i sh -c 'cat > …'` 传文件；
    noexec 意味着编译好的压测二进制不能放 `/tmp` 执行。此前 hosts 备份 `docker cp` 静默失败是同一根因。

结论：**第 1 项验收达成**（Pod 级宽限期 + preStop 生效、排空零失败、退出在预算内）。
发现 27/28 登记为可选优化，不改判据结论。

## E5-2 杀进程与 leader 切换接管 ✅（判据达成，附一项必修 HA 缺陷）

**两套租约不要混淆**：本步测的是 k8s 选主租约 `unideploy-backend-leader`
（`backend/internal/leader/leader.go`：LeaseDuration **15 s** / RenewDeadline **10 s** / RetryPeriod **2 s**，
`ReleaseOnCancel: true`，identity = Pod hostname）；A7 的 **DAG run 租约 10 s / 30 s / 2** 是另一套，
实测归 E5-3，本步未涉及。

注入手段：优雅删除、`--force --grace-period=0`、节点侧 `kill -KILL`、节点侧 `kill -STOP` + `CONT`。
信号必须从节点（祖先 PID 命名空间）发——命名空间内对 PID 1 发 SIGSTOP/SIGKILL 被内核忽略（发现 37）。
每轮同步采集：宿主侧 Lease 0.4 s / Endpoints 0.5 s 轮询、双副本日志跟随、节点内 ClusterIP 10 rps +
逐 Pod 直连 2 rps 请求流（2 s 超时）、目标副本 netns 内 8080 端口 socket 0.3 s 快照。
共 10 轮独立注入（优雅删除 ×4、force ×1、SIGKILL ×2、45 s 冻结 ×1、19 s 冻结 ×2）。

### 接管时延与请求影响（时刻均相对注入）

| 场景 | 轮 | SIGTERM / 死亡 | 租约释放 | 新 leader 接管 | 进程退出 | ClusterIP 请求 / 失败 | p95 |
|---|---|---|---|---|---|---|---|
| 优雅删除 leader | a2 | +6.06 s | +6.45 s | **+8.24 s**（释放后 2.19 s） | +11.06 s | 575 / **0** | 4.7 ms |
| 优雅删除 leader | a3 | +6.04 s | +6.01 s | **+7.83 s**（1.79 s） | +11.04 s | 578 / **0** | 4.1 ms |
| 优雅删除 leader | a4 | +6.06 s | 空窗未采到 | **+6.27 s** | +11.06 s | 578 / **0** | 4.2 ms |
| 优雅删除（Shutdown 停顿轮） | a | +6.06 s | +16.21 s | **+17.86 s**（1.80 s） | +21.06 s | 572 / **0** | 4.8 ms |
| `--force --grace-period=0` | b | +0.99 s | +1.26 s | **+2.44 s**（1.45 s） | — | 674 / **0** | 4.1 ms |
| 节点侧 SIGKILL | k | 立即 exit 137 | 未释放（同身份重获） | **无接管**，重启进程 +0.95 s 重获 | restartCount +1 | 769 / 4（0.52%） | 3.9 ms |
| 节点侧 SIGKILL（复跑） | k2 | 立即 exit 137 | 未释放（同身份重获） | **无接管**，重启进程 **+0.58 s** 重获 | restartCount +1 | 770 / 3（0.39%） | 3.7 ms |
| SIGSTOP 45 s → CONT | c | 冻结中 SIGTERM 挂起 | 租约过期 | **+15.82 s** | CONT 后 +4.99 s（exit 0） | 1149 / 15（1.31%） | 4.0 ms |
| SIGSTOP 19 s ×2 | d | 无 SIGTERM（避开 liveness） | 过期 18.55 s / 20.35 s | 第一次 **+16.59 s**；第二次**无接管** | 未重启 | 817 / 15（1.84%） | 3.9 ms |
| SIGSTOP 19 s（复跑） | d2 | 同上 | 过期 **20.58 s** | **无接管** | 未重启 | 935 / 8（0.86%） | 4.0 ms |

SIGKILL 两轮的 3～4 次失败全部是 `Connection refused`，集中在注入后 **0.21 s 内**（端点摘流 k +0.71 s /
k2 +0.18 s 之前的在途连接），恢复 ready 分别 +4.05 s / +5.21 s；`renewTime` 全程无 >3 s 空档。
冻结轮的失败全部是 2 s 超时，**首个挂死请求发起于冻结后 +0.06～0.30 s，末个失败完成于 +15.1～17.8 s**，
与 readiness 摘流时刻（+15.27～18.13 s）吻合——黑洞时长由 readiness（period 5 s × failureThreshold 3）
决定，与租约无关。请求间隔 >1 s 的「空档」是串行打流被 2 s 超时阻塞的测量伪影，不作为可用性判据。

### 判据对照

| 判据 | 证据 | 结果 |
|---|---|---|
| Lease 持有者确认 | 每轮基线 holder 与 `leaseTransitions` 落盘；接管后 holder/acquireTime 变更可逐条对齐 | ✅ |
| 杀 leader 后接管时延 | 优雅 6.27～8.24 s、force 2.44 s、崩溃 0.58～0.95 s（同身份重获）、冻结 15.82～16.59 s | ✅ |
| 租约参数实测 | k8s 选主 15 s/10 s/2 s 与代码一致：释放→接管 1.45～2.19 s ≈ RetryPeriod；冻结→接管 ≈ LeaseDuration | ✅（DAG 10 s/30 s/2 属 E5-3） |
| 原 leader 复活不覆盖新 owner | c 轮失主副本 CONT 后未夺回（q7n8c 保持 holder，随后自身优雅退出）；d 轮失主副本 CONT 后 holder/transitions 不变 | ✅ |
| leader-only 任务随租约迁移 | 失主副本日志 `failed to renew lease` → 5 s 后 `等待后台任务退出超时`；新 leader 侧环境探活落库时间戳连续（~31 s/条） | ✅ |

### 演练发现

30. **失主副本永久退出选主循环（必修 HA 缺陷）**：`leader.Run` 只调用一次 `le.Run(ctx)`，返回即结束，
    `safego.Go` 不重启它。副本一旦失主，进程仍活着、Ready、正常服务 HTTP/WS，但**永不再参选**，
    直到容器重启。实测两次独立窗口：d 轮第二次冻结与 d2 轮，另一副本存活且 Ready，
    leader 的 `renewTime` 空档 **20.35 s / 20.58 s（均 > 15 s 租约）**，holder 与 transitions 不变
    → **无人接管，leader-only 任务停摆**（HTTP 可用性靠 readiness 摘流在 ~17 s 恢复，掩盖了这一点）。
    c 轮之所以第二次冻结能接管（+18.88 s），是因为失主副本已被 liveness 重启、选主循环是新的。
    后果：一次短暂卡顿导致的失主，就把「两副本选主」永久降级为「单点 + 一个不再参选的副本」。
    建议二选一：`le.Run` 外套重试循环（失主后重新参选），或失主即让进程退出交给 k8s 重启。
    **属功能缺陷，不是可选优化**；修复需单独授权，本记录不声称已修。
31. **`leaseTransitions` / `acquireTime` 不能用来统计 leader 切换**：SIGKILL 后 kubelet 约 1 s 重启容器，
    新进程以**同一 identity**（Pod hostname 不变）重获租约，client-go 只更新 `renewTime`，
    `acquireTime` 与 `leaseTransitions` 全不变（k 轮 22、k2 轮 27），另一活选主副本从未接管。
    崩溃恢复因此比租约过期接管快一个量级（0.58 s vs 15.8 s），但**基于 transitions 的告警会漏掉全部崩溃重启**；
    需要另有「无 leader」/「租约 renew 陈旧」告警（见发现 30 的停摆窗口）。
32. **`kubectl delete --force --grace-period=0` 不等于崩溃**：b 轮仍完整走 preStop→SIGTERM→释放租约
    （+0.99 s / +1.26 s / 接管 +2.44 s），只是跳过宽限计时。模拟进程崩溃必须从节点侧 `kill -KILL`。
33. **冻结比崩溃更痛**：SIGSTOP 期间进程不响应但端点仍在，ClusterIP 请求立即挂死，
    黑洞持续 **15～18 s**（readiness 三次失败才摘流）；liveness 的 SIGTERM 在冻结期间**挂起为 pending**，
    SIGCONT 后才投递（c 轮 +44.99 s 处理、+49.99 s exit 0）；若一直不 CONT，
    liveness 三次失败后 **+68 s SIGKILL（exit 137）** 才自愈。对应真实场景：宿主机 CPU 抢占、
    cgroup freezer、存储 hang。40 s grace 对「冻结 45 s」不够——但 kubelet 的 SIGKILL 兜底有效。
34. **leader-only 任务 5 s drain 常态超时**：c 轮失主副本 6 个任务全部 `等待后台任务退出超时`
    （DAG过期接管 / 保留策略清理 / 在途部署清理 / 环境健康探活 / 部署终态收敛 / 配置快照刷新），
    d 轮 1 个（环境健康探活）。根因是这些任务的单轮用独立 Background 超时 ctx（最长 10 min），
    drain 只等 5 s。设计上「超时放弃 + 新 leader 恢复兜底」成立，但日志是 Warn 级噪声，
    且与发现 35 叠加后几乎必然超时。
35. **环境周期探活饥饿**：30 个环境**串行**探活，不可达环境耗满 `probeHealthTimeout = 45 s`
    （实测相邻落库间隔 ~31 s），一轮需 15 min+，而 ticker 周期 5 min、单轮超时 5 min
    → 10 min 内只有 **7 个**环境被探到，其余环境健康状态长期陈旧。
    建议并发探活 + 下调单环境超时，或按环境分片。
36. **10 s Shutdown 停顿是间歇性的，与 SSE 无必然因果（修正发现 27）**：a 轮全程**无 SSE**
    （打流只有 ClusterIP + 逐 Pod 短请求）仍吃满 10 s；a2/a3/a4/b 四轮同样无 SSE 均未停顿（1 ms 内退出）。
    已排除：客户端请求挂死（超时全部发生在副本死亡后探活死 IP）、shutdown hooks（无）、
    DB 连接池上限（未设 `SetMaxOpenConns`）、残留打流进程（无）。**根因待确认**——
    下次复现需抓 goroutine dump（SIGQUIT）才能定位。附带影响：租约释放发生在 `srv.Shutdown` **之后**，
    所以这 10 s 停顿会把 leader 接管从 ~6 s 推迟到 ~18 s（a 轮 +17.86 s）。
37. **测量方法坑（可复用）**：① 命名空间内对 PID 1 发 SIGSTOP/SIGKILL 被内核忽略
    （`SIGNAL_UNKILLABLE`），必须 `crictl inspect <cid>` 取 `info.pid` 再从节点 kill；
    ② `kubectl logs -f` **不跟随容器重启**，崩溃轮的重启日志要事后 `kubectl logs` 补取（k 轮曾因此缺证，
    k2 轮已补全）；③ 节点无 `ss`/`netstat`，socket 追踪改解析 `/proc/<pid>/net/tcp{,6}`；
    ④ 节点→Pod 流量源 IP 是 cni0 的 `10.244.0.1`，与 kubelet 探针无法区分，不能据此判定连接来源。

结论：**E5-2 四项判据达成**（持有者确认、接管时延、k8s 租约参数、复活不覆盖）。
但发现 30 是必修 HA 缺陷、发现 35 是容量缺陷，两者都不在原判据字面范围内，
因此 **E5 整体仍保持未勾**；发现 31/33/34 转化为部署文档必查项与告警要求。
演练后已 `rollout restart` 恢复两副本均为新选主循环的干净状态（0 重启、s77vd 为 leader）。

## E5-3 DAG 跨副本取消与并发重试 ✅（判据达成，附一项必修事件缺陷）

日期：2026-11-15。被测对象是 **A7 的 DAG run 租约**（心跳 10 s / TTL 30 s / MaxMissed 2，
`lease_owner` 为进程级 UUID、`lease_generation` 做 CAS），**与 E5-2 的 k8s 选主租约是两套机制**，
参数与判据都不可互相套用。本轮 leader 为 s77vd、follower 为 x2r9t，两副本均处于存活选主循环。

### 载具与身份

- 演练 ns 只授予 leader Role（**无 Jobs RBAC**），shell/buildkit 节点跑不起来，故用 **approval 节点**
  做载具：进程内阻塞轮询（5 s），不产生集群副作用，且天然提供「长时间在途」窗口。
  流水线 `dag`（`cac37325…`）= gate1 → gate2，两节点均 `approvers=admin`、`timeout_hours=1`。
- **触发与审批必须分身份**：平台禁止审批自己发起的运行（`ensureNotRunTrigger`）。
  x1/x2 用 admin 触发，导致审批腿 403；x3 起改用专用账号 `e5trigger` 触发、admin 审批。
  该账号受 R01 应用成员可见性约束，需先 `POST /applications/<id>/members` 加成员，否则读流水线 404。
- 观测三路：宿主侧 1 s 粒度直读 DB（`lease_owner`/`lease_generation`/`lease_expires_at`/
  `cancel_requested` + 节点状态与 attempt + 审批单），API 经节点内脚本打到**指定 Pod IP**
  （决定 owner 归属），信号从节点侧发。产物 `/tmp/e5-drill/e5_3x*_{db.jsonl,meta.json,*.log}`。

### 六条腿实测

| 腿 | 注入/动作 | run | 关键时延 | 结果 |
|:--|:--|:--|:--|:--|
| x1 | 经 **非 owner**（leader）取消 | `851d9ff5` | 取消→aborted **4.96 s** | 200/running 如实返回；`cancel_requested` 消费为 false、owner 释放、gate1 aborted / gate2 skipped |
| x2 | SIGSTOP owner 45 s | `8cc15f4e` | 接管 **40.12 s** | gen 1→2、审批单**复用不重建**；但 45 s 冻结触发 liveness，CONT 后旧主 6 ms 内 exit 0，**fencing 未被检验**（由 x6 替代） |
| x3 | SIGKILL owner | `8b32e16f` | 接管 **48.05 s** | gen 1→2、审批单复用；follower restartCount 1→2 且 Ready，其重启日志**无 DAG 恢复**（leader-only 成立）；接管后审批 gate1→success、gate2→running |
| x4 | 两副本**同毫秒**并发重试 | `9b46a3bc` | 双方均 200（异步） | gen **只 +1**、单 owner；败方 follower 显式报「重试执行权已被并发请求取得」；gate1 success/attempt 1、gate2 running/attempt 1 |
| x5 | 审批与取消**并发**（相隔 42 ms） | `9b46a3bc` | 取消胜出→aborted **0.6 s** | gate1 aborted / gate2 skipped；终态 +20 s 与 +87 s 均不翻覆 |
| x5b | 审批先赢→success，再取消/重试 | `e0993510` | gate2 审批后 **4.9 s** success | 终态后两副本取消均 **400**「运行已结束，无法取消」、重试均 **400**「仅失败或已取消的运行可重试」；终态 +10 s/+98 s 完好 |
| x6 | 冻结 owner **3.06 s** + SQL 强制租约过期 | `93edae4c` | 接管 **3.06 s** | 旧主 CONT 后 6.19 s 报 `pipeline run lease lost: … FinishRun(failed)`；DB 仍 running/gen 2/新 owner，节点状态与 attempt **全未被覆盖**；新 owner 继续推进 |

x6 是把冻结窗口压到 liveness 阈值以下的关键：接管扫描器是**固定 30 s ticker、无 jitter**
（`startLeaderTicker`），三次独立采样相位一致（16:04:21.341 / 16:19:51.336 / 16:28:51.338），
据此提前 3 s 注入并强制 `lease_expires_at = now() - 1s`，gen 一变即 CONT——旧主来不及被探针杀掉，
才真正走到「失租后仍尝试落库」的路径。

### 租约参数量化（A7 的 10 s / 30 s / 2）

| 参数 | 标称 | 实测 | 判定 |
|:--|:--|:--|:--|
| 心跳间隔 | 10 s | 续租间隔样本 9.46~11.20 s（1 s 采样粒度所致离散） | ✅ |
| 租约 TTL | 30 s | `lease_expires_at − DB now()` ∈ 28.61~29.96 s | ✅ |
| MaxMissedHeartbeats | 2 | DB 错误连续计数阈值，本轮未触发 | **属 E5-5**（DB 故障腿）验证 |
| 接管扫描周期 | 30 s | 固定 ticker 无 jitter，相位三次采样一致 | ✅ |

**接管时延 = 剩余 TTL（≤30 s）+ 扫描相位等待（≤30 s），理论上界 ~60 s**。
x3 分解：SIGKILL 时 `expires_at=16:19:28.178`（剩余 24.89 s）→ 下一 tick 16:19:51.336（等 23.16 s）= 48.05 s。
即 40~49 s 的实测值**不是租约参数偏大，而是扫描周期带来的相位等待**；要压缩须减小扫描周期或改事件驱动接管。

### 判据对照

| # | 判据 | 证据 | 判定 |
|:--|:--|:--|:--|
| 1 | 非 owner 副本取消生效 | x1：4.96 s 收敛 aborted，≤一个心跳周期；请求方如实返回 running | ✅ |
| 2 | 双副本并发重试仅一方成功 | x4：gen 只 +1、单 owner、败方显式报错 | ✅ |
| 3 | SIGSTOP/SIGKILL 原 owner 后接管 | x2 40.12 s、x3 48.05 s，接管后仍能推进 | ✅ |
| 4 | 复活不覆盖（fencing） | x6：旧主 `FinishRun(failed)` 被拒，DB 全字段未变 | ✅ |
| 5 | 终态不被覆盖 | x5 取消胜出后不翻覆；x5b success 后取消/重试全 400 | ✅ |
| 6 | 租约 10 s/30 s 确认 | 上表实测；MaxMissed=2 留 E5-5 | ✅（2 待 E5-5） |

### 演练发现

- **发现 38（必修）：fencing 只保住了 DB，事件链路未被 fencing——失租旧主对外发布假失败。**
  x6 中旧主落库被拒后，仍向 `platform_events` 写出三条与 DB 矛盾的事件且全部 `sent`：
  16:28:57.757 `pipeline.node_status` **failed**（gate1，DB 实为 running）、
  .762 `pipeline.node_status` **skipped**（gate2，DB 实为 pending）、
  .767 **`pipeline.failed` 而 payload.status=running**。直到 16:29:11.383 新 owner 发出 success 才纠正，
  **矛盾窗口 13.63 s**。因为节点状态事件走事件表统一分发（SSE / Webhook / 通知），
  外部订阅者会收到一次不存在的失败。两处根因：
  ① `scheduler.executeNode` 在 `persistNodeStatus` 返回 `ErrLeaseLost` 后仍无条件 `sink.NodeStatusChanged`
  （`engine_impl.go:523-536`、级联 skip 的 `:570-571`）；
  ② `startDAGBuild` / `RetryDAGRun` 的 safego 在 `Run` 返回错误后仍无条件 `publishRunFinished`
  （`pipeline_service.go:605-611`、`pipeline_dag_ops.go:102-107`），而该函数把**任何非 success 状态**
  都发成 `pipeline.failed`（`pipeline_service.go:967-970`），于是 running 也被发成失败主题。
  修复方向：失租（`ErrLeaseLost`）时跳过事件发布，且 `publishRunFinished` 只在 run 确已终态时发布。
- **发现 39（应修）：审批单缺运行态与过期守卫，且无清理器。**
  实测对一条 **run 已 aborted** 的 gate 调审批通过接口返回 **200**，审批单翻成 approved，
  而 run/node 仍 aborted（`ApproveNode` 只校验 pending + approvers 命中 + 自审批，
  不看 run/node 终态也不看 `expires_at`，`pipeline_approval_service.go:81-102`）。
  同时 `pipeline_approvals` **没有任何过期清理器**——`AutoExpire` 处理的是部署审批
  （`ApprovalRepository.ExpireOverdue`），DAG 审批单的 `Expire` 只由执行器轮询调用，
  运行一旦终态执行器就退出，pending 行永久滞留。演练结束时实测 **5 条 pending 孤儿挂在 aborted 运行上**。
- **发现 40（应修）：重试复用既有审批决策，且丢失审批单关联。**
  x4 重试后 gate1 **直接 success**（attempt 1），原因是它在 x5 里已被 approved，
  `ensureApproval` 按 `node_run_id` 复用旧审批单并走终态快返——**重试不需要任何人再审批**。
  对生产审批门这是语义风险（取消后重试即绕过重新审批），需产品口径确认是否应按 attempt 重新建单。
  另：复用分支不调用 `SetExternalRef`，而 `PrepareRunRetry` 已清空 `external_ref`，
  导致重试后节点 `external_ref` 为空（实测 x4 gate1 ref=""），节点详情丢失审批单关联。
- **观察（非缺陷）**：跨副本审批写入可用——x5b 中 owner 是 follower，审批请求打到 leader 仍 200 并正确推进；
  取消请求方不是 owner 时如实返回 running 而非谎报终态，符合 A7 设计。
- **测量教训**：长冻结（≥30 s）会被 liveness 抢先重启，旧主优雅退出后**根本不写库**，
  fencing 腿会得到「看起来通过实则未检验」的假阳性（x2 即如此）。
  验证 fencing 必须让旧主**活着回到调度**，因此冻结窗口要显著小于探针容忍时间，
  并用 SQL 强制过期 + 对齐扫描相位来把接管提前。

结论：**E5-3 六项判据达成**（MaxMissed=2 留 E5-5）。但发现 38 会让外部订阅者收到假失败，
属必修；发现 39/40 涉及审批语义与审计完整性，需修复或产品裁定。
因此 **E5 整体仍保持未勾**。演练后所有 run 均已收敛终态，两副本 Ready、leader 未变。

## E5-4 部署中断恢复与 ArgoCD 节点幂等 ✅（判据达成，附两项必修缺陷 41/42）

<!-- 判据：apply 前/后/跟踪前中断不漏发不误报不覆盖终态；恢复复用原 DEPLOYMENT_ID；崩溃窗口不产生第二条发布 -->

### 第 3 项：统一轮询目标镜像校验与中断恢复

准备：为 `drill-smoke` 账号签发 12 h apiKey 并 PUT 到 e2-drill 环境（E2 期 token 已过期，
z0 首跑 401 失败，现场保留为 `e5_4z0tokexp_*`）；节点侧 `e5lib.py`（API 调用 / crictl 解析 PID / 信号注入）。

基线 z0：健康镜像部署 18.57 s 收敛 success；created_at→started_at 实测 **8.8 ms**（W1 窗口宽度的实测依据），
ArgoCD spec 写入约 +10 s。z1（坏镜像 `drill`）复现假成功（见发现 41）。

四个中断窗口全部注入命中（SIGKILL，冻结步进用于毫秒级 W1）：

| 腿 | 窗口 | 杀掉的副本 | 恢复路径 | 结果 |
|---|---|---|---|---|
| z2 | W1：pending 且 started_at 空（8.8 ms 窗口，7 切片命中） | leader s77vd | follower x2r9t 经租约过期接管（+15.8 s），分支 2「恢复待执行的受理部署」 | ✅ success +31.3 s，new_records=1，created×1 |
| z3 | 写入前：started_at 已写、ArgoCD 未写（命中 +0.05 s） | leader s77vd | 同 Pod 重启抢回租约（+0.6 s），分支 3「恢复在途部署执行链」 | ✅ success +17.0 s，new_records=1，created×1 |
| z4 | 写入后跟踪前：ArgoCD 已写、created 事件未发（命中 +10.7 s） | leader s77vd | 分支 3（恢复重 apply 约 20 s） | ✅ success +31.8 s，created×1 + succeeded×1，无重复 created |
| z5 | 跟踪中：记录 running（ArgoCD Progressing） | leader x2r9t | 同 Pod 重启，分支 3（+11.6 s） | ✅ 补镜像后 success，new_records=1 |
| z6 | follower 执行中断：请求落在 follower s77vd、写入前窗口击杀 | follower s77vd | **无人恢复**（见发现 42） | ❌ 记录悬挂 pending，216 s 后仍 pending，新部署 40901 |

**发现 42（必修）：follower 执行中断后记录悬挂 + 互斥索引占用最长 7 天。**
`RecoverActiveDeployments` 只在 OnStartedLeading 执行（follower 重启不触发），
`ReconcileTimedOutDeployments` 只扫 `running`（`ListRunningStale`），而该记录停 `pending`
（started_at 已写）→ 仅 7 天 `FailStaleActiveDeployments` 兜底；期间 app+env 在途互斥索引被占用，
后续部署全部 409（40901）。重启 leader 后分支 3 正确接管（重写 ArgoCD tag → Degraded → failed，
事件 created+failed 各一条，互斥解除），证明恢复分支本身正确、缺的是触发时机。

不漏发/不覆盖终态：z2/z3/z4/z5 全部 new_records=1、created 恰一条、终态事件恰一组。

**发现 41（必修，误报成功）：目标镜像校验只比 spec 参数，成功判定早于目标落地。**
`recordReachedTargetImage`（deployment_service.go:1662）统一链路只比对**平台自己刚写入的**
ArgoCD Application spec `image.tag` 参数，不校验 live 工作负载；叠加 ArgoCD 写入后约 20 s 的陈旧
`Healthy/Synced`，首轮轮询即判成功。10 Hz×860 点采样（z7，记录 `2a035efe`，目标 `e5missing2` 不可拉取）：
+17.2 s 判 success 时 live 仍是旧镜像 `e5good7`（gen 8/8、updated=2），+30.9 s live 才切换并 ErrImagePull；
`deployment.succeeded` 已对外发送。健康镜像同样命中（z8）：+17.1 s 判 success，live +31.0 s 才切到目标、
+41.1 s 才真正 Healthy/Synced——**成功信号系统性提前 14~24 s**，坏镜像时是永久假成功。轮询代码注释里
「旧镜像 Healthy 不得收敛 success」的意图（deployment_service.go:1446-1448）与实现不符；
存量 `GitOpsImage` 路径按 live 镜像列表匹配反而是对的口径。

「目标 Degraded 失败」分支验证（z9/z10）：坏镜像部署因发现 41 提前假成功，Degraded 分支不可达
（z9 记录 success、终态两 Pod CrashLoopBackOff）。用 chart 临时渲染 `progressDeadlineSeconds=60` +
`strategy: Recreate` 把可用副本打到 0，待 ArgoCD 已报 Degraded 再发起部署（z10）：
首轮轮询即判 `failed` + `deployment.failed`——**分支本身正确，问题是发现 41 让它几乎没有机会执行**。

### 第 6 项：DAG argocd_deploy 节点幂等

fixture：应用 `e5-dag-drill` 下重建 provider=dag 流水线（单 `argocd_deploy` 节点，
config `app_name=demo-app / env_name=e2-drill / wait_timeout_hours=1`），`IMAGE_REF` 经触发参数注入。

| 腿 | 场景 | 结果 |
|---|---|---|
| d1 | 正常部署 | ✅ 节点 success，outputs.DEPLOYMENT_ID == external_ref == 部署记录 ID，幂等键 `dag:<node_run_id>:0`，恰 1 条记录 |
| d2 | 创建与引用落库之间崩溃（冻结步进 +0.223 s 命中：记录已 commit、external_ref 未落）杀 leader | ✅ 三段恢复协同：部署恢复先重执行受理记录（+0.9 s）→ DAG 重放因旧租约失败 → 30 s 后 dagTakeoverScanner 接管租约完成重放，**凭幂等键查回原记录复用**，new_records=1，DEPLOYMENT_ID 与复用记录一致 |
| d3 | 审批中语义（env 临时 require_approval） | ✅ 审批单 pending 45 s 期间记录 pending_approval、节点保持 running 且 external_ref/DEPLOYMENT_ID 已落；approve 后 success，节点 success |
| d4b | 失败语义 | ✅ 部署记录 failed（超 10 min pollTimeout 收敛）+ `deployment.failed` → 节点 failed |

结论：**第 3 项恢复/不漏发/不覆盖判据达成，第 6 项全部判据达成**；但发现 41（误报成功，违反
「旧镜像 Healthy 不成功/不误报」）与发现 42（悬挂+互斥占用）均为必修，**E5 整体保持未勾**。

### 演练后修复与回归（2026-11-16）

**发现 41 修复（8f7988d4）**：`recordReachedTargetImage` 统一链路收敛改为
「image.tag 参数命中 **且** live 镜像列表（status.summary.images）含目标 tag」，三个收敛入口共用。
fake ArgoCD 的 summary 镜像与 spec 参数解耦为独立字段以复现陈旧窗口；新增回归
`TestWebhookSuccessRequiresLiveTargetImage`（陈旧窗口不收敛、live 切换后收敛）。
kind 双副本真集群回归：健康镜像部署收敛从旧 +17s 推迟到 **+45.1s**（live 真切换后）；
不可拉取镜像 +70s 仍 running（旧代码 +17s 假成功），**+529s 经 pollTimeout 收敛 failed**，
`deployment.created`/`deployment.failed` 各恰一条，无 succeeded 误发。

**发现 30 修复（091c9610）**：`leader.Run` 外层加重试——client-go 在失去 leadership 后返回，
失主副本原实现永久退出选主。现退避 RetryPeriod 重新参选，期间不抢占未过期租约（过期由
client-go 按观察时间判定）。新增 `internal/leader` 回归×2（故障失主→恢复重新当选；
不抢新鲜租约、其过期后接管，fake 锁含资源变更检测语义）。kind 双副本两轮冻结注入：
①冻结现任 leader → 另一副本 21.2s 接管；②解冻失主副本（不抢租约）→ ②再冻结现任
leader → **失主副本重新参选并在 17.2s 接管**（日志可见重新「选主启动 → acquired lease」）——
旧实现此场景 leaderless 停摆。

**发现 42 修复（7c34c0cb）**：新增 leader 周期任务 `deployment.recoveryScanner`（60s）驱动
`SweepOrphanedDeployments`——启动恢复只覆盖「本进程重启」，follower 执行中断的孤儿记录此前
无人恢复。扫描跳过本实例在执行/跟踪的记录（executing 集合 + pollers）；started_at 已写的孤儿
走幂等 apply-and-track 恢复；started_at 为空的受理（排队/孤儿形态不可分，无跨副本归属信息）
不重执行，超 pollTimeout 收敛 failed 释放互斥——**该形态的互斥占用从 7 天降为 ≤10 min**。
kind 双副本回归（leader 不动、PID 不变）：击杀 follower 后孤儿 **41 s 收敛 success**
（created+succeeded 各恰一条）、互斥释放（新受理 201）、扫描日志 `recovered=1`、
启动恢复在跑的记录被正确跳过（无重复恢复日志）。

**发现 38 修复（012762e8）**：事件发布纳入租约 fencing。引擎侧终态/级联 skip 事件仅在
fenced 落库成功后发布，`ErrLeaseLost` 一律静默且不再空重试；服务侧触发 goroutine 只在
run 已终态时发布终态事件（修复「以 running 状态发假 pipeline.failed」的根因），接管重放
按同一终态守卫补发布（对偶修复：接管完成的 run 此前无人发 succeeded），终态事件按 run
判重防双发。kind 双副本回归：触发落 follower、冻结 owner → leader 接管（37.7 s，gen=2）→
解冻，run 收敛 success ↔ 事件**恰一条 `pipeline.succeeded`**（running×2+success×2），
零 failed/skipped 假事件——E5-3 的 13.63 s 矛盾窗口消除。

**发现 39 修复（a85c9c2f）**：审批接口补运行态与时效守卫——`Approve`/`Reject` 统一走
`ensureDecidable`：run 已终态→409「流水线运行已结束，审批不再生效」、节点已终态→409
「运行节点已结束，审批不再生效」、pending 已过截止→先落 expired 再 409「审批已超过截止时间」，
死运行的审批单不再被翻状态。清理器缺口并入 leader 周期任务（autoExpireScanner，10 min）：
`AutoExpire` 后追加 `SweepTerminalRunOrphans`，终态 run 上悬挂的 pending 审批单批量置 expired。
回归（Postgres 测试库）：`TestApproveNodeDecidableGuards`×4 子用例（run aborted 拒批且单据不被
改写、节点终态拒批、过期先 expired、reject 同守卫）+ `TestSweepTerminalRunOrphans`
（终态 run 行收敛、在途 run 不动）。

**发现 40 修复（68b97603）**：`ensureApproval` 区分「同次执行恢复重放」与「重试新轮次」——
以节点行 `external_ref` 是否等于既有审批单 ID 为判据（重启重放保留 ref；`PrepareRunRetry`
清 ref 且 attempt+1），读节点行失败显式报错防盲目重置已批单。恢复重放仍终态快返且不改写
审批单；重试则将上一轮终态单 `ResetPending`（清审批人/意见、刷新截止时间）重新开放审批，
经 `SetExternalRef` 恢复单据关联，日志明示「重试不沿用上一轮审批决策」。回归（Postgres
测试库）：`TestApprovalExecuteRetryReopensApproval`（重试→pending、清决策、刷新截止、
ref 回写）+ `TestApprovalExecuteResumeFromTerminal` 扩展（external_ref 预置下快返且状态不改写）。

**发现 43 修复（591f9fae）**：认证回查错误分级——`ValidateTokenUser` 区分用户不存在
（`ErrRecordNotFound`→401「用户不存在或已被禁用」）与存储故障（→503/50301，详情记日志脱敏），
middleware 的 REST 与 WS 票据路径透传 validator 错误语义，DB 不可达不再伪装成
「Token 无效或已过期」。回归：`TestAuthStorageOutageReturns503` / `TestAuthWSStorageOutageReturns503`
（存储故障 503+50301），既有 401 语义用例对齐后全绿。

**发现 44 修复（a85c9c2f）**：DAG 终态孤儿三层收敛——①`FinishRun` 事务内 fenced 主行更新后
同步 `convergeRunSideState`（pending 节点→skipped、running 节点→aborted、pending 审批单→expired），
自杀/取消路径兜底；②`CancelDAGRun` 与过期接管 cancel 分支显式收敛（失败仅 Warn 不阻断）；
③leader 周期清理器兜底：`SweepTerminalRunOrphans` 批量收敛终态 run 悬挂节点行
（审批单 expired 见发现 39）+ `RejectDAGDeploymentsOfTerminalRuns` 按
`dag:<node_run_id>:<attempt>` 幂等键把终态 run 的 `pending_approval` 部署记录拒绝释放互斥，
不再需人工 reject 解锁。回归（Postgres 测试库）：`TestFinishRunConvergesSideState`
（hanging running→aborted、waiting pending→skipped、done 节点不动、pending 审批→expired）+
`TestRejectDAGDeploymentsOfTerminalRuns`（恰拒 1 条、在途与非 DAG 记录不动）。

**发现 35 修复（aae907f8）**：`ProbeAllEnvironments` 由串行改为 `probeConcurrency`(8)
有界并发 worker 池，逐环境独立超时仍为 45 s、落库与失败 Warn 口径不变；ctx 取消时
停止起新探测并等待在途完成。串行实现下 30 环境（不可达耗满单环境超时）一轮 15 min+、
超出 5 min 单轮预算，10 min 内只能探到 7 个；并发后最坏 4 波 × 45 s ≈ 3 min 整轮完成，
健康状态不再长期陈旧。回归（Postgres 测试库，-race）：环境数 20 > 并发度 8 时整轮
覆盖全部环境并逐一落库 unhealthy；既有 healthy/unhealthy/故障恢复翻转三用例保持全绿。

以上各项回归均为单测/集成（Postgres 测试库 TEST_DB_URL），未复跑 kind 双副本演练。

### 演练后清理

drill values/generic chart 临时改动（Recreate、progressDeadlineSeconds）已 revert；工作负载已
恢复 RollingUpdate + 健康镜像（两 Pod Ready）；节点临时镜像 tag（dep/e5crash/e5good*~e5good8/
e5missing*/e5dag1~7）已移除；审批开关已还原。修复回归轮（2026-11-16）镜像
e5fix41/fix30 已上双副本，临时 tag（e5p1bad/e5p2bad/e5p3/e5p3b/e5p4/e5load/e5appr*/e5fixbad/
e5fixmissing）已清，工作负载终态 demo-app:e5good。

### 工具产物

`/tmp/e5-drill/`：编排脚本（e5_4_run.py、e5_4_sleg.py、e5_4_dep.py、e5_4_inject.py、
e5_4_d2inject.py、e5_4_sample.py、e5_4_align.py、refresh_argocd_token.py）、各腿
`e5_4{leg}_meta.json` / `_db.jsonl` / `_sample.jsonl` / backend 日志切片；节点侧
`/tmp/e5/`（e5lib.py、注入器、采样器）。凭据仅在 /tmp，未回显。

## E5-5 短时 DB/Redis 故障与自愈 ✅（判据达成，附发现 43/44）

<!-- 判据：认证 fail 策略、失败可见、依赖恢复后自愈、无数据损坏与悬挂终态、中断与恢复时长 -->

### p1：Postgres 短时不可达（scale 0 → 20s → scale 1）

- **认证 fail 策略 = fail-closed**：DB 不可达期间全部认证请求被拒（JWT 每请求回查 `ValidateTokenUser`），
  无半可用假象；登录返回 500/50001，部署受理返回 401。残留记录 0（中断期部署尝试未落任何行）。
- **失败可见**：readiness 探针连续 Warn「readiness 探针数据库检查失败」（Pod 转未就绪，LB 层同步可见）；
  GORM 错误完整落日志（SQLSTATE 57P01 / DNS 解析失败）。
- **自愈**：scale=1 后 **22.7 s** 首个 200（含 PG Pod 重启），无需重启 backend；数据零损坏
  （records/events 计数前后完全一致 27091/192232，active=0）。
- **发现 43（应修，语义失真）**：`checkTokenUser`（auth.go:265）把「DB 不可达」与「token 失效」
  同映射为 401「Token 无效或已过期」——客户端被引导无意义重新登录（而登录也失败）、监控上被误算成
  认证失败率而非依赖故障。修复方向：回查错误区分「用户不存在/版本不符」与「存储故障」（后者回 503/50001）。

### p2：Redis 短时不可达（SIGSTOP 26s → SIGCONT）

三条 Redis 依赖按文档化策略全部实测符合：

| 依赖 | 中断期行为 | 恢复 |
|---|---|---|
| 登录限流 | 降级各副本内存限流 + Warn（login_limiter_redis.go:112）：连错 5 次后第 6 次 429 锁定，多副本计数暂不共享 | 恢复后 Redis 计数生效 |
| WS ticket | **fail-closed**：签发 500「票据签发失败，请稍后重试」，不降级内存（避免 A 签发 B 无法消费） | 签发即恢复 200 |
| SSE 跨副本广播 | 退化 leader-only 推送 + Warn（redis_bridge.go:115） | 自动恢复 |
| 部署链路 | 不受影响（GitOps Redis 锁只在 values 编辑路径 application_values.go:409，部署链路不经过） | — |
| 认证 API | 不受影响（JWT 不查 Redis），env 接口全程 200 | — |

`redis_probe` 全程可见：down/recovered Warn 各一条，downtime=25.97 s。恢复无需重启 backend。

### p3：DAG 运行中 DB 中断——MaxMissedHeartbeats=2 失租自杀（E5-3 遗留项补验）

审批挂起的 DAG run 遇 DB 中断 26 s：心跳 10 s/次，**连续 2 次续租失败即 cancelRun 自杀**
（engine_impl.go:143-160），run 收敛 `failed`、lease 清空，DB 不可达期间不绕过所有权继续调度外部任务
——**判据达成，无僵尸执行**。但暴露收尾缺口：

- **发现 44（应修，缺陷 39 的具体化后果）**：自杀收敛后①在途节点行停留 `running`（收敛写库撞上
  DB 不可达即永久丢失，无重试/兜底）；②挂起的部署审批单与 `pending_approval` 记录无人清理
  ——app+env 在途互斥被锁死，新部署全部 409，需人工拒绝解锁（本轮实测 40901 后 reject 恢复）。
  配置了审批超时的环境可由 autoExpireScanner（10 min 周期）兜底拒绝，未配置超时的环境永久锁死。
  修复方向与缺陷 39 合并：DAG 终态时同步收敛节点行与未决审批单 + 审批单清理器覆盖。

### p4：在途部署跨 DB 中断

部署执行至 +12 s（applyAndTrack 中段）拉停 DB 20 s：轮询按错误 continue 不误判，DB 恢复后
**+48 s 收敛 success**（finish 写库在恢复后完成），无悬挂。与发现 42 对照：p4 的记录已写入
started_at 且走完 applyAndTrack、进入轮询跟踪，故能自愈；42 的缺口在于「执行链中断在轮询建立之前」。

### 判据结论

认证 fail 策略、失败可见、恢复后自愈、无数据损坏、中断与恢复时长（DB 22.7 s / Redis 26 s，
均无需重启应用）全部达成；发现 43（认证语义失真）应修、发现 44（自杀收尾缺口，并入缺陷 39 修）
应修，**E5 整体保持未勾**。演练后临时镜像 tag（e5p1bad/e5p2bad/e5p3/e5p3b/e5p4）已移除，
审批开关已还原，active 记录 0。

## E5-6 主路径压测与容量基线 ✅

<!-- 判据：登录/审批/发布/DAG/制品并发压测，P95/错误率/资源占用/DB 连接数，容量证据与人工扩容方案 -->

方法：kind 节点内直连 leader Pod IP，python 线程并发（避开 port-forward 与宿主机噪声）；专用账号
`e5load`（invite 初始密码，不回显）；DB 27,091 条部署记录 / 192,232 事件的真实数据规模上压读路径。

| 场景 | 并发/总量 | P50 | P95 | 结果 |
|---|---|---|---|---|
| 登录（有效凭据） | 5 并发 × 100 | 326 ms | 800 ms | 0 错误，13.9 rps（bcrypt 主导） |
| 读路径（部署列表 20 行） | 10 并发 × 200 | 92 ms | 138 ms | 0 错误，99 rps（P99 1.24 s 为首查抖动） |
| 发布受理并发（同 app+env） | 12 并发 × 1 | 2.30 s | 2.53 s | **恰 1×201 + 11×40901**——在途互斥索引无竞态穿透 |
| 制品上传 4 MiB | 10 并发 × 10 | 1.46 s | 1.61 s | 10×201（唯一文件名；同名并发触发 409 唯一冲突属预期） |
| 制品下载 | 5 并发 × 20 | 108 ms | 1.69 s | 20×200 |
| 审批并发（同一审批单 3 人同时 approve） | 3 并发 × 1 | — | — | **恰 1×200 + 2×409**，审批单状态守卫无双审；记录收敛 success |
| DAG 触发并发 | 8 并发 | — | — | 触发 API 全 201（1.71 s）；互斥使冲突 run 失败（无竞态创建） |

资源占用（读负载 ~11 rps、50 行/页）：backend ≤3% 单核 / RSS ≤56 MB（两副本），PG ≤2.3% / 186 MB；
`pg_stat_activity` 峰值 **17 连接**（GORM 默认池内）。全部场景零 5xx、零数据异常。

**容量证据与人工扩容方案**：
- 当前瓶颈排序：①发布/审批受 app+env 在途互斥约束（设计上限=串行，扩副本不提升单 app+env 吞吐）；
  ②登录受 bcrypt CPU 成本主导（5 并发即 P95 0.8 s，高登录量环境按 CPU 扩副本）；③读路径在 27 k 记录
  规模下 P95 138 ms，10 倍数据量后靠分页/索引维持（dashboard 查询已有聚合快照）。
- 扩容路径：副本扩容仅提升 HTTP/WS 与读吞吐（轮询/leader 任务不随副本扩展，见任务包 08 禁区）；
  DB 连接池峰值 17 远低于默认 max_connections=100，两副本形态无需调池；制品吞吐受 MinIO 单实例约束，
  扩容先于 backend 扩 MinIO 资源。
- 演练观测工具：/tmp/e5-drill/e5_6_load.py（节点侧压测）、e5_6_samples*.json / e5_6_backend_stats.json
  （资源采样）。

**运维注记（演练中发现，非缺陷）**：部署发起人若同时是唯一配置审批人（如 admin 自建审批单，
default_approvers=["admin"]），自审批守卫下无人可审，记录停留 pending_approval 锁死 app+env 互斥
直至审批过期（expires_at，本例 2 天）。生产配置必须保证审批人集合不与高频发起人重合，或配置审批
超时让 autoExpireScanner 兜底。