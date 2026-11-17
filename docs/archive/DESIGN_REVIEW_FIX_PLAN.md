# 设计审查修复任务清单

> 来源：2026-11-11 平台设计与全流程审查（3 路并行代码审查 + 人工实证）。
> 证据标注：`✅实证` = 已直接核实代码；`◇` = 子代理报告（file:line 待复核）。
> 上线判定：**P0-A + P0-B 清零且完成一次备份恢复演练后可上线**；D1 双写改造可带病上线、一个月内收敛。

## 总览

| 批次 | 内容 | 任务数 | 工作量 | 门槛 |
|---|---|:---:|---|---|
| P0-A（第 1 天） | 资产泄漏/轮换盲区/删除顺序/状态错误 | 4 | ~1 天 | 🔴 上线必修 ✅ 已完成（35cc86a9，已推送）|
| P0-B（第 2 天） | 回滚补偿/先落库后调外部/Cancel 授权/token scope/RBAC | 5 | ~1 天 | 🔴 上线必修 ✅ 已完成（f9c70b54，已推送）|
| P1（第 3 天） | 镜像走 Git 双写/备份告警/compose 默认凭证 | 3 | ~1 天 | 🟡 上线后首周 |
| P2（上线后首月） | 快照同步/引擎统一/环境模型/网络隔离/终态收敛等（含 4 项方案替换：审计走 outbox、会话吊销、迁移路径统一、备份异地） | 11 | 按周排 | 🟢 持续 |
| 发布流程专项（跨批次） | GitOps 名实相符改造：双写 → digest 钉扎/promote 模型/MR 化 → 渐进式交付/预览环境 | 4 期 | 一期 ~1 天，余按需 | 一期即 P1-D1，余上线后排 |

---

## P0-A：资产级缺陷（第 1 天，🔴 上线必修）

### [x] D2. 制品保留策略泄漏物理文件

- **问题**：`CleanArtifacts` 只软删 DB 行，从不调 `storage.Delete`；`DeleteObject` 全仓库零调用，物理对象永久累积；TTL 仅按 created_at 不看引用。✅实证
- **证据**：`backend/internal/service/retention_service.go:52`、`backend/internal/storage/s3.go:200`
- **修法**：软删后异步物理清理；补每日孤儿 GC（复用 artifact-migrate 的对账锚点思路）
- **验收**：软删制品 → GC 后物理对象消失；存量孤儿可一次性清点并清理；单测覆盖「软删→清理→对象不存在」

### [x] D3. 密钥轮换遗漏 build_credentials

- **问题**：reencrypt 覆盖 environments/registry_credentials/system_settings/pipeline_nodes/pipeline_run_nodes，唯独缺 `build_credentials.secret`（0040，AES-GCM 经 model hook 落库）。✅实证
- **证据**：`backend/internal/reencrypt/reencrypt.go:4-5` vs `backend/internal/model/build_credential.go:81`
- **修法**：reencrypt 表清单补 build_credentials；加轮换覆盖自检（参照 ValidateAuditCoverage 模式：加密字段清单与轮换清单启动比对）
- **验收**：dry-run 能识别 build_credentials 存量密文；轮换演练后构建凭证仍可用；自检测试存在

### [x] 4.6. 制品删除顺序颠倒

- **问题**：先删物理文件后删记录，DB 删除失败即「记录在、文件无」的永久 404。✅实证
- **证据**：`backend/internal/service/artifact_service.go:362-365`（deletePhysical 在前、repos.DeleteArtifact 在后）
- **修法**：先软删后异步清理（与 D2 同一机制，一并修）
- **验收**：删除中断（模拟 DB 失败）后记录仍可访问或可被 GC 兜底

### [x] 4.7. 节点状态落库错误被忽略

- **问题**：engine_impl 对节点状态写库错误全部 `_ =` 丢弃（UpdateNodeStatus ×2 + SaveNodeOutputs），DB 抖动时内存 success/库 running 分叉，重启恢复重跑已成功节点（如重复 deploy）。✅实证
- **证据**：`backend/internal/pipeline/engine_impl.go:316,331,333`
- **修法**：错误上抛走既有 failpath；恢复侧以 DB 态为准
- **验收**：failpath 测试：状态写库失败时 run 收敛 failed 而非静默继续

---

## P0-B：主链路语义（第 2 天，🔴 上线必修）

### [x] 3.1. 回滚历史预污染

- **问题**：CreateRollbackTx 在调用 ArgoCD 前就把其后 success 记录改写为 rollback；ArgoCD 失败后旧版本仍在运行而历史永久显示 rollback，无补偿回写。◇（事务内容 ✅实证）
- **证据**：`backend/internal/repository/deployment_repository.go:519`
- **修法**：回滚收敛到 success 终态后再改写历史，或失败时补偿回写
- **验收**：failpath 测试：ArgoCD 调用失败后历史记录不变、在途互斥正确释放

### [x] 3.3. 审批执行违背「先落库后调外部」

- **问题**：approved 执行先写 ArgoCD（patchOrEnsureApplication）再改状态（approved→pending）；状态迁移失败时部署已实际发生但返回错误、轮询不启动。✅实证（1150-1163 行顺序）
- **证据**：`backend/internal/service/deployment_service.go:1150-1163`（对照 423 行自述原则）
- **修法**：先落库后调 ArgoCD；0 行命中改为显式失败并告警
- **验收**：契约测试锁定「先落库」顺序；0 行命中返回错误

### [x] 3.2. Cancel 无环境授权

- **问题**：CancelDeployment 仅校验成员+deployments:create，无 authorize(env)——developer 可取消他人已 approved 的生产部署、可把 pending_approval 置 rejected 绕过审批人。◇
- **证据**：`backend/internal/service/deployment_service.go:614`
- **修法**：Cancel 补环境授权；approved 态取消限管理员或原审批人
- **验收**：权限契约测试：无环境权限用户取消被拒；审计已落（现状有）

### [x] 5.1. API token read scope 过粗

- **问题**：read scope 放行全部 GET（代码注释自述），含用户列表、审计日志、凭据读取——只读 token 即可横读全平台。✅实证
- **证据**：`backend/internal/middleware/auth.go:121-141`
- **修法**：read scope 收敛为业务只读清单；敏感 GET（用户/审计/凭证）需独立 scope
- **验收**：只读 token 访问 /users、/audit-logs 返回 403；既有集成测试回归全绿

### [x] 5.4. RBAC 未知角色 fail-open

- **问题**：未知角色回退 developer 全套权限（含 rollback/applications:edit），且**无任何角色的用户同样回退 developer**——新用户/角色被清空即默认拿到全功权限；权限不区分 prod/dev 环境。✅实证
- **证据**：`backend/internal/model/role.go:86-91`（未知角色→developer）+ `backend/internal/service/permission_service.go:73`（len(perms)==0 也回退）
- **修法**：未知角色 fail-closed（拒绝+告警）；环境维度权限留 P2（本项先修 fail-open）
- **验收**：单测：未知角色访问被拒

---

## P1：上线后首周（第 3 天起，🟡）

### [x] D1. 镜像变更走 Git 双写（两期）——一期已完成

- **问题**：部署主链路名为 GitOps 实为命令式 API 写：镜像版本经 SetHelmParameters 直接 patch ArgoCD，从不提交 Git；gitops/writer.go 锁+乐观锁仅用于初始化/values。✅实证
- **证据**：`backend/internal/service/deployment_service.go:1027-1045,815`
- **修法（一期）**：镜像变更双写——writer 提交 Git + ArgoCD 自动 sync，命令式 patch 保留 fallback；（二期）观察稳定后裁剪 patch 路径
- **验收**：部署后 Git 仓库含新镜像版本 commit；ArgoCD drift 对 image 无告警；按 Git 重建即得当前版本

### [x] 5.2. 备份告警闭环——已完成

- **问题**：backup-cronjob 注释称"Job Failed 触发告警"但 alerts.yml 14 条无一覆盖 kube_job/备份新鲜度；S3 未配时备份仅落同集群 RWO PVC 非异地。◇
- **证据**：`deploy/k8s/backup-cronjob.yaml:3,140`
- **修法**：补 KubeJobFailed + 备份新鲜度（latest backup age）告警；**备份产物直推 S3 异地（方案替换：现方案同集群 RWO PVC 兜底=集群挂则备份一起挂，灾备闭环是纸面的）**
- **验收**：人为失败一次备份 → 告警到达；备份新鲜度规则 fire；备份产物可在对象存储独立读取

### [x] 5.7. compose 弱默认凭证架空强制校验——已完成

- **问题**：DB_PASSWORD/REDIS_PASSWORD/METRICS_TOKEN 全有 compose 默认值，"release 未配置即拒绝启动"被默认值绕过。◇
- **证据**：`deploy/docker-compose.yml:12,45,113`
- **修法**：默认值仅在 APP_MODE!=release 时注入；release 无值仍走后端拒启
- **验收**：APP_MODE=release 且未配令牌的 compose 配置拒绝启动

---

## 发布流程改造专项（GitOps 名实相符）

> 结论：技术选型（Helm + ArgoCD + GitLab）是 CNCF 主流组合，选型没错；错在发布动作的语义——**发布执行在 API 层而非 Git 层**，GitOps 三件套中「Git 作为唯一事实源」被绕过，ArgoCD 退化为带 UI 的 kubectl apply（drift 检测/self-heal 对 image 失明）。

### 现状 vs 目标链路

```
现状：构建 → 平台内审批 → 后端调 ArgoCD API patch image.tag ✗ → Git 全程不知情
      回滚 = patch 旧 tag + 预污染历史记录 ✗

目标：构建产出 digest → 平台内审批（保留）
      → writer 提交 values-<env>.yaml 镜像变更 → ArgoCD auto-sync 收敛
      → 平台轮询终态 + 超时 reconciler 对齐
      → 回滚 = writer revert 那次 commit（Git 历史天然完整）
```

### 期次拆解

#### [x] R-一期（= P1-D1，双写）——已完成

镜像变更双写：writer 提交 Git + ArgoCD sync，命令式 patch 保留为 fallback。前置依赖：3.1（P0-B，回滚补偿语义）先行；3.5（终态收敛 reconciler，P2）可并行。回滚动作同步改为「revert commit + patch fallback」。详见 P1-D1。

**落地记录（2026-11-12）**：`ApplicationService.CommitImageTag` 在部署/回滚/审批执行三条链路 ArgoCD 写入成功后 best-effort 提交新 tag 到 values 文件（仓库锁+乐观锁、注释保留、no-op 免提交；失败仅告警不回滚部署）。与方案的偏差：回滚不采用 git revert，而是前向提交目标记录的 tag（values 单文件语义等价、免去 revert 冲突处理）；「ArgoCD sync 提交后同步」的自动同步时序与 R-2.1 patch 裁剪归二期。

#### [ ] R-二期：发布语义收敛（上线后 2~4 周）

| 子项 | 内容 | 对应主流实践 |
|---|---|---|
| R-2.1 | **裁剪 API patch 路径**：一期双写稳定观察后，patch 仅留作 Git 不可用时的降级出口（带告警） | 发布=写 Git，唯一例外走降级告警 |
| R-2.2 | **image digest 钉扎**：Git 中记录 digest 而非 tag（tag 可被覆盖重推）；前端展示保留 tag 别名 | 可重现交付（与 P2 批次的镜像 digest 钉扎项合并执行） |
| R-2.3 | **镜像拉取凭证治理**：ImagePullSecretParamKey 注入从发布参数中剥离，凭证引用（Secret 名）进 Git values 或集群原生 ImagePullSecret | 凭证是环境配置不混入发布动作 |
| R-2.4 | **回滚 revert 化**：回滚操作 = writer revert 历史 commit，废弃「patch 旧 tag」语义 | 回滚=git revert，审计完整 |

#### [ ] R-三期：晋升模型与 MR 化（上线后按需）

| 子项 | 内容 | 说明 |
|---|---|---|
| R-3.1 | **环境晋升（promote）模型**：kustomize overlays / values-\<env\>.yaml 分层，「晋升 = 把 dev 验证过的 digest 一次 MR 提升到 prod values」 | 现状每环境独立 patch，无法表达「staging 验证过的版本原样上 prod」，环境间版本易漂移；依赖 4.5 环境模型强化先行 |
| R-3.2 | **接管 MR 化**：takeover 直写分支改为 MR 模式（哪怕自动合并），纳入 GitLab protected branch / approval rule 防线 | takeover_service.go:216 自述不支持 MR 模式；平台对 Git 的所有写操作应可追溯 |
| R-3.3 | **ArgoCD auto-sync + self-heal 评估**：Git 为源稳定后，评估开启 auto-sync + 受控 prune（先 drift 通知后 prune） | 手动同步 API（POST /deployments/:id/sync）保留为兜底 |

#### [ ] R-四期：交付体验升级（中期，同类对比后的两大功能代差）

> 来源：2026-11-11 同类产品对比（Zadig/Harness/Spinnaker/Argo 生态）。UniDeploy 发布现为 0/1 二值切换，对照主流缺两块：渐进式交付与预览环境。原则仍是**不自研，编排开源数据面**。

| 子项 | 内容 | 来源与路径 |
|---|---|---|
| R-4.1 | **渐进式交付（金丝雀/蓝绿）**：环境可选 Argo Rollouts strategy（canary steps + analysis），平台只做 Rollout CRD 的创建/推进编排与状态展示；金丝雀期间对比错误率/延迟指标自动 promote/abort（24 个业务指标数据面现成，远期接自动分析） | Argo Rollouts CRD（对标 Harness canary / Spinnaker Kayenta 的零自研路径）；依赖 R-二期发布语义收敛后实施 |
| R-4.2 | **PR 预览环境**：PR webhook 自动创建临时环境（ApplicationSet + 独立 namespace），PR 关闭自动销毁；复用既有 Git webhook 基建与 4.5 环境模型 | Zadig/Harness/Heroku 系标配；体验代差最明显的一项，国内团队自服务联调买账 |

### 不改的部分

- **平台内审批保留**（非纯 MR 审批不算偏差，Spinnaker manual judgement 同款；现有审批链有超时 CAS + 行锁防自审）；问题只在审批通过后的执行动作应落到 Git，使平台审批与 Git 审计双轨一致
- Helm chart 仓库结构、ArgoCD 项目/权限模型不动

---

## P2：上线后首月（🟢 按周排）

### [x] 4.2. 快照同步改 stale-while-revalidate
请求路径同步拉 Git 阻塞列表（application_service.go:283/300/324）+ 后台每 5 分钟对全部应用无差别全量拉取（application_deployment_config_sync.go:68）。列表只读快照，缺失/过期异步补，synced_at 过滤。◇
落地：loadDeploymentConfig(s) 只读快照（内存装配），缺失返回「尚未同步」+ scheduleSnapshotRefresh 异步补齐（single-flight、30s 超时、失败仅日志）；TTL 24h（snapshotNeedsRefresh），后台周期任务跳过新鲜快照。测试：SWR 三态（缺失不阻塞/过期即时返回旧值+后台刷新/全量任务跳过新鲜）；3 个 tx 单连接旧测试转连接池+清理（goroutine 查库与 tx 冲突）。

### [x] 4.3. Executor 统一 Cancel 语义
buildkit 删 Job 而 shell/ssh_deploy 不删（取消后资源最长滞留 1.5h），三引擎取消/恢复各自实现。统一接口 Cancel。◇（buildkit.go:133 vs shell.go:81/ssh_deploy.go:153）
落地：①取消路径对齐——shell/ssh_deploy 的 watch 在 ctx.Done 改调与 git_clone 同款的 deleteJobOnCancel（WithoutCancel 独立短超时 + 幂等容 NotFound），取消即回收已提交 Job，不再滞留至 ActiveDeadline/TTL；②恢复重放统一接口——新增可选 ResourceCanceler（CancelExternal），引擎在重放恢复（重启前节点 running）时凭落库 ExternalRef 代调一次回收孤儿 Job，shell/ssh_deploy/git_clone/buildkit 四执行器统一实现，执行器未实现接口或未注册时静默跳过由 TTL 兜底。

### [ ] 4.5. 环境模型强化
is_production 靠名字含 "prod" 推断（environment_service.go:302）；构建凭证全局共享、dev/prod 无隔离。显式字段迁移 + 环境级凭证绑定。◇
- 落地（2026-11-16）：前半已完成——生产判定仅认显式字段（提交 85a14f40，已推送 origin/xueyanjun）；构建凭证绑定收敛到应用流水线配置并在保存/执行期校验存在（提交 94e87722，已推送 origin/xueyanjun）。**保留未勾**：凭证仍是平台级共享对象，未按环境隔离，dev 可引用 prod 凭证的验收未达成。

### [x] 3.5. 终态收敛 reconciler
pollTimeout 固定 10 分钟，超时判 failed 即停止跟踪，其后集群实际成功无对齐。对齐 ExpireStaleApproved 模式补 reconciler。◇（deployment_service.go:84）
落地：新增 ReconcileTimedOutDeployments 领导者周期任务（启动延迟 1min、每 10min、超时 5min）——running 且 started_at 超过 pollTimeout+5min 宽限的记录，按 ArgoCD 实际状态补收敛：目标镜像匹配且 live 终态 success → CAS success（settleRollbackHistory + 终态事件 + 耗时指标），否则 CAS failed；ArgoCD 不可达跳过本轮；7 天 FailStaleActiveDeployments 保留为最终兜底。

### [x] 3.4. Webhook 收敛校验目标镜像
started_at 已写、ArgoCD 未写完成的窗口内，外部 sync 旧 Healthy 即标 success，且不校验 GitOpsImage。收敛时比对目标镜像。◇（deployment_service.go:861,884）
落地：success 收敛前读 ArgoCD 应用清单 `image.tag` 参数与记录 ImageTag 比对（argocd.HelmParameterValue，source/sources 双形态），不匹配视为外部 sync 不收敛；存量 GitOpsImage 记录维持 live 镜像校验路径。

### [x] 3.6. 回滚审批开关独立判定
`RequireApproval && RollbackRequireApproval` 使"只开回滚审批"配置静默失效。◇（deployment_service.go:717,1074）
落地：审批流入口与 authorizeRollback（developer 生产回滚申请）两处改 `env.RollbackRequireApproval` 独立判定；默认免审批与 ops/admin 快速通道语义不变。

### [x] 3.7. 审批链 order 校验
CurrentStep > 0 判链 + order=0 旁路即整链退化单级。迁移校验 order ≥ 1。◇（approval_repository.go:244）
落地：ApproveTx/RejectTx 改按 approval_steps 行存在性判链（hasApprovalStepsTx，current_step 值不可信）；迁移 0049 将含 order ≤ 0 的存量 approval_steps_config 置空回退单级（写入侧 Validate 本就要求正整数）。

### [ ] 5.3. NetworkPolicy + HPA
全仓库无 NetworkPolicy（/metrics、Redis 6379 无策略兜底）；副本硬编码 2 无 HPA。◇
- 落地（2026-11-16）：清单与容量已提交（NetworkPolicy 7b94177d/cd720093、HPA 与连接预算 c6310587，已推送 origin/xueyanjun），但 NetworkPolicy 需支持策略的 CNI、HPA 需 metrics-server，本地 kind（kindnet、无 metrics-server）无法完成运行态验收，故保持未勾；见路线图第 17/18 项。

### [x] 5.5 + 5.10. 审计可靠性与会话吊销（方案替换 ×2）
- **审计：fire-and-forget goroutine 直写 → 复用 platform_events outbox 模式**。理由：同一平台里 outbox（重试/积压指标/告警/终态清理）与审计（进程重启即丢，audit.go:294）两套事件链路可靠性差两个数量级，审计作为合规能力名不副实；outbox 基建现成，边际成本极小 ◇
- **会话：长 TTL JWT 无吊销 → 短效 JWT + Redis 黑名单**。理由：token_version 仅改密触发（auth_handler.go:142），登出后 token 至过期前全有效；Redis 已在依赖面内，配合 ws-ticket 60s GETDEL 既有思路，登出/封禁即写黑名单 ◇
- **验收**：杀进程后审计事件不丢（outbox 补派）；登出后旧 token 请求 401
- 落地（2026-11-16）：审计走 outbox（提交 061b5472）与短效 JWT + jti 吊销（提交 60e9dd95，文档 5e7c1f9f）均已实现并回归；已推送 origin/xueyanjun、未部署。

### [x] 5.11. 双 schema 迁移路径统一（方案替换）——已完成
开发、compose、K8s 启动已统一为默认启用内嵌 SQL 迁移，运行时拒绝 AutoMigrate=true，仅保留测试建库与漂移比对。已验证隔离 AutoMigrate 库接管、0015 回填、二次启动跳过、空库/失败/并发迁移及漂移门禁；K8s 增加约 660 秒 startupProbe。部署说明已补存量库备份、副本演练与历史数据回填风险。配置/数据库单测、go vet、go build、compose 配置及 YAML 解析通过，独立 Go/代码审查无新增阻断；后端串行全量 go test -p 1 ./... -count=1 已全部通过。Webhook 回归根因为旧 fake 未返回应用 spec：改为保留 POST/PUT 清单并等待异步写入，再发送 Webhook；GET 不提供成功健康状态，避免轮询抢先收敛掩盖测试，定向连续 3 次通过，生产镜像校验未放宽。共享 test_db 的跨包并行污染已在 2026-11-16 消除：测试改为每包独立 schema（`ut_<pkg>`，见 `backend/internal/testdb`），CI 恢复默认并行并在 `-race` 下全量通过。后续状态（2026-11-16 校正）：代码已提交 eb884344 并推送 `origin/xueyanjun`；2026-11-14 kind 全栈安装走同一迁移器，E1 阶段四/五完成存量接管与迁移中途崩溃注入演练；真实存量生产库未迁移、未部署生产。

### [x] 5.8 + 5.9 + 5.12 + 4.4 + 4.8 + 4.1（合并批次）
- 镜像 :latest → 语义化 tag + digest 钉扎（docker-compose.yml:97,174）◇
- SECRET_ENCRYPT_KEY 轮换纳入 runbook + 备份闭环（aes.go:22-34）；KMS/Vault 为长期方向，暂不做，避免过度工程 ◇
- /swagger 从生产 Ingress 摘除（ingress.yaml:30）；Redis 锁丢失自动暂停写路径 ◇
- 制品下载侧 sha256 流式校验（artifact_service.go:338）◇
- DAG 变量图级传递 + 未定义报错（engine_impl.go:415-426）◇
- git_clone 工作区 runs/<uuid> 终态回收接线（storage/s3.go:200，与 D2 GC 同机制）◇
- 落地（2026-11-16）：镜像 tag+digest 与 /swagger 摘除 8c057ace（已推送）；密钥轮换手册 27df86f2；Redis 锁失锁即停 be7bbf52；下载流式 SHA-256 cf0ec538；DAG 变量优先级与未定义失败 1de3eead；工作区终态回收与补偿 GC db594575——以上均已推送 origin/xueyanjun。未部署。

---

## 附：方案替换评估结论（2026-11-11）

同类对比补充（Zadig/Erda/Choerodon/Spinnaker/Harness/Argo 生态）：**方向没做错**——薄控制面+ArgoCD 数据面+自建审批审计比多数国内开源同类更接近 Codefresh/Harness 现代形态；测试工程与存量接管是长板。真正的落后只有两处：发布执行层（D1/R-专项，已立项）与渐进式交付/预览环境（R-四期已立项）。可参考实现：Argo CD Image Updater / Flux image-automation（D1 双写的「镜像→Git 写回」生产级先例）、Argo Rollouts（金丝雀零自研）。

建议替换 8 项中已全部并入批次：#1 GitOps 双写（P1-D1）、#2 快照 stale-while-revalidate（P2-4.2）、#3 制品对账 GC（P0-A-D2）、#4 Executor 统一接口（P2-4.3）、#5 审计走 outbox（P2-5.5）、#7 会话黑名单（P2-5.10）、#8 备份异地 S3（P1-5.2）、#6 迁移路径统一（P2-5.11）。

**明确不替换**：DAG 引擎核心与 success 复用恢复语义、gitops/writer 锁+乐观锁、SSE+ws-ticket 一次性票据、制品 local/S3 存储抽象、AES-GCM+model hook 加密落库；密钥 KMS/Vault 长期演进但暂不做。

## 附：误报澄清（不修）

- ~~OAuth2 回调 state 校验必失败~~：OAuth2Login 未调 SetSameSite，state cookie 无 SameSite 属性走浏览器默认 Lax，顶层导航回调正常（✅实证 auth_handler.go:250-262）。

## 附：做得对的设计（不动）

- 路径穿越防护、SSH 白名单 + Secret 0400 + 用后即焚、日志脱敏前置
- DAG 恢复语义（success 节点复用产出）、自审防护（ApproveTx 行锁）、审批过期 CAS
- 「先落库后调外部」原则（问题在审批执行未遵守）；gitops/writer 锁+乐观锁基建（问题在主链路未用上）
