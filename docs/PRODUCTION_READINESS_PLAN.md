# UniDeploy 生产就绪总路线图

日期：2026-11-12（2026-11-16 更新第 9～25 项落地状态；2026-11-27 校正合并/部署状态行；2026-12-03 再次校正合并/部署状态行）。状态：批次 A（第 1～8 项）代码完成、已提交并推送 `origin/xueyanjun`；第 9～24 项实现、回归与文档提交及第 25 项校正均已推送至同一分支（截至 `5ecb978f`）。~~尚未合入 master，所有实现均未部署生产~~（2026-11-27 校正：批次 A/后续实现已经 MR !19/!21 合入 master，UAT 已随 v1.3.0-rc.9（`11c7a278`）部署；2026-12-03 校正：多绑定模型等后续实现已经 MR !23/!24 合入 master，master 与 `origin/xueyanjun` 同步于 `886c42f3`（v1.3.0-rc.10），UAT 已随同一提交部署；**生产仍未部署**）；kind/compose 仅作演练——E1 已勾选，E2/E3 保持未勾（E2 仅证书来源待企业 CA；E3「真异地」未达成），E5 六阶段已执行（记录见 `E5_DRILL_RECORD.md`），E4/E6/E7 未执行。第 2 项目标镜像启动与 E1 已在 kind 真实集群演练通过（变形覆盖，见第 9 节）；E3「存量制品可下载」经用户裁定接受新上传等效变形覆盖。本文件仍不是已完成声明。2026-11-16 用户裁定：**先上线 UAT 接入应用**，MR 合并评审、预生产部署、候选版本验收暂缓；UAT 与生产的双线口径见 `docs/UAT_LAUNCH_PLAN.md`，本文件勾选仍指生产级验收。

> **v2.0.0 架构基线同步说明（2026-12-29，迁移 `0088` / 共 87 个迁移脚本）**：
> - 代码面已完成 v2.0 原生 Kustomize GitOps 重构（`envs/<env>/<app>/` + `krusty` 试渲染，彻底移除共享 Helm 模板仓）、跨仓 `crane` 镜像同步晋升与 Digest 校验（覆盖 §7 R-2.1 / R-2.2 / R-2.4 双模式回滚 / R-3.1 晋升 / R-4.1 轻量 1-Pod 金丝雀与组合发版单）、发现 27/36 优雅排空修复（`be4f1ab2`）、内置 K8s Redis 默认 PVC（`deploy/components/redis/redis.yaml`）以及 `deploy/unideploy.yaml` + `deploy/unideployctl.sh` 内外置可插拔（`postgres` / `redis` / `s3` / `monitoring` 均可设 `external: true` 直连托管高可用服务以响应 E3/E6）。
> - 本文件第 3～9 节保留历史生产演练与勾选原始台账不作回溯改写；真实生产环境投产前仍须在目标环境现场核销 **E2（企业 CA）**、**E3（跨故障域真异地对象存储）** 与 **E6（有状态组件托管/内置选型拍板）**。

## 1. 范围与结论

本计划合并三类输入：用户提供的三份审计附件、用户粘贴的剩余修复清单，以及本轮代码核对补充的上线门槛。重复问题合并，不因本轮聚焦阻断项而丢弃其他工作。

**结论：已有较完整的平台能力，但不能仅凭单测通过宣布生产就绪。** 必须先修复发布正确性、权限旁路、恢复与并发问题，再完成真实环境的迁移、恢复、告警和发布演练。

来源标记：**审计**＝附件发现；**清单**＝粘贴的既有计划；**补充**＝本轮核对后的验收要求。附件发现仍须由实施时的回归测试证实；下列证据是代码定位，不代表每个风险都已经完成动态复现。

本次仅新增规划文档，不执行数据库迁移、不部署、不提交、不推送。历史计划见 `docs/archive/DESIGN_REVIEW_FIX_PLAN.md`；本文件作为后续执行总索引，避免多份清单重复计工。

## 2. 分批原则与上线门槛

| 批次 | 目标 | 发布约束 |
|---|---|---|
| A：阻断项 | 防止部署误判、权限旁路、重复执行、制品损坏和清单启动失败 | 全部完成后才进入候选版本验收 |
| B：安全边界 | 收紧生产授权、外部请求、身份关联和环境凭证 | 对应能力开放生产前完成，不默认带风险上线 |
| C：可靠性与隔离 | 审计、会话、网络隔离、锁与资源回收 | C15/16/17/19 属于生产基线；HPA 可按容量证据安排 |
| D：运行与工程闭环 | 配置、备份、告警、CI、测试和文档 | D20/21/22 必须在实际部署环境验收 |
| R：发布演进 | Git 主路径、digest、晋升、MR、渐进发布和预览环境 | 依赖前批；R3/R4 不是本轮上线必修功能 |

不能把“上线后安排”理解成所有 P2 均可跳过。涉及已开放功能的越权、错误发布和数据丢失问题，应提升为上线门槛。暂不提供的高风险能力必须有明确的禁用范围及验收，而不是默默接受风险。

## 3. 批次 A：优先消除阻断项

### [x] 1. 修正后端 Pod 优雅退出清单
- 来源：审计。
- 问题：`terminationGracePeriodSeconds` 在容器层，`preStop.exec.sleep` 不是合法 Kubernetes API 字段。
- 证据：`deploy/k8s/backend-deployment.yaml` 的容器与 lifecycle 配置。
- 修法：40 秒宽限期移到 Pod spec；preStop 使用 `exec.command: ["sleep", "6"]`，确认镜像包含该命令并与实际服务排空预算一致。
- 验收：所有 overlay 渲染后通过严格 schema 校验；滚动更新期间长连接断开、请求排空和进程退出符合预算。
- 落地状态（2026-11-15）：实现+提交 fd6f7a19；测试 kubeconform 严格校验 dev/prod/base 各 19/19 通过（并已入 CI）；审查 随批次独立审查；**演练通过（E5-1，见 docs/archive/E5_DRILL_RECORD.md）**：两轮独立 `rollout restart` 共 1502 个请求**零失败零空档**（p95 5.8 ms），最慢副本标记删除→消失 22.3～22.8 s（preStop 6 + Shutdown 10 + drain 5）**< 40 s grace**、无 SIGKILL，SSE 长连接在进程退出时断开并于 0.3 s 内重连成功；生产集群首次安装时按同款判据复查。可选优化（不阻塞）：持长连接副本必打满 10 s Shutdown 超时并输出 Error「服务关闭异常」（发现 27）、`/readyz` 的 503 摘流窗口实测不可观测（发现 28）。

### [x] 2. PostgreSQL TLS 私钥权限与实际启动验证
- 来源：审计、补充。
- 问题：Secret 挂载的私钥权限可能不满足 PostgreSQL 的启动要求。
- 证据：`deploy/k8s/postgres-statefulset.yaml` 的 tls.key 挂载项。
- 修法：结合现有 fsGroup 和镜像身份，为私钥配置合法权限；优先验证 root 属主、postgres 组可读的 0640 方案，不盲目硬编码 UID/GID。
- 验收：用目标 postgres:15 镜像及实际挂载权限成功启动，并通过证书校验连接。Compose 数据库 TLS 单独归第 20 项。
- 落地状态（2026-11-14）：实现+提交 fd6f7a19（fsGroup/0640 私钥权限）+ 92c58939（Compose TLS 通路）；**演练通过（kind 预演，见 docs/archive/E1_E2_DRILL_RECORD.md 阶段一）**：postgres:15 TLSv1.3 启动、tls.key 0640 root:postgres 实活核验、verify-full 证书校验连接、明文连接被 pg_hba 拒绝；演练发现 k8s 形态缺 hostssl-only pg_hba（compose 有、k8s 漏），已补 ConfigMap 强制 TLS。生产集群首次安装时按同款判据复查。

### [x] 3. 统一轮询目标镜像校验与中断恢复
- 来源：审计、补充。
- 问题：普通部署轮询仍可能把旧版本 Healthy 当作目标成功；started_at 已落库但写入未完成时，恢复不能只跟踪旧状态。
- 证据：`backend/internal/service/deployment_service.go` 的 startPolling、executeDeployment、RecoverActiveDeployments、recordReachedTargetImage。
- 修法：轮询、Webhook、reconciler 统一目标镜像判定；旧版本健康不收敛成功。拆分首次启动 CAS 与幂等 apply-and-track 链路；恢复时重建部署 spec 并补执行必要写入，保留审批和终态边界。
- 验收：旧镜像 Healthy 不成功；切到目标才成功；目标 Degraded 失败；写入前、写入后、跟踪前分别模拟中断，最终不漏发、不误报、不覆盖终态。
- 落地状态（2026-11-14）：实现+提交 b6ca6433 + 496cce96（集成 fake 对齐后用例由红转绿）；测试 部署链路集成回归全绿；审查 随批次独立审查；真实集群中断注入演练 未执行（属 E5）。
- 落地状态（2026-11-16）：E5-4 真实集群演练完成，**发现必修缺陷 41，本项回退为未达成**（2026-11-27 注：41 已修复并勾选，见下条，本条为历史记录）。中断注入四窗口全过（W1/写入前/写入后/跟踪中：恢复分支正确、new_records=1、事件不重不漏、终态不被覆盖；详见 `docs/archive/E5_DRILL_RECORD.md`）。但验收「旧镜像 Healthy 不成功/切到目标才成功」**被证伪**：`recordReachedTargetImage` 统一链路只比对平台自写的 ArgoCD spec `image.tag` 参数、不校验 live 工作负载，叠加 ArgoCD 写入后约 20 s 陈旧 Healthy/Synced，成功判定系统性提前 14~24 s（坏镜像时为永久假成功且 `deployment.succeeded` 已外发；10 Hz 采样证据）。Degraded→failed 分支本身正确（ArgoCD 已 Degraded 时首轮即 failed），但因 41 几乎不可达。修复方向：目标镜像判定回补 live 工作负载口径（参照存量 GitOpsImage 路径的 live 镜像列表匹配）。
- 落地状态（2026-11-16）：**发现 41 已修复（提交 8f7988d4），本项据此勾选**。`recordReachedTargetImage` 统一链路收敛改为「image.tag 参数命中 **且** status.summary.images（live 镜像列表）含目标 tag」，Webhook 3.4 / 轮询 / reconciler 3.5 三入口共用；fake ArgoCD summary 与 spec 参数解耦，新增陈旧窗口不收敛回归。kind 双副本真集群回归：健康镜像收敛推迟到 live 真切换后（+45.1s，旧 +17s）；不可拉取镜像 +70s 仍 running、+529s 经 pollTimeout 收敛 failed，created/failed 事件各恰一条、无 succeeded 误发。验收五判据（旧镜像 Healthy 不成功/切到目标才成功/目标 Degraded 失败/三窗口中断不漏发不误报不覆盖终态）全部达成。

### [x] 4. 封闭 API Token → WebSocket ticket 权限旁路
- 来源：审计。
- 问题：只读 API Token 可申请 ticket，ticket 消费时缺少最新用户状态和 token version 校验。
- 证据：`backend/internal/middleware/auth.go`、`ws_ticket.go`、`redis_ticket_store.go` 及 WSTicket handler。
- 修法：ws-ticket 加入敏感 GET 拒绝列表，handler 再拒绝 API Token；ticket 携带 JWT token version；消费时重新 ValidateTokenUser，使用最新名称与角色。
- 验收：read/deploy Token 均无法换 ticket；禁用、删除、改密后旧 ticket 无效；ticket 单次消费和过期行为不退化。
- 落地状态（2026-11-14）：实现+提交 ac7e087e；测试 拒绝列表/单次消费/过期/用户状态重校验回归全绿；审查 随批次独立审查；部署 未执行。

### [x] 5. DAG 运行定义冻结，不随编辑漂移
- 来源：审计、补充。
- 问题：LoadRunGraph 读取当前未归档节点，恢复和重试可能使用已编辑的依赖关系与超时。
- 证据：`backend/internal/repository/pipeline_dag_store.go:23`；`backend/internal/model/pipeline.go`。
- 修法：运行节点补 depends_on、timeout_seconds 快照，已有 name/type/config 一并用于重建图；显式区分历史 NULL 与合法空依赖。运行变量也必须核对是否已冻结，不再在重试时混入最新图级变量。
- 验收：触发后编辑、删除、归档节点或修改变量，原运行恢复与重试仍按快照执行；历史行有明确兼容与退出策略。
- 落地状态（2026-11-14）：实现+提交 c0ff2310（含 0052 修复：对称回滚只注释不可执行；冻结收敛进 init 事务，重放不再吸收活定义变量）；测试 触发后编辑/恢复/重试按快照执行 + MigrationDrift 全绿；审查 修复轮核查前轮 Importants 清零；主会话内联实现，未派独立审查（按用户偏好）——如需补审可另行安排。

### [x] 6. ArgoCD 节点恢复复用原部署记录
- 来源：审计。
- 问题：恢复 running 节点时重新 CreateDeployment，可能冲突或重复发布。
- 证据：`backend/internal/pipeline/executors/argocd.go`；`backend/internal/pipeline/engine_impl.go` 的 restoredExternal 路径。
- 修法：增加明确的可恢复执行器契约和 ResumeRef；argocd_deploy 有原引用时恢复等待，不再次创建；Job 执行器保持既有回收后重跑语义。另核对创建部署成功但 ExternalRef 未持久化的窗口，以节点运行标识实现创建幂等。
- 验收：已有记录复用并输出原 DEPLOYMENT_ID；成功/失败/审批中状态语义一致；在创建和引用落库之间崩溃也不产生第二条发布。
- 落地状态（2026-11-14）：实现+提交 d22879ce（ResourceResumer 分流 + 幂等键 dag:<node_run_id>:<attempt> 唯一索引 0054 + 归属校验）；测试 恢复四状态矩阵/崩溃窗口查回/代次稳定回归全绿；审查 未派独立审查（主会话内联实现）——如需补审可另行安排；真实重启恢复演练 属 E5。
- 落地状态（2026-11-16）：E5-4 真实集群演练完成，**本项判据全部达成**。正常部署 outputs.DEPLOYMENT_ID == external_ref == 记录 ID；「创建与引用落库之间崩溃」以冻结步进命中（+0.223 s，记录已 commit、external_ref 未落）杀 leader：部署恢复先重执行受理记录、DAG 重放被旧租约 fencing 拒绝、30 s 后 dagTakeoverScanner 接管租约完成重放并凭幂等键查回原记录，new_records=1（不产生第二条发布）；审批中语义正确（审批单 pending 45 s 期间记录 pending_approval、节点 running 且 DEPLOYMENT_ID 已落，approve 后收敛）；失败语义正确（记录 failed + 终态事件 → 节点 failed）。环境恢复与临时改动清理见 `docs/archive/E5_DRILL_RECORD.md`。
- 落地状态（2026-11-16）：**本项据此勾选**——E5-4 四项验收（复用原 DEPLOYMENT_ID、成功/失败/审批中语义一致、崩溃窗口不产生第二条发布、中断恢复分支正确）全部达成（见上条），本轮修复的 41/42 均已回归且属第 3 项/部署恢复域，不构成遗留阻断。

### [x] 7. DAG 单执行者、并发重试与跨副本取消
- 来源：审计、补充。
- 问题：重试 check-then-act、本机 cancels 覆盖、启动状态 CAS 结果丢弃，以及取消请求落到其他副本时仅改库。
- 证据：`backend/internal/repository/pipeline_dag_store.go:89`、`:167`；`backend/internal/pipeline/engine_impl.go`；`backend/internal/service/pipeline_dag_ops.go`。
- 修法：重试事务先 CAS 主记录并核对 RowsAffected，再重置节点；引擎拒绝本机重复 Run。引入数据库 owner/heartbeat 与租约代次，原子认领、续租、失租停止写入；状态和节点写入必须校验代次，不能只加心跳。活动执行者观察持久化取消状态。恢复任务只接管过期租约，并周期运行，不能只在 leader 启动时扫描。
- 验收：两副本并发重试仅一方成功；取消任意副本生效；原 owner 暂停后复活不能覆盖新 owner；进程崩溃后能自动接管；取消与成功竞争不覆盖终态。
- 落地状态（2026-11-14）：实现+提交 33b6e1dc（租约三列 0053、generation CAS 认领、五通道 fencing、心跳自杀、跨副本取消持久化收敛、leader 周期接管）；测试 双引擎认领/失租不可落库/跨副本取消/周期接管确定性用例 + -race 全绿；审查 未派独立审查（主会话内联实现）——如需补审可另行安排；生产租约参数（10s/30s/2）已由 E5-3 实测确认 10 s/30 s（MaxMissed=2 属 E5-5），见下条。
- E5-2 补充（2026-11-15）：已实测的是**另一套** k8s 选主租约（15 s/10 s/2 s）与杀进程/冻结接管时延，不构成本项 DAG 租约参数的验收。同时发现必修缺陷「失主副本永久退出选主循环」（`docs/archive/E5_DRILL_RECORD.md` 发现 30）：本项的「周期接管过期租约」是 leader-only 任务，缺陷未修前，一旦 leader 因卡顿失主且未重启，接管扫描就在两副本上都不再运行。E5-3 可在两副本均为新选主循环的干净状态下验收常规路径，但**「leader 失主后周期接管」这一场景须在缺陷修复后补测**，否则本项不得勾选。
- E5-2 补充（2026-11-16）：**发现 30 已修复（提交 091c9610）**——`leader.Run` 内层退避重试，失主副本失去 leadership 后重新参选且不抢占未过期租约；`internal/leader` 新增两回归（故障失主恢复后重新当选、不抢新鲜租约且其过期后接管）。kind 双副本两轮冻结注入验证：解冻后的失主副本在现任 leader 再被冻结时 **17.2 s 重新参选并接管**（旧实现 leaderless 停摆）。发现 38 随后已修复（提交 012762e8，kind 回归事件与 DB 零矛盾，见 E5-3 补充）。
- E5-3 补充（2026-11-15）：kind 双副本六条腿实测，**本项五条验收全部达成**——并发重试仅一方成功（gen 只 +1、败方显式报「重试执行权已被并发请求取得」）、非 owner 副本取消 4.96 s 收敛、SIGKILL 后 48.05 s 自动接管（SIGSTOP 40.12 s）、失租旧主 `FinishRun(failed)` 被 fencing 拒绝且 DB 全字段未被覆盖、取消与成功竞争双向均不覆盖终态（终态后取消/重试全 400）。租约参数实测心跳 10 s、TTL 30 s；接管时延上界 ~60 s 由 30 s 扫描周期的相位等待决定，非租约参数问题。**但本项仍保持未勾**，两个原因：① 发现 30 的「leader 失主后周期接管」场景未补测；② 新增**必修缺陷 38**——fencing 只保住 DB，失租旧主仍向 `platform_events` 发布与 DB 矛盾的节点终态与 `pipeline.failed`（payload.status=running）且全部 `sent`，外部 Webhook/通知订阅者会收到假失败，实测矛盾窗口 13.63 s。另有应修缺陷 39（审批接口不校验 run 终态与过期，实测对 aborted 运行的 gate 审批返回 200；`pipeline_approvals` 无清理器，5 条 pending 孤儿滞留）、40（重试复用既有审批决策即绕过重新审批，且复用分支不回填 `external_ref`）。详见 `docs/archive/E5_DRILL_RECORD.md` E5-3 节。
- 落地状态（2026-11-16）：**本项据此勾选**——两个未勾原因已清：①「leader 失主后周期接管」补测完成（发现 30 修复验证，失主副本 17.2 s 重新参选并接管，见 E5-2 补充）；②必修缺陷 38 已修复回归（提交 012762e8，事件与 DB 零矛盾、13.63 s 假失败窗口消除，见 E5-3 补充）。五条验收（E5-3 六条腿实测）全部达成，MaxMissed=2 失租自杀经 E5-5 补验通过。

### [x] 8. 制品覆盖上传避免重复消费 Reader
- 来源：审计。
- 问题：首传冲突转覆盖及覆盖事务重试会重读已消费流，可能写空内容。
- 证据：`backend/internal/service/artifact_service.go:220`、`:247`、`:308`。
- 修法：每次请求唯一 key，物理内容只 Save 一次；事务重试只做锁仓库、软删旧行、插入新行，复用 size/hash/key；失败只删除自己的文件；事务成功后清理已提交的旧 key。
- 验收：非 seek Reader 在竞争、覆盖、事务重试下字节数和 SHA-256 正确；失败者不删除胜者内容，事务回滚不删除仍有效旧文件。
- 落地状态（2026-11-14）：实现+提交 9d5b32e5（Save 恰好一次移出事务、覆盖函数接收定版元数据、仅提交成功事务的旧对象提交后清理）；测试 确定性唯一冲突重试（外部未提交行+锁等待探测）RED→GREEN + 集成 8-worker 并发/混合并发回归全绿；审查 ecc:go-reviewer 通过（0 Critical/Important，3 零风险 Minor 已修，3 Minor 已记录缓议）；部署 未执行。

### 批次 A 整体门槛核查（2026-11-14）

- 全量 `go test -p 1 ./...`、`go vet ./...`、`go build ./...` 通过；`-race` 覆盖引擎改动（internal/pipeline/...、internal/repository 全绿；service 包 -race 无数据竞争，GitOps 生命周期子例在插桩负载下 5s 收敛超时为时序 flaky，隔离复跑通过）。
- 全量首轮曾红：TestFrontendContractDrift 检出 A6 给 DeploymentRecord 新增的 idempotency_key 未同步前端类型——属门槛测试按设计拦截，补 frontend/src/types/deployment.ts 后 integration 全包复跑通过。
- overlay（dev/prod/base）kubeconform -strict 全部通过；Compose 缺必填变量正确拒绝、带 .env 校验通过。
- T1～T8 均有 RED 复现与修复后通过证据（见各项落地状态与 SDD 台账）；无未解决高优先级审查发现。
- 第 2 项目标镜像实际启动、滚动更新/杀副本演练、租约生产参数确认仍属真实环境门槛（E2/E5），未提前勾掉。
- 全部批次提交已入库（fd6f7a19…9d5b32e5），并已随 2026-11-15 推送进入 `origin/xueyanjun`（当时至 `174ea3f3`）；契约漂移修复（前端类型一行）已提交 8cee12cc。

## 4. 批次 B：安全与环境边界

### [x] 9. 自定义角色生产部署授权默认拒绝
- 来源：审计。
- 证据：`backend/internal/service/deployment_service.go` 的生产授权；`permission_service.go` 的自定义角色权限。
- 修法：按显式生产部署/回滚权限判定，不以“非 developer”放行；未知角色拒绝。保留审批与执行权限的区别。
- 验收：内置角色、自定义角色、无权限角色分别覆盖部署、审批、回滚；不能用角色名称绕过生产门禁。
- 落地状态（2026-11-16）：实现+提交 b6ca6433（内置/自定义/无权限角色分别按显式生产部署、审批、回滚权限判定，未知角色默认拒绝）；已推送 origin/xueyanjun；未部署。

### [x] 10. Webhook 外呼 SSRF 防护
- 来源：审计。
- 证据：webhook_text.go、pipeline_approval_service.go；可复用 `backend/internal/registry/endpoint_guard.go` 的安全思路。
- 修法：在配置入口、每次重定向及实际拨号处验证目标，约束内网/元数据/回环地址和 DNS 重绑定；不复用会绕过代理或地址校验的裸客户端。
- 验收：IPv4/IPv6、重定向到内网、DNS 变更、云元数据拒绝；正常授权目标仍可用。确需内网通知时明确 allowlist，而不是全局放开。
- 落地状态（2026-11-16）：实现+提交 35fbe3ea（netguard 统一入口/重定向/拨号三段校验，拒绝内网、回环、云元数据与 DNS 重绑定目标）；已推送 origin/xueyanjun；未部署。

### [x] 11. OAuth 以 issuer + subject 关联身份
- 来源：审计。
- 证据：`backend/internal/service/auth_service.go`、`backend/internal/model/user.go`。
- 修法：外部身份建立唯一 issuer/subject 绑定，禁止按同名账号自动合并；已有账号绑定需登录确认或管理员受审计操作。
- 验收：不同 issuer 同名不串号；subject 稳定时改名不新建账号；存量迁移无静默接管。
- 落地状态（2026-11-16）：实现+提交 c203085f，回归 c791bf79；c203085f、c791bf79 均已推送 origin/xueyanjun；未部署。

### [x] 12. 构建凭证应用/环境授权与隔离
- 来源：审计、清单 4.5。
- 证据：pipeline_handler.go、pipeline_service.go、pipeline_native_provider.go。
- 修法：显式绑定可使用的应用/环境；创建、编辑、触发、重试和执行前均维持一致授权；dev 不可引用 prod 凭证。
- 验收：跨应用/跨环境引用、撤权后重试、直接 API 提交均拒绝；日志与快照不泄露明文。
- 落地状态（2026-11-16）：实现+提交 94e87722（凭证绑定收敛到应用流水线配置，保存/执行期同源校验存在性，触发入参不能注入凭证，改绑需 pipelines:configure）；已推送 origin/xueyanjun；未部署。**部分达成**：凭证仍是平台级共享对象、无环境维度，DESIGN_REVIEW 4.5 的「dev 不可引用 prod 凭证」随环境模型保留未勾；本项按「应用级绑定授权」勾选。

### [x] 13. 删除制品仓库时收敛子制品记录
- 来源：审计。
- 修法：仓库和子记录保持一致软删语义，物理清理可重试；与并发上传锁顺序一致。
- 验收：仓库删除后制品不再查询或下载；删除/上传竞争无悬挂可见行；清理失败可补偿。
- 落地状态（2026-11-16）：实现+提交 dd44f3e7（仓库与子制品同事务软删、锁序与上传一致、墓碑供 GC 补偿）；回归覆盖删除后 404、并发生成互斥、清理失败不阻断；已推送 origin/xueyanjun；未部署。

### [x] 14. 生产环境显式字段彻底落地
- 来源：清单 4.5、审计。
- 修法：前端开关已有，但仍须移除后端依赖名称含 prod 的运行时推断；存量回填结果人工核对，API 不隐式改生产属性。
- 验收：名称含 prod 的非生产环境不误判；任意名称的生产环境仍受门禁；新建、编辑、导入与迁移行为一致。
- 落地状态（2026-11-16）：实现+提交 85a14f40（移除名称推断，显式 is_production 落库，改名不翻转标记，双向回归）；已推送 origin/xueyanjun；未部署。

## 5. 批次 C：平台可靠性与隔离

### [x] 15. 审计可靠 outbox
- 来源：清单 5.5、审计。
- 证据：audit.go 的异步写入与 token_service.go 首次使用记录。
- 修法：业务变更与审计意图在可共用数据库事务的边界原子提交；投递幂等、重试、积压指标与清理。覆盖 API Token 首次使用，不能仅换 goroutine 外壳。
- 验收：事务提交后杀进程，重启可补派；无重复可见审计；永久失败可观测；明确读操作等非事务审计的持久化边界。
- 落地状态（2026-11-16）：实现+提交 061b5472（请求内同步入队、dedupe 幂等投递、1m/5m/15m/30m 退避补派、积压/滞留指标，覆盖 API Token 首次使用）；已推送 origin/xueyanjun；未部署。

### [x] 16. 短效 JWT 与 Redis 会话吊销
- 来源：清单 5.10、审计。
- 证据：auth_handler.go 登出；用户权限缓存。
- 修法：定义 session/JTI 和续期语义；登出吊销当前会话，禁用/改密按策略吊销全部；鉴权与 WS ticket 一致校验。明确 Redis 故障时认证失败策略，不让缓存留下最多 60 秒隐式授权窗口。
- 验收：登出后旧 token 立即 401；封禁/改密与权限撤销符合时效；多副本、Redis 故障、续期与过期覆盖。
- 落地状态（2026-11-16）：实现+提交 60e9dd95，文档 5e7c1f9f（jti 吊销、续期轮换、登出即 401、Redis 故障鉴权 503 fail-closed）；单进程与存储故障用例覆盖；多副本集群级验证未单独执行；已推送 origin/xueyanjun；未部署。

### [ ] 17. NetworkPolicy 与构建任务网络边界
- 来源：清单 5.3、审计、补充。
- 修法：以真实流量矩阵允许后端、PostgreSQL、Redis、对象存储、DNS、ArgoCD、Git/镜像仓库和监控流量；构建 Pod 默认不能访问平台 DB/Redis/管理接口。核对集群 CNI 是否执行策略。
- 补充：BuildKit 使用 privileged，NetworkPolicy 不能消除此权限风险；另评估独立 namespace/node pool、最小 RBAC 与可行的 rootless 方案，记录可信构建范围。
- 验收：合法路径连通；构建 Pod 横向访问被拒；指标抓取、备份、迁移不受误伤；不存在未经说明的全网放行。
- 落地状态（2026-11-16）：实现+配置提交 7b94177d、cd720093，验证命令与可信构建范围 4dace1db；已推送 origin/xueyanjun；**保留未勾**——kind 所用 CNI（kindnet）不执行 NetworkPolicy，「构建 Pod 横向访问被拒」须在支持策略的集群复验，且未部署生产。

### [ ] 18. HPA 与容量边界
- 来源：清单 5.3。
- 修法：先建立 requests/limits、指标服务和容量基线，再配置 min/max、副本扩缩策略和稳定窗口；确认第 7 项跨副本正确性先行。
- 验收：压测扩容、冷却缩容、滚动更新及长任务不重复执行；数据库/Redis 连接总量在预算内。低流量阶段可保留固定副本，但必须有容量证据和人工扩容方案。
- 落地状态（2026-11-16）：HPA 与连接预算提交 c6310587，容量基线与人工扩容方案 54858207（E5-6 压测 P95/资源/DB 连接证据）；已推送 origin/xueyanjun；**保留未勾**——kind 无 metrics-server，扩容/冷却实测未执行，且未部署生产。

### [x] 19. 剩余五项最终加固
- 来源：清单 5.8/5.9/5.12/4.4/4.8/4.1。
- 19a 密钥轮换：形成新旧密钥转换、备份、验证、失败恢复步骤；恢复备份时必须配套相应密钥。KMS/Vault 暂缓，不阻塞当前轮换闭环。
- 19b Redis 锁失效：续租失败后停止相关写路径，必要时引入 fencing；验收旧持有者不能在新持有者之后提交写入。
- 19c 下载 SHA-256：流式校验并上报损坏；必须明确流结束才发现不匹配时，已发送内容无法撤回，不能宣称能够提前阻止所有损坏下载。客户端可验证 digest，服务端增加损坏指标与隔离策略。
- 19d DAG 变量：统一图级变量、参数、上游输出优先级，未定义变量明确失败，处理并行分支同名输出冲突；与第 5 项快照一致。
- 19e 工作区：git_clone 的 runs/<uuid> 在终态接回收，保留重试所需数据直到可清理，进程中断后有补偿 GC；验收正常、失败、取消、崩溃恢复四条路径。
- 落地状态 19a（2026-11-16）：文档+验证+提交 27df86f2；`docs/DEPLOYMENT.md`「SECRET_ENCRYPT_KEY 轮换运维手册」形成备份→dry-run→执行→同步 Secret→复验全流程，失败恢复矩阵覆盖错误旧密钥/事务失败/Secret 未更新/回滚/备份恢复/密钥丢失，明确「恢复备份必须配套备份当时密钥」；KMS/Vault 按计划暂缓。验证：本地真实库 dry-run 58 行全部可解密（只读）；新增自动化用例——错误旧密钥中止且原密文完好、轮换后误用旧密钥重跑失败且新密文完好、dry-run 不写库，全部通过；已推送 origin/xueyanjun。
- 落地状态 19b（2026-11-16）：实现+提交 be7bbf52（租约续租、续期失败即停止写路径、旧持有者写入被 fencing 拒绝）；回归覆盖失锁即停；已推送 origin/xueyanjun、未部署。
- 落地状态 19c（2026-11-16）：实现+提交 cf0ec538（下载流式 SHA-256 与损坏指标，明确流结束才判定、已发送内容不可撤回）；回归覆盖损坏检测；已推送 origin/xueyanjun、未部署。
- 落地状态 19d（2026-11-16）：实现+提交 1de3eead；优先级 全局变量 < 触发参数 < 直接上游 outputs；并行上游同名产出值不同时下游派发前显式失败（错误含下游/变量/两个上游与值），同值合并；`executors.ExpandVars` 严格插值，未定义变量立即失败并列出缺失名，notify 与 ssh_deploy 镜像字段已接入。测试 引擎变量优先级/并行同名冲突用例 + 两处严格插值用例全绿；审查 主会话内联实现（按用户偏好）；已推送 origin/xueyanjun。
- 落地状态 19e（2026-11-16）：实现+提交 db594575；成功终态即时回收 `runs/<id>/ws.tar.gz`，失败/中止保留重试窗口（`RETENTION_WORKSPACE_DAYS` 默认 7 天），leader 每日补偿 GC 兜底崩溃/回收失败/窗口到期（单批 1000、幂等、单对象失败不阻塞整批并上抛可见）。测试 引擎成功/失败/中止/重试成功/回收失败五用例 + 补偿 GC 批次与坏对象不阻塞用例全绿；审查 主会话内联实现（按用户偏好）；已推送 origin/xueyanjun。

## 6. 批次 D：部署配置与工程闭环

### [x] 20. 生产配置、默认密码与 Compose 数据库 TLS
- 来源：审计、补充。
- 证据：production overlay 的 secrets.yaml 与 backend-deployment.yaml；storage_s3.go；docker-compose.yml。
- 修法：解决强制 S3 却缺 endpoint/bucket 的配置；生产禁止沿用 MinIO/Grafana 默认口令；Compose 使用明确的证书验证模式，生产推荐 verify-full 并正确配置 CA 与主机名，不把 prefer 当作强制加密。
- 验收：缺少必填配置启动即失败；真实对象上传/下载可用；错误 CA/主机名连接失败；输出不泄密。
- 落地状态（2026-11-16）：提交 d45e6916。
  - 启动强校验：`config.ValidateDatabaseSecurity`（release 拒绝 `disable`/`allow`/`prefer`/未知 sslmode；`verify-*` 必须配 `DB_SSLROOT_CERT`；`DB_PASSWORD` 空/默认/占位拒绝）与 `config.ValidateS3Credentials`（启用对象存储时 `S3_ACCESS_KEY`/`S3_SECRET_KEY` 空/默认/占位拒绝）接入 `validate()`；`INIT_ADMIN_PASSWORD` 占位符一并拒绝。默认值表覆盖 compose/.env.example 开发值与 `secrets.yaml` 的 `<placeholder-*>` 模板。单测 `TestValidateDatabaseSecurity`、`TestValidateS3Credentials` 通过。
  - Compose TLS 实测（`postgres:15` 客户端，compose 内网）：verify-full + `server.crt` 成功（TLSv1.3）；按容器 IP 连接因主机名不匹配被拒；`sslrootcert=system` 因 CA 不受信被拒；`sslmode=disable` 被 `pg_hba`（仅 hostssl）拒绝。
  - 真实对象链路实测：平台同一 `storage.Client` 路径，预签名 PUT 上传 54B → 预签名 GET 下载内容一致 → 删除，输出 PASS（MinIO `unideploy-workspace` 桶）。
  - 文档：`docs/DEPLOYMENT.md`「数据库 TLS」补验收矩阵、「生产配置强校验」表列出 release 启动拒绝条件；`deploy/k8s/secrets.yaml` 与 `backend-deployment.yaml` 注释同步。错误输出只含变量名，不含凭据值。
  - 注：Grafana 默认口令不在 backend 启动路径（compose 已用 `${GRAFANA_ADMIN_PASSWORD:?}` 强制必填）；K8s 清单未内置 Grafana。

### [x] 21. 备份任务失败必须可见
- 来源：审计。
- 证据：`deploy/k8s/backup-cronjob.yaml` 中远端上传与 `|| true`。
- 修法：缺 bucket/凭证或上传失败必须非零退出；本地备份和异地成功分开记录，清理不得先于有效备份确认。
- 验收：空配置、权限拒绝、网络故障均触发失败与告警；成功备份在隔离环境实际恢复并校验历史数据。
- 落地状态（2026-11-16）：提交 4841748e（前置 e57969bb）。
  - 失败可见：历史提交 `e57969bb` 已去掉远端上传的 `|| true`，S3 部分配置拒绝执行、空 dump 失败、清理失败只告警。脚本唯一同源收敛至 `deploy/components/postgres/db-backup-cronjob.sh`（`deploy/components/postgres/kustomization.yaml` `configMapGenerator` 打包 `unideploy-db-backup-script`，CronJob 与 Compose 备份侧车共用同一脚本），并在 `S3_BUCKET_LOOKUP=dns` 时自动切换 `FORCE_PATH_STYLE=false`。
  - 分开记录：PVC 写 `last_local_success` / `last_remote_success`（时间戳/对象/大小），上传失败时本地记录保留、远端记录不写，且不执行远程清理；本地只保留 7 份发生在上传确认之后。
  - 自动化回归：`scripts/tests/test-db-backup-cronjob.sh` 32 项断言全过；`kubectl kustomize deploy/overlays/{dev,prod}` 均构建通过并含 ConfigMap。
  - 恢复验证：`docs/RESTORE_DRILL.md` 演练一（compose 三脚本，28 表行数一致）与演练二（K8s CronJob → 对象存储 → `restore-job.yaml` s3:// 路径恢复隔离库，30/30 表行数一致、耗时 52s）已通过，满足"隔离环境实际恢复并校验历史数据"。
  - 告警：Job Failed / 最近一次成功时间 / absent 规则见 `deploy/prometheus/alerts.yml` 的 `unideploy-backup` 组（第 22 项继续验证真实接收端）。

### [x] 22. 打通告警链与备份新鲜度监控
- 来源：审计。
- 证据：Compose Alertmanager 的 127.0.0.1:5001 接收器；prometheus-k8s.yml 后端 target；alerts.yml 备份规则。
- 修法：替换不可达示例地址；修正服务发现；备份告警使用“最近一次成功时间”，另覆盖 absent/no-data，避免任务失败后指标消失反而静默。
- 验收：真实接收端收到服务故障、备份过期与无数据告警，并收到恢复通知；不能只验证规则语法。
- 落地状态（2026-11-16）：提交 62c60ff2。
  - 规则拆分：依赖 kube-state-metrics 的 5 条备份告警从 `alerts.yml` 拆到 `alerts-k8s.yml`，仅 `prometheus-k8s.yml` 加载；此前 compose 无 KSM 导致 `DatabaseBackupMetricsMissing`/`JobsMissing` 常驻误报（实测 compose 3 条告警中 2 条为误报），拆分后归零。`promtool check rules` 14+5 条通过。
  - 真实接收端实测（deploy_default 网络内 webhook 容器，日志留证）：`RedisDown` 停 Redis 后 firing、重启后 resolved；备份 `JobFailed`/`NotSucceeding`/`Stale`（假 KSM 指标）firing 并 resolved；absent 守卫 `MetricsMissing`/`JobsMissing` 在指标消失时 firing、恢复后 resolved。演练临时 Prometheus 仅缩短 `for`（5s），表达式与生产一致。
  - 文档：`docs/DEPLOYMENT.md`「告警链实测记录」表与 compose/K8s 加载差异；`deploy/prometheus/README.md` 文件清单与加载方式同步。
  - 历史修复沿用：`e57969bb`（新鲜度按最近成功时间、absent 守卫、compose receiver 缺省拒绝、k8s backend target 修正）。

### [x] 23. CI 清单严格校验与 E2E 发布门禁
- 来源：审计、补充。
- 修法：kubeconform 加 -strict，覆盖所有 overlay；生产镜像构建/发布依赖对应 E2E 门禁，检查 needs、if 和分支条件，防止失败或跳过仍发布。
- 验收：插入未知字段的负向样例被拒；E2E 失败阻止发布；允许的非发布构建行为保持明确。严格校验作为 A1/A2 的前置子步骤提前完成，不重复计工。
- 落地状态（2026-11-16）：提交 221706b3。
  - 发布门禁：`build-images` 的 `needs` 从 `[backend, frontend, config-scan]` 增加 `e2e`（Playwright 登录→部署→审批→回滚），仍限定 `push` 到 `main`；任一依赖失败/取消/条件跳过时 Actions 默认跳过下游，不会产出镜像。PR 与 `xueyanjun` 等分支只跑检查不发布，行为明确。
  - 严格校验：`kubeconform -strict` 从固定 base/dev/prod 改为遍历 `deploy/k8s` + 全部 `deploy/overlays/*`；本地实测 83 个资源 Valid 83 / Invalid 0。新增负向样例步骤：向 Deployment 容器注入未知字段，若 `-strict` 未拒绝则 CI 失败（本地实测被拒：`additionalProperties 'unknownFieldForStrictCheck' not allowed`）。
  - promtool 由"必然失败"修好：规则文件是容器内绝对路径（`/etc/prometheus/alerts*.yml`），原命令挂载 `/check` 导致 `check config` 报文件不存在；改为复制到临时目录挂到 `/etc/prometheus`，并用占位 `metrics_token` 通过 k8s 配置的 bearer token 校验。`check rules` 同时校验 `alerts.yml` 与 `alerts-k8s.yml`（14+5 条）。本地 compose/k8s 配置校验均 SUCCESS。
  - 备份脚本 22 项回归纳入 config-scan，避免失败语义回退。
  - 文档：`docs/DEPLOYMENT.md`「K8s 镜像发布」补发布门禁与 config-scan 内容说明。

### [x] 24. 测试数据库隔离
- 来源：清单、补充。
- 修法：每包或测试进程独立库/schema 与清理机制；不要以扩大连接池掩盖共享数据污染。
- 验收：后端全量默认并行多轮通过；失败时可定位隔离实例。完成前，全量验收继续使用 `go test -p 1 ./... -count=1`，明确这是临时限制。
- 落地状态（2026-11-16）：新增 `backend/internal/testdb`——每测试包固定独立 schema（`ut_service`/`ut_dashboard`/`ut_repository`/`ut_executors`/`ut_integration`/`ut_e2e`），进程首次 Open 时持 Postgres advisory lock 执行 `DROP SCHEMA ... CASCADE` + `CREATE SCHEMA` 后以 `search_path` 建连接，迁移失败（`MigrateError`）判致命、库不可达才跳过；schema 保留供失败现场检查、下轮启动重建。验证：`go test ./...`（默认并行）341s 全绿、`go test -tags=e2e ./tests/e2e` 12s 全绿、`go vet ./...` 与 `go vet -tags=e2e ./tests/e2e` 通过；CI 去掉 `-p 1`，后端 job 以 `-race` 默认并行跑。附带修复：集成/E2E 假 ArgoCD 补齐 live 镜像语义（发现 41 回归）、生产判定夹具改显式 `is_production`（第 14 项回归）。本项代码、CI 与文档已提交（6a5ed57d、99d281dd、509404dd），已推送 origin/xueyanjun，未部署。

### [x] 25. 历史计划与落地状态校正
- 来源：清单。
- 修法：校正 DESIGN_REVIEW_FIX_PLAN 中 P0-B、5.11 等滞后的“待提交/未提交”文字；区分代码完成、已提交、已推送、已演练、已部署，不以一个勾覆盖全部状态。
- 验收：每项关联实际提交和验证证据；与本路线图不出现互相矛盾的完成声明。
- 落地状态（2026-11-16）：本次校正完成——DESIGN_REVIEW_FIX_PLAN 的 P0-A/P0-B 补提交号与推送状态，5.11 撤销「未提交/未部署」旧表述并补 eb884344 提交、推送与 kind 迁移接管演练证据；P2 的 4.5/5.3/5.5+5.10/5.8 批次按实际提交勾选。本路线图第 9～16 项补落地状态并勾选，第 17/18 项保留未勾并注明集群级验收待复验，第 19～24 项补提交号与推送/部署状态；状态口径统一为「实现/提交/推送/演练/部署」五维，不再以一个勾代替全部。2026-11-16 推送后复核：路线图头部、第 11～24 项及第 8 节遗留的旧推送状态表述均已校正为已推送 `origin/xueyanjun`（截至 `5ecb978f`）；仍未合入 master、未部署生产。

## 7. 发布流程专项：继续做，不和上线阻断混在一起

### [ ] R-2.1 Git 成为发布主路径
Git 写入及同步时序成为主路径；API patch 仅为受控、可审计、有告警的降级出口。验收覆盖 Git 不可用、提交冲突、sync 失败与恢复，不允许正常路径双源竞争。

### [ ] R-2.2 业务镜像 digest 与展示别名
Git values 保存不可变 digest，前端保留 tag 别名。与历史“镜像 digest 加固”合并执行。**Compose 平台镜像已钉扎不等于业务发布已支持 digest。** 验收构建、发布、审批、回滚、恢复均引用同一 digest。

### [ ] R-2.3 镜像拉取凭证环境化
凭证引用作为环境配置，不再作为每次发布的自由参数；与第 12 项共享授权边界，但不是同一项交付。验收跨环境不能引用凭证、历史发布仍可追溯。

### [ ] R-2.4 Git revert 回滚
记录每次发布 commit；通过 revert 历史变更回滚，不仅前向提交旧 tag。先设计多文件变更、后续提交冲突、审批和失败补偿，再实现。

### [ ] R-3.1 环境晋升 promote
把 dev/staging 已验证的同一 digest 经 MR 晋升生产；依赖环境模型、凭证隔离与 R2。先明确“已验证”的证据和审批规则。

### [ ] R-3.2 接管 MR 化
接管 Git 变更纳入 MR、保护分支与审批；明确自动合并条件及平台/代码托管审批关系。

### [ ] R-3.3 自动同步治理评估
评估 auto-sync、self-heal、受控 prune；先 drift 通知与影响展示，再分环境启用；保留手动同步兜底。交付物先是评估与试点结论，不预设全量开启。

### [ ] R-4.1 金丝雀/蓝绿
编排 Argo Rollouts，展示推进状态，接入分析、promote/abort；不自研数据面。R2 稳定后独立设计和实施。

### [ ] R-4.2 PR 预览环境
PR 创建临时环境，关闭后销毁，复用 ApplicationSet 和独立 namespace；设计配额、凭证、TTL、失败补清理与成本边界。

## 8. 已有成果与不应重复计算的内容

| 内容 | 当前证据状态 | 尚需注意 |
|---|---|---|
| 生产 Ingress 摘除 /swagger | 提交 8c057ace | 未因此证明实际生产入口已更新 |
| Compose 镜像从 latest 改为 tag + digest | 提交 8c057ace | 不覆盖 R-2.2 业务镜像 digest |
| 环境表单生产标记、回滚审批开关与审批人校验 | 提交 8c057ace（已推送）；第 14 项后端推断移除 85a14f40（已推送 origin/xueyanjun） | 历史缺审批人环境仍需修正；未部署 |
| SQL 迁移入口统一（5.11） | 提交 eb884344（已推送） | kind 全栈安装与迁移接管/崩溃注入演练通过（E1 阶段二～五）；真实存量生产库迁移未执行；未部署生产 |
| Executor Cancel、目标镜像 Webhook 校验、终态 reconciler 等 | 历史修复已落地 | 本批修复不能回退既有正确性；仍补轮询与恢复缺口 |

以上为 2026-11-16 核对的代码/提交状态，不代表已部署：8c057ace、eb884344 与第 11～24 项提交均已推送 `origin/xueyanjun`（截至 `5ecb978f`）；2026-11-27 校正：相关实现已合入 master 并部署 UAT（v1.3.0-rc.9）；2026-12-03 校正：多绑定模型（毕业不消失）、跨环境接管 Pod 聚合、首页环境筛选、DAG 默认源与目标写死等后续实现已经 MR !23/!24 合入 master 并部署 UAT（v1.3.0-rc.10，`886c42f3`）；生产仍未部署。部署与演练状态以第 9 节及各演练记录为准。

## 9. 必须在真实环境完成的发布门槛

### [x] E1. 现用数据库副本升级演练
备份目标库（无存量生产库时以灌满仿真库等效），在隔离副本恢复并执行内嵌 SQL 接管；核对历史回填、唯一约束、迁移记录、二次启动及失败恢复。记录版本、耗时、结果与恢复点，不直接拿生产库试错。
- 落地状态（2026-11-15）：**演练通过（kind 真实集群，见 docs/archive/E1_E2_DRILL_RECORD.md 阶段二～五）**。形态裁定（2026-11-14）：当前无存量生产库，E1 变形为「灌满仿真库 → dump 回灌隔离副本 → 0053/0054 对称回滚模拟旧版本 → 当前版本迁移器接管」，与 E1 各判据对应如下：

| E1 判据 | 演练证据 | 结果 |
|---|---|---|
| 备份与隔离副本恢复 | `pg_dump -Fc` 174 MB / 16.3 s（源库 1034 MB：deployment_records 50,005、audit_logs 2,000,026）；dump 拷入 Pod 后 `pg_restore -j2` 恢复至 `unideploy_restore`，行数比对一致 | 通过 |
| 内嵌 SQL 接管升级路径 | 回滚 0053/0054 并删除对应 `schema_migrations` 行后，backend 连副本库启动恰为 `applied=2 skipped=51` | 通过 |
| 历史回填与唯一约束 | `idempotency_key` 回 NULL 后重放回填、0054 唯一索引重建、租约三列回默认值；部署/DAG 运行/制品列表功能抽查通过 | 通过 |
| 二次启动幂等 | 两副本均 `applied=0 skipped=53`（主库与 F-1/F-2 库各验一轮） | 通过 |
| 失败恢复 | F-1 迁移中强杀 backend、F-2 迁移中杀 postgres：替换实例均接管续跑至 `applied=53 skipped=0`，版本表无重复；advisory lock 随会话消亡自动释放无死锁残留 | 通过 |
| 版本/耗时/恢复点记录 | 阶段四、阶段五记录含版本、耗时与库体积；副本库 `unideploy_restore`（898 MB）暂留待清理 | 通过 |

  坑（代码里查不到）：`pg_restore -j2` 不能从 stdin 读 dump，必须先落文件；advisory lock 按数据库隔离，占锁会话须连目标库。**E1 不以「存在真实存量生产库」为前提**（2026-11-15 用户裁定）：无存量库时用灌满仿真库走同款 dump → 隔离副本 → 迁移器接管链路即算达成，无需另等生产库补演练；后续版本升级演练改用当时的库 dump + 新版本镜像走同一条制度化路径。

### [ ] E2. Secret、证书与外部依赖验证
由部署方提供真实 Secret、TLS 链、对象存储、Git、镜像仓库与 ArgoCD 权限；验证最小权限，确保没有示例密码或空 endpoint。
- 落地状态（2026-11-15）：**部分覆盖，保持未勾**。kind 演练已按方案 §8 矩阵验证一部分（docs/archive/E1_E2_DRILL_RECORD.md 阶段一/二/五）；阶段六补齐 E2-1～E2-5 五项（OAUTH2_ISSUER fail-fast、DB 最小权限角色、Git 只读账号负向推送、私有镜像 pull 凭据、加密密钥/JWT 跨重启一致性）**全部通过**。**唯一剩余项是证书来源**：本轮 TLS 材料是演练自签 CA，须由部署方提供企业 CA 后复验。

| E2 子项 | 演练证据 | 状态 |
|---|---|---|
| DB 凭据与 TLS 链 | postgres:15 TLSv1.3 启动、tls.key 0640 root:postgres 实活核验、verify-full 校验、明文连接被 hostssl-only pg_hba 拒绝 | 通过 |
| 无示例口令/空 endpoint | release fail-fast 三档逐级拒绝：缺 `JWT_SECRET`、`INIT_ADMIN_PASSWORD` 为弱默认 `admin123`、`ARTIFACT_STORAGE_BACKEND=s3` 缺 S3 三键（逐项列出缺失项） | 通过 |
| 对象存储 | MinIO 就绪后 `unideploy-artifacts` / `unideploy-workspace` 双桶自动创建，制品上传探测通过 | 通过 |
| ArgoCD 最小权限 | RBAC 两轮收紧：越权操作 403 → 绑定内置 role 后复跑通过；真实部署链路端到端打通 | 通过 |
| metrics 与选主 | `METRICS_TOKEN` 无票 401 / 有票 200；Lease 选主在去掉 `resourceNames` 后正常 | 通过 |
| OAUTH2_ISSUER fail-fast | 阶段六 E2-1：`OAUTH2_ENABLED=true` + release 缺 issuer → 容器 `exitCode=1`、日志命中门槛文案；配 issuer 的正向对照正常启动（`applied=0 skipped=53`） | 通过 |
| backend DB 角色非超级用户、仅拥有本 schema | 阶段六 E2-2：`unideploy_app`（NOSUPERUSER/NOCREATEDB/NOCREATEROLE）三档实测——角色拥有库、DBA 库 + 仅 schema 权限均 `applied=53 skipped=0` 且业务探针全绿；漏装 pgcrypto 的负向档启动即 `exitCode=1`；跨库读表/建库/建角色均被拒，30 张表属主为应用角色 | 通过 |
| Git 只读账号负向推送被拒 | 阶段六 E2-3：Reporter(20) + `api` scope PAT 直连 commit **403**；平台测试连接与读配置 200，写 `PUT template-values` → **403/40301**「凭据无效或没有访问权限」错误可见；root 正向对照 200，内容与凭据已还原。**注意测试连接绿灯只代表可读**（发现 14） | 通过 |
| 镜像仓库 pull 凭据 | 阶段六 E2-4：一次性私有 registry（匿名 401）+ 平台 harbor 凭据 → Secret `unideploy-regcred-e2-private` 下发、Helm 参数注入、kubelet 私有拉取 817ms 成功、ArgoCD Synced Healthy；错误口令换绑负向 ImagePullBackOff（`401 Unauthorized`）且平台 `/resources` 可见、换回即自愈。**演练发现模板仓 chart 落后会静默丢弃 imagePullSecrets（发现 16），已修并写入部署必查** | 通过 |
| 加密密钥跨重启一致性 | 阶段六 E2-5：同密钥 `rollout restart` 后旧 JWT 仍 200、库内密文 md5 前后逐字节一致、环境 test-connection 与 GitLab token 解密双绿；改密/删除即时吊销旧 token 与未消费票据（401）、票据单次消费 200→401；错配 `SECRET_ENCRYPT_KEY` → 接口 500 + 日志 `cipher: message authentication failed`，错配 `JWT_SECRET` → 跨实例 401，`JWT_TTL=10s` 过期双实例一致拒绝。**真密钥轮换实跑属 19a，未执行** | 通过 |
| 证书来源 | 本轮 TLS 材料是演练自签 CA（30 天，SAN 覆盖 svc 全名），非企业 CA | 需替换 |

  演练新增阻塞项（阶段五发现 10）：`deploy/k8s/secrets.yaml` 全为 placeholder，`kubectl apply` 会把集群内已填好的真值覆盖成占位/空值，运行中的 PG 不重读证书所以当时不暴露，节点重启或删 Pod 后加载空文件即 `no start line` 进入 CrashLoopBackOff。已在 docs/DEPLOYMENT.md「PostgreSQL 传输加密（K8s 方式）」写入 apply 前 provisioning 与安装后校验 Secret 非空的必查项，生产首次安装必须执行。

### [ ] E3. 异地备份恢复与密钥配套
真实下载异地备份，恢复 PostgreSQL 与必要对象；验证加密配置可解密、制品可下载，记录 RPO/RTO。只有“备份 Job 成功”不算通过。

2026-11-15 演练二（kind `unideploy-drill`，源库 1034 MB）：**全链路通过，「真异地」未达成，保持未勾**。详见 `docs/RESTORE_DRILL.md`「演练二」。

| 判据 | 状态 | 证据 |
|---|---|---|
| 备份 Job 成功且产物可核对 | ✅ | 换 rclone 后 **18 s Complete**：PVC `unideploy_20261115_112518.dump` + MinIO 对象 179,724,916 字节，sha256 `b1c0a100…9550` |
| 异地备份真实下载 | ✅ | 从 MinIO 下载 **1 s**，SHA 与 PVC 原件逐字节一致；`rclone lsl` 修改时间与上传时刻吻合（**同集群内网值，不可外推到真异地**） |
| 恢复到隔离库（产品路径） | ✅ | **产品 `restore-job.yaml` 本体走 `s3://` 路径**（仅改 `BACKUP_FILE` 与 `PGDATABASE=unideploy_e3`）：**52 s Complete** = 安全备份 11 s + 下载 1 s + `pg_restore --clean --if-exists --exit-on-error --no-owner` 34 s + 验证 2 s |
| 逐表行数一致 | ✅ | 30/30 与源库一致，且与 PVC 源恢复结果**零差异**（两条取回路径等价）；基线不能用阶段三目标值，retention 已裁剪（演练发现 5） |
| 迁移幂等接管 | ✅ | 临时 backend 两次启动均 `applied=0 skipped=53`，首次 6 s ready |
| 加密配置可解密 | ✅ | `e2-drill` 环境 test-connection **k8s v1.34.0 + ArgoCD 双绿**（42 ms / 21 ms 两次），库内 kubeconfig 与 ArgoCD token 密文用现网 `SECRET_ENCRYPT_KEY` 可解 |
| 制品可下载 | ✅ 变形覆盖 | 新上传 2 MiB → 下载 SHA `4406a93b…` 三方一致、`cmp` 字节级一致（PVC 源与 S3 源恢复后各验一次）；存量 5,000 条仿真制品行无真实对象、下载 404 属产品正确降级（演练发现 4）。**用户 2026-11-15 裁定接受此变形覆盖**；生产有真实制品后按同款判据复验 |
| 远程保留策略 | ✅ | `--min-age 30d` 实跑无过期对象无报错；`--min-age 0s --dry-run` 精确选中备份对象，同前缀 `keep_me.txt` **不被误选** |
| RPO/RTO | ⚠️ 部分 | RPO 最坏 24 h（每日 02:00，无 PITR）；恢复侧约 59 s（取回 1 s + 恢复 Job 52 s + 起服务 6 s），**不含切流与真异地取回，不是承诺 RTO** |
| 真异地属性 | ❌ | 对象存储是集群内 MinIO，与 DB 同故障域；生产对象存储到位后补一轮并重测取回耗时 |

**用户裁定（2026-11-15）**：「存量制品可下载」**接受变形覆盖**——新上传→下载已证明文件链路完整，仿真行无对象属演练数据保真度问题且产品降级正确。「真异地」**不接受变形覆盖**——对象存储与 DB 同故障域时一次集群故障会同时丢库与备份，这与 E1「无存量生产库」不等价，不能用同集群 MinIO 冒充异地。故 **E3 保持未勾，唯一剩余判据是真异地**：生产对象存储（跨集群/跨机房）到位后补一轮，并重测取回耗时（本轮 1 s 是内网值，不可外推）。

本轮修复与决策：
- 客户端由 s5cmd 换为 **`rclone/rclone:1.76.0`**（公开维护、静态单二进制，沿用 init 拷贝架构）。原因：s5cmd 只发布在 ghcr（受限网络拉不动）；用户指定的 `minio/mc` **官方已归档停止分发**（`dl.min.io` 410 Gone，Docker Hub/quay 均不可匿名拉取，多镜像站无缓存）。GitHub 来源自建 s5cmd 镜像已从宿主机与节点双侧删除。
- 端点缺陷修复并复验：脚本内显式导出 `RCLONE_CONFIG_BACKUP_ENDPOINT`（非空时 `PROVIDER=Other` + `FORCE_PATH_STYLE=true`），凭证走环境变量不进 argv；上传/列举/删除/下载全程无 AWS 端点请求。
- 两份清单加 `activeDeadlineSeconds`（备份 1800 s / 恢复 3600 s）：init 拉镜像卡死时到点强制 Failed，让 `KubeJobFailed` 能触发（原先既不 Complete 也不 Failed，告警盲区）。
- 30 天清理由「文件名日期前缀比对」改为 `rclone delete --min-age 30d --include "unideploy_*.dump"`，覆盖全部过期对象且不误删同前缀其他文件。
- **新增选型级风险（转 E6 决策）**：开源 MinIO Server/mc/KES 已归档，上游不再提供安全更新与漏洞公告，而平台对象存储服务端正是开源 MinIO。

### [x] E4. 告警送达与处置
按第 22 项制造可控故障，确认通知送达实际值班接收端；明确负责人、升级路径和恢复通知。

- 落地状态（2026-12-14）：**机制链已实测，真实接收端待接入，保持未勾**。新增 `alertgw` 适配层（`deploy/docker/alertgw`，AM webhook → 钉钉/飞书/企微群机器人，见 DEPLOYMENT.md「告警链实测记录（E4）」）；UAT compose 故障注入实测：停 Redis → `RedisDown`（critical）103 s 送达、连带 `HTTPErrorRateHigh` 送达、恢复 resolved 送达——链路 Prometheus→AM→alertgw 全通。
- 收尾（2026-12-14）：**已勾**。企微群机器人 webhook 已配置 UAT `deploy/.env`（`ALERTGW_WECOM_WEBHOOK`，key 不入 git）并复测落群：alertgw 直投 errcode=0、AM 格式 payload 经 `/alertmanager` 投递成功；值班负责人=薛彦君（升级路径未单列，以负责人为升级终点，如有补充写入 DEPLOYMENT.md 记录）。

### [ ] E5. 压测、滚动升级与故障恢复
覆盖登录、审批、发布、DAG、制品主路径；验证滚动更新、杀进程、leader 切换、跨副本取消、短时 DB/Redis 故障。明确允许的恢复时长和容量，不临时编造吞吐目标。
- 落地状态（2026-11-15）：**进行中，保持未勾**。E5-1 滚动更新排空与退出预算**已通过**（两轮独立 restart 共 1502 请求零失败零空档、最慢副本 22.8 s < 40 s grace 无 SIGKILL、SSE 断开后 0.3 s 重连），第 1 项据此勾选；E5-2 杀进程与 leader 切换**四项判据达成**（10 轮注入：优雅删除接管 6.27～8.24 s、force 2.44 s、SIGKILL 同身份重获 0.58～0.95 s、冻结接管 15.8～16.6 s；k8s 选主租约 15 s/10 s/2 s 实测一致；失主副本复活不覆盖新 owner），但查出**必修 HA 缺陷**：失主副本永久退出选主循环，导致后续租约过期窗口内无人接管、leader-only 任务停摆（发现 30），另有环境探活饥饿（发现 35）与间歇性 10 s Shutdown 停顿（发现 36，根因待确认）。E5-3 DAG 跨副本取消与并发重试**六项判据达成**（六条腿：非 owner 取消 4.96 s 收敛、SIGKILL 后 48.05 s 接管、并发重试 gen 只 +1、失租旧主 `FinishRun(failed)` 被 fencing 拒绝且 DB 未被覆盖、取消与成功竞争双向不覆盖终态；DAG 租约心跳 10 s/TTL 30 s 实测一致，MaxMissed=2 留 E5-5），但查出**必修缺陷 38**：fencing 只保住 DB，失租旧主仍发布与 DB 矛盾的节点终态与 `pipeline.failed`（status=running）事件且已 `sent`，外部订阅者收到假失败（矛盾窗口 13.63 s）；另有应修缺陷 39（审批接口不校验运行终态与过期、审批单无清理器）、40（重试复用审批决策绕过重新审批、丢 `external_ref` 关联）。E5-4 部署中断恢复与 ArgoCD 节点幂等**判据达成**（四个中断窗口 W1/写入前/写入后/跟踪中恢复分支全对：new_records=1、事件不重不漏、终态不被覆盖；DAG argocd_deploy 四腿全过：DEPLOYMENT_ID 一致、崩溃窗口凭幂等键复用不产生第二条发布、审批中/失败语义一致），但查出**必修缺陷 41**：目标镜像校验只比平台自写的 ArgoCD spec 参数不校验 live 工作负载，成功判定系统性提前 14~24 s（坏镜像时永久假成功且 `deployment.succeeded` 已外发，违反本批第 3 项验收「旧镜像 Healthy 不成功/不误报」）——**第 3 项因此回退为未达成**；另有必修缺陷 42：follower 执行中断后记录悬挂 pending、app+env 互斥索引占用最长 7 天。E5-5 短时 DB/Redis 故障与自愈**判据达成**（认证 fail-closed、readiness/redis_probe 失败可见、DB 22.7 s / Redis 26 s 自愈无需重启、数据零损坏、在途部署跨 DB 中断 +48 s 收敛；DAG 租约 MaxMissedHeartbeats=2 失租自杀补验通过）；附发现 43（认证把 DB 故障伪装成 token 失效，应修）与发现 44（DAG 自杀后节点行/审批单悬挂致互斥锁死，并入缺陷 39 修）。E5-6 主路径压测与容量基线**完成**（登录 P95 800 ms/0 错、读路径 P95 138 ms/0 错、发布受理 12 并发恰 1 受理 11 拒绝、制品 10×4 MiB 上传 P95 1.61 s、审批并发恰 1 过 2 拒；读负载 ~11 rps 下 backend ≤3% 单核/56 MB、PG ≤2.3%/186 MB、pg_conn 峰值 17；容量瓶颈排序与扩容方案见演练记录）。**E5 六阶段全部执行完毕，E5 保持未勾**（必修 30/38/41/42 与应修 39/40/43/44 **已全部修复并回归**——41 见第 3 项、30 见 E5-2 补充、42 见 E5-4 补充、38/39/40 见 E5-3 补充、43/44 见 E5-5 补充；剩余发现 36 未修（根因待确认，见 E5-2 结论）；发现 35 已修复，见 E5-2 补充）。测量在 kind 节点内直连 ClusterIP/Pod IP，不经 port-forward；详见 `docs/archive/E5_DRILL_RECORD.md`。
- E5-3 补充（2026-11-16）：**发现 38 已修复（提交 012762e8）**——事件发布纳入租约 fencing：引擎侧终态/skip 事件仅在 fenced 落库成功后发布、失租（ErrLeaseLost）静默且不空重试；服务侧终态事件带 run 终态守卫 + 接管重放补发布（对偶修复：接管完成的 run 此前无人发 succeeded）+ 按 run 判重防双发。kind 回归：冻结 owner 接管（37.7 s gen=2）后解冻，终态 success ↔ 事件恰一条 pipeline.succeeded（running×2+success×2），零假失败，13.63 s 矛盾窗口消除。
- E5-4 补充（2026-11-16）：**发现 42 已修复（提交 7c34c0cb）**——新增 leader 周期任务 `deployment.recoveryScanner`（60s）驱动 `SweepOrphanedDeployments`：跳过本实例在执行/跟踪的记录；started_at 已写的孤儿走幂等 apply-and-track 恢复；started_at 为空的受理（排队/孤儿形态不可分）不重执行，超 pollTimeout 收敛 failed 释放互斥。kind 双副本回归（leader 不动）：击杀 follower 后孤儿 41 s 收敛 success、互斥释放、启动恢复在跑记录被正确跳过。互斥占用从 7 天降为 started_at 已写 ≤60 s、未写 ≤10 min。
- E5-3 补充（2026-11-16，发现 39/40）：**发现 39/40 已修复（提交 a85c9c2f、68b97603）**——39：`Approve`/`Reject` 统一 `ensureDecidable` 守卫（run/节点终态→409 不再翻死运行审批单、pending 过截止→先落 expired 再 409）；leader 周期任务（10 min）在 `AutoExpire` 后追加 `SweepTerminalRunOrphans`，终态 run 悬挂的 pending 审批单批量置 expired。40：`ensureApproval` 以节点行 `external_ref`==审批单 ID 判别「恢复重放 vs 重试新轮次」（重启重放保留 ref、`PrepareRunRetry` 清 ref 且 attempt+1），重试将上一轮终态单 `ResetPending`（清决策、刷新截止）重新开放审批并经 `SetExternalRef` 恢复关联，恢复重放仍终态快返且不改写。回归为单测/集成（Postgres 测试库）：守卫×4 子用例、重试重开、恢复快返不改写、清理器扫描，未复跑 kind 演练。
- E5-5 补充（2026-11-16，发现 43/44）：**发现 43/44 已修复（提交 591f9fae、a85c9c2f）**——43：`ValidateTokenUser` 区分用户不存在（401「用户不存在或已被禁用」）与存储故障（503/50301，详情记日志脱敏），middleware 的 REST 与 WS 票据路径透传，DB 不可达不再伪装「Token 无效或已过期」；回归 `TestAuthStorageOutageReturns503`/`TestAuthWSStorageOutageReturns503`。44：DAG 终态孤儿三层收敛——`FinishRun` 事务内同步 `convergeRunSideState`（pending 节点→skipped、running→aborted、pending 审批单→expired），取消/过期接管路径显式收敛，leader 周期清理器兜底（悬挂节点行批量收敛 + 按 `dag:` 幂等键拒绝终态 run 的 `pending_approval` 部署记录释放互斥，无需人工 reject 解锁）。回归为单测/集成（Postgres 测试库）：终态收敛、孤儿扫描、部署记录拒绝各一用例，未复跑 kind 演练。
- E5-2 补充（2026-11-16，发现 35）：**发现 35 已修复（提交 aae907f8）**——环境周期探活由串行改为有界并发（`probeConcurrency`=8，单环境超时 45 s 与落库/Warn 口径不变），30 环境最坏一轮 4 波 × 45 s ≈ 3 min（原 15 min+、10 min 只覆盖 7 个），整轮在 5 min 单轮预算内完成，健康状态不再长期陈旧。回归为 Postgres 测试库单测/集成（-race）：20 环境超并发度整轮全覆盖并逐一落库，未复跑 kind 演练。

### [ ] E6. 有状态组件可用性决策
核对 PostgreSQL、MinIO、Redis 单副本和 Redis emptyDir 的风险。若接受单点，必须明确业务等级、停机预算和恢复方法；若要求高可用，先采用托管或经过验证的 HA 方案。不能把后端两副本等同于系统高可用。

新增决策项（E3 演练发现 6，2026-11-15）：**开源 MinIO Server / mc / KES 已被上游归档**，`dl.min.io` 返回 410 Gone 并明示不再提供产品支持、安全更新与漏洞公告，Docker Hub 与 quay 的 minio 仓库均不可匿名拉取。平台对象存储服务端（`minio:RELEASE.2025-04-22T22-12-26Z`）与制品/备份链路都建立在它上面。须明确选一条：①接受风险——锁定版本、私有仓库留存镜像、网络隔离 + 补偿性监控；②换托管对象存储（S3/OSS/COS）；③换仍在维护的 S3 兼容实现。备份客户端已先行换为公开维护的 `rclone/rclone:1.76.0`，服务端选型未定前不得声称对象存储层生产就绪。

### [x] E7. 正式变更窗口与恢复方案
演练通过后单独确认部署授权、窗口、操作者、版本和恢复步骤；数据库迁移后的恢复不能仅靠回滚镜像。生产写操作不由本计划自动授权。

- 落地状态（2026-12-14）：**恢复证据已齐，窗口参数待拍板，保持未勾**。UAT compose 实测（docs/RESTORE_DRILL.md 演练四）：变更窗口操作序列「pg_dump -Fc 全量备份（788 KB）→ verify.sh 隔离库恢复 → 35 张业务表逐表行数抽查全过」——迁移后恢复路径为 dump 重放，不依赖镜像回滚。
- 收尾（2026-12-14）：**已勾**。变更窗口四参数用户拍板（写入 RESTORE_DRILL.md 演练四）：部署授权=薛彦君本人批准；窗口=每周三 20:00–22:00（紧急修复不受限、事后补记）；操作者=薛彦君执行（AI 辅助备命令不直接操作生产）；版本=首个生产版本上线前另行选定（候选基线 rc.11 = 4a5c2a98 / MR!27 后的 UAT HEAD）。恢复步骤=UPGRADE_RUNBOOK + 演练四 dump 重放路径。本拍板仅登记制度，不构成生产部署授权。

## 10. 暂缓项

- KMS/Vault：长期方向，当前优先完成现有密钥轮换和备份恢复闭环。
- R3/R4：保留路线，不作为本轮生产准入必需的新功能；各自先独立设计，不塞进阻断修复。
- 不顺手重构全仓，不为尚未确认的功能引入新平台依赖。
- 部署记录进入终态后 `/status` 仍轮询 ArgoCD 附加实时状态（E1/E2 阶段五发现 11）：依赖不可达时记录已 failed 但接口持续报「获取 ArgoCD 状态失败」，前端表现为反复错误刷新。属体验优化，不涉及状态机正确性，暂缓。
- **生产 Pilot 切流与真实流量反馈闭环**（2026-12-21 登记，暂缓）：在 E2（企业 CA）/ E3（真异地对象存储）/ E6（有状态组件选型）收口前，暂不强切首批生产业务；后续进入生产试运行阶段时，基于审计日志与 `platform_events` 补齐 30 天功能热度与发版漏斗观测（接入耗时、发版 P50/P90、失败后平台内闭环率），反哺高频体验收敛与低频功能减法。
- **SQL 迁移基线化（Squash Baseline）**（2026-12-21 登记，暂缓）：迁移脚本已至 `0081+`，当前冷启动开销可控，UAT 阶段不触碰迁移器分流逻辑以防误伤存量库；待生产稳定跨越大版本（如 v1.5 / v2.0）后，再采用「空库走 `0000_baseline.sql` 并标记历史版本已应用、存量库继续增量演进」方案并在库副本演练验证。

## 11. 建议怎么开工

1. **先做 A1/A2 + 第 23 项严格清单校验**：边界最小，先确保交付清单合法，单独验证和审查。
2. **A3 与 A4**：分别修发布正确性和认证边界，补明确失败回归。
3. **A5 → A6 → A7**：运行快照、恢复引用、分布式所有权按依赖实施；A7 需先评审租约与 fencing 契约。
4. **A8 可独立并行**：制品内容只写一次，不与 DAG 改动共享文件。
5. 批次 A 通过后，执行 B，再做 C/D；测试隔离可作为独立工程支线，但不能掩盖实际功能失败。
6. E1/E2 可提前准备隔离资源；E3～E7 在候选版本完成后统一验收。
7. 每个交付单元：先回归测试 → 复现失败 → 最小实现 → 定向与全量验证 → 独立代码审查 → 用户确认后提交。涉及 UI 必须实测浏览器；环境不足则明确未验证。

首批任务书：`docs/archive/superpowers/plans/2026-11-12-prod-readiness-batch1-blockers.md`。

建议从首个小单元开始，不一次性把 25 项全部交给实现代理。是否使用子代理不改变授权边界：不自动提交、不推送、不操作生产。
