# UniDeploy 架构文档

> 面向研发与 SRE。本文描述平台架构概览；**v2.0 完整重构方案（原生 Kustomize GitOps、多环境隔离、跨仓晋升、加密 Secret、组合发版单、一键部署）请以 [V2_ARCHITECTURE_UPGRADE_PLAN.md](V2_ARCHITECTURE_UPGRADE_PLAN.md) 为最新权威**。模块划分与代码统计见 [PLATFORM_SNAPSHOT.md](PLATFORM_SNAPSHOT.md)，部署细节见 [DEPLOYMENT.md](DEPLOYMENT.md)。

## 1. 平台定位与设计原则

UniDeploy 在 Jenkins / 原生构建 + ArgoCD 之上封装自服务交付平台：开发者经 Web UI 完成「选应用 → 选版本 → 部署」，GitOps 复杂度（Application YAML、凭据、审批、状态收敛）留在平台侧。

设计原则：

- **GitOps 为执行面**：部署最终由 ArgoCD 对 Git 配置仓 `envs/<env>/<app>/` 原生 Kustomize 目录 apply（通过 `krusty` 内存试渲染校验，已全面废除公共 Helm 模板仓）；平台仅通过窄权限 SSA 下发镜像拉取 Secret 与加密业务 Secret（绝不落 Git）。
- **多副本安全优先**：DAG 引擎租约 fencing、部署幂等键、审计/通知 outbox、advisory lock 迁移——所有写路径假设多副本并发。
- **fail-fast 配置**：release 模式缺 JWT/密钥/DB TLS/S3 凭证/默认密码直接拒绝启动。
- **可观测闭环**：结构化日志 + Prometheus 指标 + platform_events 事件总线（SSE / 出站 Webhook / 通知 outbox 三消费端）。
- **密钥加密落库**：环境 kubeconfig、ArgoCD Token、Git 凭证 AES-256-GCM 加密，提供轮换/再加密工具（`reencrypt`）。

## 2. 系统上下文（C4-L1）

**图型**：flowchart 上下文图。**说明**：平台与外部系统的单向/双向依赖全貌。

```mermaid
flowchart LR
    user["开发者 / 运维 / 审批人"]
    idp["LDAP / OAuth2 IdP"]
    git["GitLab（GitOps 配置仓 envs/<env>/<app>/）"]
    registry["镜像仓库（Harbor / 华为云 SWR / 私有 Registry）"]
    jenkins["Jenkins（可选构建引擎）"]
    argocd["ArgoCD（部署执行面）"]
    k8s["目标 K8s 集群（多环境登记 / 可借用构建池）"]
    notify["钉钉 / 飞书 / 企业微信"]
    subgraph unideploy["UniDeploy 平台"]
        fe["Web UI"]
        be["Backend (Go)"]
    end

    user -->|"HTTPS"| fe
    user -->|"HTTPS / LDAP / OAuth"| be
    idp -->|"认证联合"| be
    be -->|"krusty 校验后读写原生 Kustomize / Webhook"| git
    be -->|"HEAD Manifest 预检 / crane 跨仓晋升"| registry
    be -->|"触发构建 / 状态回调"| jenkins
    be -->|"创建/更新 Application、同步/轮询状态"| argocd
    be -->|"零读 SSA 下发 Secret / Pod 观测与终端 / 原生构建 Job"| k8s
    argocd -->|"标准三路 Apply + PruneLast"| k8s
    be -->|"审批 / 观察窗 / 到期预警卡片（outbox 投递）"| notify
```

**关键假设**：支持单中心共享 ArgoCD 管多非生产环境 + 生产独立 ArgoCD（经 `argocd_destination_server` 与 `argocd_project` 解耦）；GitLab 配置仓按 `envs/<env>/<app>/` 一级环境置顶隔离；通知渠道仅出站。

## 3. 组件分层（C4-L2/L3）

**图型**：flowchart 组件图。**说明**：backend 34 个内部模块按「接入层 → 业务层 → 执行层 → 数据层」分层，与 `backend/internal/` 目录一一对应。

```mermaid
flowchart TB
    subgraph access["接入层 handler(36) / middleware / router / docs"]
        http["REST API + SSE + WS"]
        mw["JWT 鉴权 · RBAC · 三级权限 · 限流 · 审计 · netguard"]
    end
    subgraph biz["业务层 service(85) / kustomize / takeover / dashboard"]
        apps["项目组 / 应用 / 环境 / 加密业务 Secret / 凭证"]
        deploy["Kustomize 部署 / 配置审批 Diff / 跨仓晋升 / 组合发版单 / 金丝雀"]
        pipeline["DAG 流水线引擎 + 编排模板"]
        take["存量负载无损导入（Deployment/StatefulSet/CronJob）"]
        art["制品 / 主机资源池"]
        dash["仪表盘 / DORA / 漂移归因与双层回填"]
        authn["用户 / 角色 / Token / LDAP / OAuth"]
        audit["审计 outbox · 事件 outbox · 通知卡片"]
    end
    subgraph exec["执行层"]
        native["native 构建器（Job 模式 / 常驻 buildkitd 池）"]
        bkit["buildkit（Harbor/SWR 自适应缓存）"]
        gclone["git_clone"]
        shell["shell / ssh_deploy"]
        argo["argocd_deploy"]
        poller["部署轮询 / Webhook / reconciler / 5m 稳定观察窗"]
    end
    subgraph data["数据层"]
        pg[("PostgreSQL 15（87 迁移，0001~0088）")]
        redis[("Redis 7（票据 / 限流 / 分支级 GitOps 锁 / jti 吊销）")]
        s3[("对象存储 S3 / MinIO（工作区 / 制品 / 备份）")]
    end
    subgraph lead["Leader 周期任务（K8s Lease 选主）"]
        recover["部署/构建恢复 · 孤儿收敛 · 观察窗补偿"]
        dagtask["DAG 租约接管 · 审批过期"]
        outbox["outbox / 事件派发 · 凭证预警 · 定时休眠"]
        gc["保留清理 · 墓碑 GC · 工作区 GC"]
        rec["终态 reconciler · 环境探活 · 配置快照与外部 Git 溯源"]
    end

    http --> mw --> biz
    deploy --> poller
    pipeline --> native
    pipeline --> bkit
    pipeline --> gclone
    pipeline --> shell
    pipeline --> argo
    biz --> pg
    biz --> redis
    biz --> s3
    exec --> s3
    exec --> pg
    lead --> pg
    poller --> argo
```

**关键假设**：非 K8s 或未配置 Redis 时自动降级单实例；`storage`/`artifact` 两套 S3 客户端分桶（`unideploy-workspace` / `unideploy-artifacts`）。

## 4. 部署链路时序（v2.0 原生 Kustomize + 目标镜像收敛 + 观察窗）

**图型**：sequenceDiagram。**说明**：一次 v2.0 部署（镜像发布或配置变更审批）从预检、审批、`krusty` 试渲染落 Git、零读 SSA 密钥同步到 live 镜像收敛与 5 分钟异步稳定观察窗的完整时序。

```mermaid
sequenceDiagram
    autonumber
    participant U as 用户
    participant API as Backend API
    participant REG as 镜像仓库 (Harbor/SWR)
    participant DB as PostgreSQL
    participant GIT as GitLab 配置仓
    participant K as 目标 K8s 集群
    participant AR as ArgoCD

    U->>API: POST /deployments（镜像发布 / 配置变更 / 金丝雀）
    API->>REG: HEAD Manifest 镜像真实存在性预检（防 ImagePullBackOff）
    API->>API: krusty 内存试渲染 envs/<env>/<app>/ 并生成 YAML Diff
    API->>DB: 三级权限校验 + 受理落库（含 pending_files / base_commit_sha）
    alt 生产或需审批环境
        API->>DB: 建审批单（pending_approval，批准前绝不写 GitLab）
        U->>API: 审批人核对渲染态 Diff 后批准
    end
    API->>DB: started_at CAS 首启 + 幂等键（dag:<node>:<attempt>）
    API->>K: 零读权限 SSA 下发 PullSecret / 加密业务 Secret（不落 Git）
    API->>GIT: 持锁 gitops:lock:<repo>#<branch> 原子提交 envs/<env>/<app>/
    API->>AR: 创建/更新 Application（path=envs/<env>/<app>，PruneLast=true）并触发 Sync
    AR->>K: 标准三路合并 Apply 同步工作负载
    loop 收敛（轮询 / Webhook / reconciler 共用目标镜像与 Commit 判定）
        API->>AR: 读取 synced revision + status.summary.images
        Note over API: Git Commit 与目标容器 live 镜像双命中才收敛 success
    end
    alt 收敛成功
        API->>DB: 终态 success + 事件 deployment.succeeded + 开启 5m post_watch
        Note over API,K: 异步 5 分钟观察窗监控新 Pod 重启增长 / OOMKilled（异常投递告警）
    else Degraded / 超时
        API->>DB: 自动聚合一句话根因诊断 + 终态 failed + 事件 deployment.failed
    end
```

**关键假设**：轮询 5s 一轮；pollTimeout 默认 10 分钟，超时由 reconciler 按 ArgoCD 实际状态补收敛；回滚走「先落库 rollback_from 新记录」再执行。

## 5. 部署记录状态机

**图型**：stateDiagram。**说明**：部署记录生命周期；`pending_approval` 与 `running` 均可被取消，终态不可覆盖（CAS / fencing）。

```mermaid
stateDiagram-v2
    [*] --> pending_approval : 需要审批
    [*] --> running : 免审批
    pending_approval --> running : 审批通过
    pending_approval --> cancelled : 审批拒绝 / 超时过期
    pending_approval --> expired : 48h 自动过期（清理器兜底）
    running --> success : 目标镜像 live 收敛
    running --> failed : Degraded / pollTimeout / 恢复判定
    running --> cancelled : 用户取消
    failed --> [*]
    success --> [*]
    cancelled --> [*]
    expired --> [*]
    note right of running
        崩溃恢复走幂等 apply-and-track：
        孤儿记录由恢复扫描器收敛（≤60s/10min）
    end note
```

**关键假设**：终态写入全部带 CAS；失租旧主的 `FinishRun(failed)` 会被租约代次拒绝。

## 5.1 审批链状态机（部署审批 + DAG 审批节点共用语义）

**图型**：stateDiagram。**说明**：审批单生命周期；链配置存于环境 `approval_steps_config`（order 升序推进，每步 mode=any 一人通过即过 / all 全员通过，审批人 = user_ids ∪ roles 并集，[approval_step.go:18-67](../backend/internal/model/approval_step.go#L18)）。

```mermaid
stateDiagram-v2
    [*] --> pending : 部署受理（需审批）或 DAG 节点到审批卡点
    pending --> approved : 当前步通过（any=一人 / all=全员），<br/>全部步通过则整单 approved
    pending --> rejected : 任一步拒绝即整单 rejected
    pending --> expired : 超时（部署默认 48h / DAG 节点 timeout_hours）
    pending --> expired : run 终态孤儿清理（SweepTerminalRunOrphans）
    approved --> [*] : 部署 approved→pending CAS 执行<br/>DAG 节点 success（产出 APPROVED_BY）
    rejected --> [*] : 部署取消 / DAG 节点 failed
    expired --> [*] : 部署 cancelled / DAG 节点 failed
    note right of pending
        ensureDecidable 守卫：run/节点已终态 → 409，
        过期先落 expired 再 409（不翻死单）
        失败重试：ResetPending 清决策重新开放审批
        恢复重放：终态快返，不改写历史决策
    end note
```

**关键假设**：链判定按步骤行存在性（order ≤ 0 存量已被 0049 清理）；审批创建/结果经通知 outbox 推送；同一 `node_run_id` 仅一张审批单（重启重放续等/快返，不重复建单）。

## 6. DAG 流水线执行与租约接管

**图型**：sequenceDiagram。**说明**：DAG 引擎单执行者语义：租约认领 → 节点执行 → 心跳续租 → 崩溃后新副本接管重放（fencing 防双写）。

```mermaid
sequenceDiagram
    autonumber
    participant A as 副本 A（owner）
    participant B as 副本 B
    participant DB as PostgreSQL（租约 owner/heartbeat/generation）

    A->>DB: CAS 认领 run（generation+1）
    A->>A: 重放节点（快照 depends_on/timeout/config）
    loop 每节点
        A->>DB: 心跳（10s）/ 节点状态写（校验代次）
        A->>A: 执行器：git_clone → buildkit/shell/ssh_deploy → argocd_deploy
    end
    A->>A: 进程崩溃（SIGKILL / 冻结）
    Note over DB: TTL 30s 到期，MaxMissed=2 心跳自杀
    B->>DB: dagTakeoverScanner 接管过期租约
    B->>DB: 按快照重放（幂等键查回已建部署记录）
    B->>DB: 终态 success（事件由接管方补发布）
    Note over A,DB: 若 A 复活后仍持旧租约写库 → fencing 拒绝<br/>取消/重试与成功竞争双向不覆盖终态
```

**关键假设**：租约参数心跳 10s / TTL 30s / MaxMissed=2；接管扫描周期 30s（接管时延上界 ~60s）；运行定义冻结（触发后编辑不影响在跑 run）。

## 7. 构建工作流数据流（原生构建）

**图型**：flowchart 数据流图。**说明**：`git_clone → buildkit` 上游模式的对象存储中转链路；Jenkins 引擎为可选旁路。

```mermaid
flowchart LR
    git["Git 仓库"] -->|"git_clone Job 浅克隆 + tar"| ws["workspace：runs/<runID>/ws.tar.gz"]
    ws -->|"Presign PUT（curl -T）"| s3ws[("S3 unideploy-workspace")]
    s3ws -->|"Presign GET（TTL 内）"| bk["buildkit Job（source=upstream）"]
    bk -->|"构建 + 推送"| reg[("镜像仓库")]
    reg -->|"镜像 tag"| dep["argocd_deploy / 部署记录"]
    native["native 构建器（独立 SA，Token 自动挂载关闭）"] -.-> bk
    gc["终态回收 / 补偿 GC（leader）"] -.->|"删除过期 ws.tar.gz"| s3ws
    jenkins["Jenkins 引擎（可选）"] -.->|"构建状态/日志回调"| dep
```

**关键假设**：工作区对象上限 2Gi 量级，Presign TTL 覆盖全程；未配置对象存储时 `git_clone`/`buildkit` 节点显式失败，平台其余功能不受影响。

## 8. 存量应用接管流程

**图型**：flowchart 流程图。**说明**：零侵入接管：只读扫描 → 清洗为原生 YAML + `kustomization.yaml` → `krusty` 首同步零差异校验 → 原子写入 GitLab `envs/<env>/<app>/` → ArgoCD 纳管，全程现网 Pod 0 重启。

```mermaid
flowchart TD
    scan["扫描集群存量 Deployment / StatefulSet / CronJob"] --> preview["清洗原生 YAML + krusty 首同步零差异校验"]
    preview --> reg{"预览确认"}
    reg -->|"接管"| write["GitLab 原子写入 envs/<env>/<app>/"]
    write --> argo["ArgoCD Application 纳管（无级联 Finalizer）"]
    argo --> track["任务跟踪 / 同步 / 重试"]
    reg -->|"跳过"| skip["不改动集群"]
    track -.->|"已绑定环境可直接维护多文件 YAML 与运行配置"| tpl["多文件 Kustomize YAML 面板"]
```

**关键假设**：导入产物与新建应用完全同构（无旧版“毕业”步骤），HPA 关联负载自动以 `hpa_managed=true` 免管 `/spec/replicas` 无损纳管；ArgoCD Application 默认不挂 `resources-finalizer` 保障非级联安全。

## 9. 数据模型（核心 ER）

**图型**：erDiagram。**说明**：核心表关系（省略字段，只画关系）；迁移基线 `0001~0088`（共 87 个迁移脚本，`0050` 历史永久缺号）。

```mermaid
erDiagram
    users ||--o{ user_identities : "OAuth issuer+subject 绑定"
    users ||--o{ api_tokens : "个人 Token（SHA256 落库）"
    project_groups ||--o{ project_group_members : "按组批量成员继承（0086）"
    project_groups ||--o{ applications : "可选业务组归属（ON DELETE SET NULL）"
    applications ||--o{ application_gitops_bindings : "唯一 GitOps 绑定事实源（0068/0085）"
    environments ||--o{ application_gitops_bindings : "异名 workload / HPA 免管 / 休眠记忆"
    applications ||--o{ application_secrets : "AES-256-GCM 加密业务 Secret（0087）"
    environments ||--o{ application_secrets : "零读 SSA 直推目标集群"
    applications ||--o{ application_build_configs : "按环境构建配置与模板版本快照（0066/0074）"
    applications ||--o{ pipelines : "应用×环境流水线（Tag/Monorepo 过滤 0077/0088）"
    pipeline_runs ||--o{ pipeline_run_nodes : "DAG 节点（快照/租约）"
    pipeline_runs ||--o{ pipeline_approvals : "节点审批（终态孤儿收敛）"
    applications ||--o{ deployment_records : "镜像/配置变更/金丝雀/外部 Git 记录"
    deployment_records ||--o{ deployment_approvals : "部署与配置 Diff 审批链"
    release_trains ||--o{ release_train_items : "多服务分波次组合发版单（0087/0088）"
    audit_logs ||--o{ audit_outbox : "可靠 outbox（dedupe 幂等投递）"
    platform_events ||--o{ notification_outbox : "IM 卡片 / 观察窗 / 凭证到期预警"
```

**关键假设**：`application_gitops_bindings`（`0085` 移除 `applications.takeover`/`gitops` 双 JSONB 后）为唯一绑定事实源；`application_secrets`（`0087`）只存平台加密库并经 SSA 下发，绝不落 Git；`release_trains`（`0087`/`0088`）编排跨应用波次发布与联动回滚。

## 10. 部署拓扑（K8s）

**图型**：flowchart 部署图。**说明**：`deploy/unideployctl.sh`（`mode: k8s`）或 `deploy/overlays/{dev,prod}` 架构——`unideploy` 无状态核心 Base + `deploy/components/*` 可插拔有状态组件 + `unideploy-builds` 独立构建隔离空间。

```mermaid
flowchart TB
    subgraph cluster["平台 K8s 集群"]
        ing["Ingress（/api 反代，支持 TLS 或 HTTP-only）"]
        subgraph app["unideploy 命名空间（deploy/k8s 无状态核心）"]
            fe["frontend Deployment ×2（Nginx 非特权 :8080）"]
            be["backend Deployment ×2..4<br/>grace 40s + preStop 6s + PDB + HPA"]
            lease["Lease 选主（leader 周期任务）"]
        end
        subgraph comps["可插拔内置组件（deploy/components/*，external=true 时零创建）"]
            pg[("PostgreSQL StatefulSet<br/>强制 TLS + backup CronJob")]
            rd[("Redis Deployment<br/>1Gi PVC + Recreate")]
            mn[("MinIO StatefulSet<br/>workspace / artifacts")]
            mon["Prometheus + Alertmanager + Grafana<br/>（自动供应数据源与总览大盘）"]
        end
        subgraph builds["unideploy-builds 命名空间（独立配额与网络围栏）"]
            bkjob["DAG 构建 Job Pod<br/>（job 模式 / daemon 非特权 buildctl）"]
            bkd[("可选常驻 buildkitd StatefulSet<br/>50Gi 本地层缓存 PVC")]
        end
    end
    users["用户"] --> ing --> fe --> be
    be --> pg
    be --> rd
    be --> mn
    be --> bkjob
    bkjob -.->|"daemon 模式 TCP :1234"| bkd
    bkjob -->|"Presign PUT/GET :9000"| mn
    mon --> be
```

**关键假设**：四大内置组件均通过 `unideploy.yaml` 的 `external: false | true` 动态装配；被管理目标业务集群独立部署 `deploy/k8s/target-cluster-rbac.yaml`（`unideploy-system/unideploy-target-operator`）。

## 11. 部署拓扑（Docker Compose）

**图型**：flowchart 部署图。**说明**：单机可插拔形态（`deploy/docker-compose.yml` + `unideployctl.sh` `mode: compose`），通过 `COMPOSE_PROFILES` 按需启停四大内置中间件。

```mermaid
flowchart TB
    subgraph compose["Docker Compose（单机可插拔 Profiles）"]
        fe80["unideploy-frontend :80 (->8080)"]
        be8080["unideploy-backend :8080 (/healthz)"]
        subgraph prof["按 external: false 自动激活的 Profiles"]
            pg[("postgres :5432 (强制 TLS)<br/>+ postgres-backup 定时备份侧车")]
            rd[("redis :6379 (AOF + requirepass)")]
            mn[("minio :9000 (独立端口直通 2Gi 工作区)")]
            mon["prometheus :9090 + alertmanager :9093<br/>+ alertgw :5001 + grafana :3000"]
        end
    end
    user["用户"] --> fe80 --> be8080
    be8080 --> pg
    be8080 --> rd
    be8080 --> mn
    mon --> be8080
```

**关键假设**：首次 `unideployctl.sh install` 自动生成 `deploy/.unideploy.secrets` 与 PG TLS 证书，`upgrade` 只读复用机密种子并保留 `deploy/.env.local` 扩展变量；内置 MinIO 严禁走前端 Nginx `/s3/` 子路径反代，统一通过独立端口直通保障 AWS SigV4 签名与 2Gi 工作区上传。

## 12. 备份恢复与告警链

**图型**：flowchart 流程图。**说明**：备份失败可见（第 21/22 项语义）+ 恢复产品路径（E3 演练口径）；告警三通道。

```mermaid
flowchart LR
    cron["backup CronJob（每日 02:00）"] -->|"pg_dump -Fc"| pvc[("PVC：保留 7 份")]
    pvc -->|"rclone 上传（last_remote_success 单独记录）"| s3[("S3：unideploy_*.dump，30d 保留")]
    s3 -->|"restore-job s3:// 全路径"| restore["pg_restore --clean 隔离库"]
    cron -->|"缺 bucket/凭证/空 dump 非零退出"| alerts["Prometheus 告警<br>JobFailed / NotSucceeding / Stale / MetricsMissing"]
    be["backend 指标"] -->|"RedisDown / outbox failed / 事件积压"| alerts
    alerts --> am["Alertmanager（compose/k8s 双规则集）"]
    am --> notify["钉钉 / 飞书 / 企业微信（E4：送达值班端待验证）"]
```

**关键假设**：备份与对象存储当前同集群（E3 真异地未达成）；RPO 最坏 24h、无 PITR；清理仅在远端上传确认后执行。

## 13. 模块地图（backend/internal，34 个模块）

| 分层 | 模块 | 职责 |
|---|---|---|
| 接入 | `router` `handler` `middleware` `docs` | 路由/处理器（36 个）、JWT+RBAC+三级权限+限流+审计、WS 票据、Swagger |
| 业务 | `service` `kustomize` `dashboard` `takeover` | 部署/配置审批/跨仓晋升/组合发版单/金丝雀、`krusty` 纯内存渲染引擎、DORA 与漂移治理、存量负载无损导入 |
| 流水线 | `pipeline`（engine/executors）`native` | DAG 引擎、7 种执行器、原生构建 Job 与常驻 `buildkitd` 守护池客户端装配 |
| 集成 | `argocd` `gitops` `gitlab` `jenkins` `k8s` `registry` `sshclient` `webhook` `poller` | 外部系统客户端（含华为云 SWR HMAC 与 `crane` 同步、K8s 零读 SSA、SSH 主机部署）、状态轮询、Webhook 接收/重放防护 |
| 数据 | `repository` `model` `storage` `artifact` `artifactmigrate` `reencrypt` | GORM 仓储（36 个）、S3 双客户端、制品迁移对账、9 表密钥再加密 |
| 平台 | `leader` `graceful` `eventbus` `notification` `metrics` `config` `netguard` `ldap` | K8s Lease 选主、优雅排空、事件总线、IM 卡片通知、指标、配置强校验、SSRF 防护、LDAP |
| 质量 | `testdb` | 每包独立 schema 测试隔离（`ut_<pkg>`） |

## 14. 图索引

| # | 图 | 图型 | 所在节 |
|---|---|---|---|
| 1 | 系统上下文 | flowchart | §2 |
| 2 | 组件分层 | flowchart | §3 |
| 3 | 部署链路时序 | sequenceDiagram | §4 |
| 4 | 部署记录状态机 | stateDiagram | §5 |
| 5 | 审批链状态机 | stateDiagram | §5.1 |
| 6 | DAG 执行与租约接管 | sequenceDiagram | §6 |
| 7 | 构建工作流数据流 | flowchart | §7 |
| 8 | 存量应用接管流程 | flowchart | §8 |
| 9 | 核心 ER | erDiagram | §9 |
| 10 | K8s 部署拓扑 | flowchart | §10 |
| 11 | Compose 部署拓扑 | flowchart | §11 |
| 12 | 备份恢复与告警链 | flowchart | §12 |
