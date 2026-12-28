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
    git["GitLab（模板仓 / GitOps 值仓）"]
    registry["镜像仓库（Harbor / SWR / 私有 Registry）"]
    jenkins["Jenkins（可选构建引擎）"]
    argocd["ArgoCD（部署执行面）"]
    k8s["目标 K8s 集群（多环境登记）"]
    notify["钉钉 / 飞书 / 企业微信"]
    subgraph unideploy["UniDeploy 平台"]
        fe["Web UI"]
        be["Backend (Go)"]
    end

    user -->|"HTTPS"| fe
    user -->|"HTTPS / LDAP / OAuth"| be
    idp -->|"认证联合"| be
    be -->|"读写模板值 / Webhook"| git
    be -->|"构建产物拉取 / 凭证下发"| registry
    be -->|"触发构建 / 状态回调"| jenkins
    be -->|"创建/更新 Application、同步/轮询状态"| argocd
    be -->|"资源树 / Pod 日志 / Web 终端 / 原生构建 Job"| k8s
    argocd -->|"部署目标集群"| k8s
    be -->|"审批 / 结果通知（outbox 投递）"| notify
```

**关键假设**：ArgoCD 与目标集群一一登记；GitLab 既存模板仓也存 values；通知渠道仅出站（平台不接收 IM 指令）。

## 3. 组件分层（C4-L2/L3）

**图型**：flowchart 组件图。**说明**：backend 31 个内部模块按「接入层 → 业务层 → 执行层 → 数据层」分层，与 `backend/internal/` 目录一一对应。

```mermaid
flowchart TB
    subgraph access["接入层 handler / middleware / router"]
        http["REST API + SSE + WS"]
        mw["JWT 鉴权 · RBAC · 限流 · 审计 · netguard"]
    end
    subgraph biz["业务层 service"]
        apps["应用 / 环境 / 凭证"]
        deploy["部署 / 回滚 / 审批"]
        pipeline["DAG 流水线引擎 + 服务"]
        take["存量应用接管"]
        art["制品 / 仓库"]
        dash["仪表盘 / DORA"]
        authn["用户 / 角色 / Token / LDAP / OAuth"]
        audit["审计 outbox · 事件 outbox · 通知"]
    end
    subgraph exec["执行层"]
        native["native 构建器（K8s Job）"]
        bkit["buildkit"]
        gclone["git_clone"]
        shell["shell / ssh_deploy"]
        argo["argocd_deploy"]
        poller["部署状态轮询 / Webhook / reconciler"]
    end
    subgraph data["数据层"]
        pg[("PostgreSQL 15（55 迁移）")]
        redis[("Redis（票据 / 限流 / 锁 / jti 吊销）")]
        s3[("对象存储（工作区 / 制品 / 备份）")]
    end
    subgraph lead["Leader 周期任务（K8s Lease 选主）"]
        recover["部署/构建恢复 · 孤儿收敛"]
        dagtask["DAG 租约接管 · 审批过期"]
        outbox["outbox / 事件派发"]
        gc["保留清理 · 墓碑 GC · 工作区 GC"]
        rec["终态 reconciler · 环境探活"]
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

## 4. 部署链路时序（含目标镜像判定）

**图型**：sequenceDiagram。**说明**：一次生产部署从受理到收敛成功的完整时序；`recordReachedTargetImage` 统一三入口（轮询 / Webhook / reconciler）的目标镜像判定。

```mermaid
sequenceDiagram
    autonumber
    participant U as 用户
    participant API as Backend API
    participant DB as PostgreSQL
    participant AR as ArgoCD
    participant K as 目标集群

    U->>API: POST /deployments（tag + 原因）
    API->>DB: 授权校验（显式 is_production 权限）+ 受理落库 + 互斥占用
    alt 需要审批
        API->>DB: 建审批单（pending_approval）
        U->>API: 审批通过（ensureDecidable 守卫）
    end
    API->>DB: started_at CAS 首启 + 幂等键（dag:<node>:<attempt>）
    API->>AR: 创建/更新 Application（image.tag 参数）
    AR->>K: 同步工作负载
    loop 收敛（三入口共用 recordReachedTargetImage）
        API->>AR: 轮询 status / 接收 Webhook / reconciler 兜底
        AR-->>API: spec.image.tag + status.summary.images（live 镜像）
        Note over API: tag 命中 且 live 镜像含目标 tag 才收敛<br/>旧版本 Healthy 不算成功（发现 41 修复语义）
    end
    alt 收敛成功
        API->>DB: 终态 success + 事件 deployment.succeeded
    else Degraded / 超时
        API->>DB: 终态 failed（pollTimeout / reconciler）+ 事件 deployment.failed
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

**关键假设**：接管失败可重试且不产生第二条 Application；回滚接管应用后模板不可编辑。

## 9. 数据模型（核心 ER）

**图型**：erDiagram。**说明**：核心表关系（省略字段，只画关系）；迁移至 0068（含按环境 GitOps 绑定）。

```mermaid
erDiagram
    users ||--o{ user_identities : "OAuth issuer+subject 绑定"
    users ||--o{ api_tokens : "个人 Token（SHA256 落库）"
    environments ||--o{ applications : "多环境登记"
    applications ||--o{ application_gitops_bindings : "应用×环境 GitOps 绑定（0068）"
    environments ||--o{ application_gitops_bindings : "绑定归属环境（毕业不消失）"
    applications ||--o{ deployment_records : "发布记录"
    deployment_records ||--o{ deployment_events : "事件"
    applications ||--o{ artifacts : "制品（仓库软删同事务收敛）"
    pipeline_runs ||--o{ pipeline_run_nodes : "DAG 节点（快照/租约）"
    pipeline_runs ||--o{ pipeline_approvals : "节点审批（终态孤儿收敛）"
    deployment_records ||--o{ approvals : "部署审批链"
    audit_logs ||--o{ audit_outbox : "可靠 outbox（dedupe 幂等投递）"
    platform_events ||--o{ event_deliveries : "SSE / Webhook / 通知"
```

**关键假设**：`deployment_records.idempotency_key`（0054）唯一索引支撑创建幂等；`pipeline_runs` 租约三列（0053）支撑单执行者；审计/通知 outbox 均带终态 failed 指标与告警；`application_gitops_bindings`（0068）是 GitOps 配置权威源（应用 × 环境一行，主绑定兜底），毕业 = 绑定保留，仅显式「解除离开」删除本环境绑定。

## 10. 部署拓扑（K8s）

**图型**：flowchart 部署图。**说明**：生产推荐形态（`deploy/k8s/` Kustomize）：无状态双副本 + Lease 选主 + 有状态组件单副本 + 构建隔离。

```mermaid
flowchart TB
    subgraph cluster["目标 K8s 集群"]
        ing["Ingress（/api 反代，TLS）"]
        subgraph app["unideploy 命名空间"]
            fe["frontend Deployment（Nginx）"]
            be["backend Deployment ×2<br>grace 40s + preStop 6s + PDB"]
            lease["Lease 选主（leader 周期任务）"]
            nb["native-builder（独立 SA/RBAC/NetPol，Token 自动挂载关闭）"]
            bkc["build CronJob / Job"]
        end
        subgraph stateful["有状态组件（单副本，E6 决策项）"]
            pg[("PostgreSQL StatefulSet<br>TLS + hostssl-only")]
            rd[("Redis")]
            mn[("MinIO<br>unideploy-workspace / unideploy-artifacts")]
        end
        subgraph ops["运维面"]
            backup["backup CronJob（rclone→S3）"]
            restore["restore Job（s3:// 恢复）"]
            np["NetworkPolicy（CNI 需支持，kindnet 不生效）"]
        end
        prom["Prometheus / Alertmanager / Grafana"]
    end
    users["用户"] --> ing
    ing --> fe --> be
    be --> pg
    be --> rd
    be --> mn
    be --> nb
    nb --> bkc
    backup --> mn
    restore --> pg
    prom --> be
```

**关键假设**：backend 2 副本起；Postgres/Redis/MinIO 单副本可用性决策在 E6（生产）未闭，UAT 接受；构建 Pod 网络边界需支持 NetworkPolicy 的 CNI。

## 11. 部署拓扑（Docker Compose）

**图型**：flowchart 部署图。**说明**：单机形态（`deploy/docker-compose.yml`），适合 UAT/小规模；8 个服务 + 凭证缺省拒绝启动。

```mermaid
flowchart TB
    subgraph compose["docker compose（单机）"]
        fe80["unideploy-frontend :80"]
        be8081["unideploy-backend :8081"]
        mgmt["unideploy-mgmt（管理侧车）"]
        pg[("postgres :5432<br>TLS hostssl-only")]
        rd[("redis（requirepass）")]
        mn[("minio :9000")]
        prom["prometheus"]
        am["alertmanager"]
        graf["grafana"]
    end
    user["用户"] --> fe80 --> be8081
    be8081 --> pg
    be8081 --> rd
    be8081 --> mn
    be8081 --- mgmt
    prom --> be8081
    prom --- am
    graf --- prom
```

**关键假设**：compose 内置凭证走 `${VAR:?}` 拒绝启动；数据库 TLS 推荐 verify-full；该形态不做 HPA。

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

## 13. 模块地图（backend/internal）

| 分层 | 模块 | 职责 |
|---|---|---|
| 接入 | `router` `handler` `middleware` `docs` | 路由/处理器、JWT+RBAC+限流+审计、WS 票据、Swagger |
| 业务 | `service` `dashboard` `takeover` | 部署/审批/回滚/恢复、DORA、存量接管 |
| 流水线 | `pipeline`（engine/executors）`native` | DAG 引擎、5 种执行器、原生构建 Job 装配 |
| 集成 | `argocd` `gitops` `gitlab` `jenkins` `k8s` `registry` `webhook` `poller` | 外部系统客户端、状态轮询、Webhook 接收/重放防护 |
| 数据 | `repository` `model` `storage` `artifact` `artifactmigrate` `reencrypt` | GORM 仓储、S3 双客户端、密钥再加密 |
| 平台 | `leader` `eventbus` `notification` `metrics` `config` `netguard` `ldap` | 选主、事件总线、通知、指标、配置强校验、SSRF 防护、LDAP |
| 质量 | `testdb` `testsupport` | 每包独立 schema 测试隔离（ut_<pkg>） |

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
