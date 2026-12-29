# UniDeploy v2.0 全栈架构重构与产品演进正式方案

> **文档状态**：九轮全库源码/迁移/Kustomize/覆盖率逐行终审封版（2026-12-25）
> **适用基线**：由 `v1.4.0`（UAT）平滑重置升级至 `v2.0` 正式生产投产基线
> **关联文档**：[ARCHITECTURE.md](ARCHITECTURE.md) · [PLATFORM_SNAPSHOT.md](PLATFORM_SNAPSHOT.md) · [UAT_LAUNCH_PLAN.md](UAT_LAUNCH_PLAN.md) · [PRODUCTION_READINESS_PLAN.md](PRODUCTION_READINESS_PLAN.md)
> **影响边界声明**：本次 GitOps 重构仅作用于 `env_type = gitops`（Kubernetes 环境）；现有的 `env_type = host`（Docker 主机 SSH 部署链路及前端 `Host*` 面板）保持独立运行，不受影响。

---

## 0. 重构背景与核心演进动因

1. **消除共享 Helm 基础模板的全局爆炸半径**：`v1.4.0` 中所有接入/接管应用均实时引用 GitLab 配置仓 `main` 分支下的公共 `templates/{java-springboot,go-generic,node-generic,generic}` 目录并开启 `selfHeal: true`；公共模板一处微小改动（标签、缩进、默认判空）即可能波及全网已上线应用甚至触发意外滚动重启。
2. **终结通用 Helm 模板对异构存量 YAML 的“抽象泄漏”**：为无损反推 Rancher、手工 YAML 与各类 Webhook 注入负载，`reverse.go` 与 `_base/templates/deployment.yaml` 被迫堆砌 `selectorOmitApp`、`metaOmitApp`、`podOmitApp`、`extraSpec` 等私有方言开关；同时 `imagePullSecrets[0].name`、`replicaCount` 等 `helm.parameters` 强耦合特定 Chart 变量名，存在静默失效风险。
3. **日常高频写边界与全量托管面权责对齐**：平台日常 95% 的高频变更集中在**镜像版本、副本数、资源配额（Request/Limit）、环境变量与滚动重启**，无需为改 3 个字段而强行把 200+ 个 K8s 字段翻译成私有 `values.yaml`。
4. **趁投产前窗口一步到位清偿模型与部署债**：趁尚未正式投产且 UAT 数据可重建，一并解决**单中心 ArgoCD 管多集群拓扑、目标集群最小 RBAC 权限冲突、双 JSONB 绑定与“毕业”状态机冗余、CI 构建配额失配与冷构建无缓存、以及平台自身单机 Compose / K8s 一键安装与内外置中间件可插拔**问题。

---

## 1. 核心架构定调与 Kustomize 精确读写契约

### 1.1 总体设计原则

**彻底废除共享 Helm 基础模板（`templates/*`）与 `values` 反推层**（Helm 仅保留给未来用户“源码仓自带复杂现成 Chart”的外部透传选配场景，平台内部微服务彻底去 Helm 化）。保留现有成熟的 **ArgoCD 同步执行面与三入口状态收敛底座**（5s 轮询 / Webhook / Reconciler、DAG 租约代次 fencing、部署幂等键、多级审批链、可靠 Outbox），将 K8s 环境下的**新建应用**与**存量导入（原接管）**统一收敛为 **「单应用自包含原生 K8s YAML + Kustomize 局部覆盖 + ArgoCD（标准三路合并 Apply + `RespectIgnoreDifferences=true` + `PruneLast=true`）」**。

```mermaid
flowchart LR
    subgraph ui["前端 Web UI（全局与环境职责分离）"]
        createUI["新建应用 / 存量导入工作台"]
        envUI["环境运行配置<br/>（副本 / Request+Limit / Env / 探针 / 配置文件 / 滚动重启）"]
        pubUI["发布与晋升<br/>（默认手动触发 + 可选环境控版门禁）"]
    end

    subgraph git["GitLab 配置仓（提交前经后端 krusty 内存试渲染校验）"]
        dir["envs/&lt;env&gt;/&lt;app&gt;/（环境一级置顶）<br/>├── deployment.yaml（显式 namespace + 环境头注释）<br/>├── service.yaml / ingress.yaml（可选访问入口）<br/>├── configs/*（configMapGenerator 哈希联动）<br/>└── kustomization.yaml（平台日常高频读写层）"]
    end

    subgraph plane["执行与控制面"]
        argo["ArgoCD Application（默认不挂级联 Finalizer）<br/>destination: env.ArgoCDDestinationServer<br/>RespectIgnoreDifferences + PruneLast"]
        ssa["平台窄权限 K8s SSA<br/>（仅加密下发 PullSecret / 业务 Secret，不落 Git）"]
    end

    createUI --> dir
    envUI --> dir
    pubUI --> dir
    envUI -.->|"AES-256-GCM 落库后直推集群"| ssa
    dir --> argo
```

### 1.2 `envs/<env>/<app>/kustomization.yaml` 标准契约

```yaml
# ============================================================================
# [UniDeploy Managed] 环境: prod (生产环境) | 目标集群: hwc-prod-k8s | Namespace: mall-prod
# 平台应用: order-service | 集群负载: Deployment/order-service-prod
# 警告: 本目录仅作用于 [prod] 环境，请勿与其他环境混淆！
# ============================================================================
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization

resources:
  - deployment.yaml
  # - service.yaml / ingress.yaml（若开启访问入口或导入伴生资源）

# 可选配置文件：内容变更自动生成新哈希后缀 ConfigMap 并触发滚动更新，随 Git 原子回滚
# configMapGenerator:
#   - name: order-service-config
#     files:
#       - configs/application.yml

patches:
  - target:
      group: apps
      version: v1
      kind: Deployment
      name: order-service-prod   # 对应绑定表 workload_name，支持各环境 Deployment 异名
    patch: |-
      apiVersion: apps/v1
      kind: Deployment
      metadata:
        name: order-service-prod
      spec:
        # 注意：若该负载关联 HPA（或用户开启副本免管），此处必须省略 replicas 字段，
        # 并在 ArgoCD ignoreDifferences 中自动免管 /spec/replicas，避免与 HPA 抢副本数！
        replicas: 2
        template:
          metadata:
            annotations:
              # 注意：首次存量导入时严禁注入 restartedAt（保证首同步 Pod 零重启）！
              # 仅在用户点击「一键滚动重启」或「同名浮动 Tag 强制重发」时才写入/更新此时间戳。
              kubectl.kubernetes.io/restartedAt: "2026-12-24T16:30:00Z"
          spec:
            imagePullSecrets:
              - name: unideploy-regcred-order-service
            containers:
              - name: order-service   # 精准锚定 target_container（不用顶层 images:，防误改同镜像 initContainer/Sidecar）
                image: "harbor.example.com/team/order-service:v1.4.2" # 生产带 Digest 时写 repo:tag@sha256:...
                resources:
                  requests:
                    cpu: 100m
                    memory: 512Mi
                  limits:
                    cpu: 500m
                    memory: 1Gi
                envFrom:
                  - secretRef:
                      name: order-service-secret   # Git 仅存 Secret 引用名，绝不存明文/base64 密码
                env:
                  - name: SPRING_PROFILES_ACTIVE
                    value: "prod"
                  # 注意 1：若基线中同名变量原本使用 valueFrom，改为字面值时必须同时输出 valueFrom: null，否则 K8s 报 422 互斥错误
                  # 注意 2：当用户删除 deployment.yaml 基线中已有的环境变量时，必须显式输出 $patch: delete
                  # - name: LEGACY_ENV_KEY
                  #   $patch: delete
```

### 1.3 Kustomize 读写与 ArgoCD 生命周期的 8 条工程实现铁律

1. **容器级精准镜像覆盖（禁用顶层 `images:` 与顶层 `namespace:`）**：
   - Kustomize 顶层 `images:` 会按镜像名全局替换同目录下所有容器（含共用同一镜像的 `initContainers` 或 Sidecar），且在原 `deployment.yaml` 为裸 `@sha256` 无 Tag 形态时易匹配失效；统一在 `containers: [{name: <target_container>, image: ...}]` 内覆盖，100% 精准命中目标主容器。
   - `kustomization.yaml` 顶层不写 `namespace:` 转换器，由资源自身与 ArgoCD `destination.namespace` 控制。
2. **存量导入“首同步零重启”铁律与清洗规范（防 `client-go` 空 `TypeMeta`）**：
   - **首同步零差异**：存量导入首次生成 `deployment.yaml` + `kustomization.yaml` 时，**严禁注入 `restartedAt` 注解或未绑定的 `imagePullSecrets`**，确保 `krusty` 试渲染出的 `spec.template` 与现网 live `Deployment.spec.template` 等价，保证导入并同步时**现网运行中的业务 Pod 0 重启**。
   - **显式回填 `TypeMeta`**：`client-go` `Get()` 返回的 Go 结构体 `TypeMeta` 默认为空，序列化落盘前必须显式赋值 `apiVersion: apps/v1` 与 `kind: Deployment`（伴生 `Service`/`Ingress` 同理）。
   - **剥离运行时元数据与修正已纳管扫描口径**：统一剔除 `status`、`metadata.managedFields`、`metadata.uid`、`metadata.resourceVersion`、`metadata.generation`、`metadata.creationTimestamp`、`metadata.selfLink`，以及顶层注解 `kubectl.kubernetes.io/last-applied-configuration` / `deployment.kubernetes.io/revision` / `argocd.argoproj.io/tracking-id` 与顶层标签 `app.kubernetes.io/instance`、`argocd.argoproj.io/instance`（现网已有的 `checksum/*` 注解继续自动纳入 `ignoreDifferences` 免管）。**同时成对修正 `k8s/deployment_find.go` 的 `hasManagedLabel` 与 `takeover/scan.go` 的 `hasInstanceLabel`（并下线 `scan.go` 旧 `MatchTemplate`）：仅检查 ArgoCD 实存 Application 与 Deployment 顶层 `metadata`，不再因 `spec.template.labels`（Pod 模板）中静态遗留的 `app.kubernetes.io/instance` 误判“已纳管”（确保 UAT 第四步不动 Pod 模板标签、第六步重纳管 100% 顺畅扫描通过）；且所有 v2.0 新创建的 ArgoCD `Application` 统一打上 `app.kubernetes.io/managed-by: unideploy` 标准标签便于精确识别。**
3. **基线字段“删除/置空”与 `env` 互斥语义**：
   - 删除基线已有环境变量必须写入 `{$patch: delete}`；
   - 将已有 `limits.cpu/memory` 改为“不限制”时，必须显式输出 `cpu: null`（或追加 JSON 6902 `op: remove`）；
   - 基线中带 `valueFrom` 的引用型环境变量在 UI 显式标识区分；若确认切换为字面值 `value`，Patch 必须携带 `valueFrom: null`，防止 K8s 报 `422 may not specify more than 1 of value, valueFrom`。
4. **ArgoCD 同步策略（默认采用「标准三路合并 Apply + `PruneLast=true`」，不盲开全局 `ServerSideApply`）**：
   - **规避存量 SSA 删字段死循环**：存量负载在现网 `metadata.managedFields` 中仍带有历史 `kubectl-client-side-apply` / `rancher` 所有权；若盲开 ArgoCD `ServerSideApply=true`，未变更字段会形成双 Manager 共同持有（Co-ownership），后续删除环境变量或清空 Limit 时旧 Manager 仍占着所有权不放，导致 K8s 拒绝删除、ArgoCD 陷入永久 `OutOfSync` 死循环。因 Git 已存完整 `deployment.yaml` 基线，采用标准 Apply + `RespectIgnoreDifferences=true` 即可干净增删字段，且 100% 兼容现有 `drift_attribution.go` 归因。
   - **标配 `PruneLast=true`**：配合 `configMapGenerator` 滚动更新时，等新哈希 ConfigMap 与新 Pod 完全同步健康后，最后一步才清理旧哈希 ConfigMap，防止滚动途中旧 Pod 重启或回退报 `configmap not found`。
5. **写入前后端纯内存 Kustomize 试渲染门禁（`krusty`）**：
   - 后端直接集成 Go 官方库 `sigs.k8s.io/kustomize/api/krusty`（内存文件系统 `MakeFsInMemory()` 毫秒级渲染，无需往后端镜像装外部 CLI 二进制）——既生成发布/审批单的**最终渲染态 YAML Diff**，更在**每次写 GitLab 前先做内存试渲染校验**，合并或语法非法直接 `400` 拦截在落 Git 之前。
6. **默认非级联删除保护与「先摘 ArgoCD → 再清 Git 目录」标准解绑序**：
   - 所有 ArgoCD `Application` 默认均**不挂载** `resources-finalizer.argocd.argoproj.io`（默认删平台应用/单环境解绑 = 仅解除纳管，现网业务 Pod 100% 保留）；仅当管理员在删除弹窗显式勾选高危“同时销毁集群内运行的工作负载”并二次确认时，后端才传 `cascade=true`。
   - 删除应用或单环境解绑时，严格按 **「① 先摘除 ArgoCD `Application` 并校验 CR 已不存在（防 `prune` 误删业务 Pod）→ ② 再提交 Git Commit 清理 GitLab 对应 `envs/<env>/<app>/` 目录」** 顺序执行，防止后续同名应用重建或重新接入该环境时读到残留脏 YAML。
7. **HPA 存量应用从“硬阻断”升级为“安全兼容纳管”**：
   - 检测到目标 Deployment 存在关联 HPA 时，允许以“HPA 副本托管态”导入——Kustomize patch 省略 `replicas` 字段、UI 副本输入框置灰提示“由集群 HPA 动态接管”，并自动向 ArgoCD `Application` 注入 `/spec/replicas` `ignoreDifferences`（HPA 探测权限缺失时依然保持 fail-closed 安全拦截）。
8. **明文敏感环境变量护栏持续生效**：
   - 无论是存量导入扫描还是运行配置新增普通 `env`，继续强制复用现有的敏感键名与连接串 URI / JVM 内联密钥拦截护栏，防止明文密码进入 GitLab，强制引导敏感项走平台加密 `Secret` 下发。

### 1.4 GitLab 配置仓「按环境绝对分明」4 层零混淆规范

为彻底杜绝旧版 `apps/<app>/values.yaml`（无环境层级）与 `apps/<env>/<app>/values.yaml` 混排、单文件看不出所属环境及 Commit 记录无环境标识导致的误改风险，v2.0 建立 **4 层环境强隔离契约**：

1. **目录结构强制「环境一级置顶（`envs/<env>/<app>/`）」**：
   - 统一采用语义鲜明的 `envs/<环境编码>/<应用名>/` 目录树（如 `envs/dev/order-service/`、`envs/uat/order-service/`、`envs/prod/order-service/`），仓库内**零公共 `templates/` 目录、零无环境根目录文件**。
   - **分支模式下路径不降级**：即便开启按环境分分支（如 `env/dev`、`env/uat`），分支内部依然强制保留 `envs/<env>/<app>/` 完整路径（绝不简写为根路径 `<app>/`），确保任何人在 IDE、MR 文件列表或终端看到文件路径即可 100% 识别环境。
   - **生产环境可选独立配置仓**：配合生产独立 ArgoCD，支持非生产绑定 `gitops-nonprod.git`、生产绑定独立 `gitops-prod.git`（从 GitLab 仓库权限层彻底隔离研发与生产发布面）；同仓模式下亦严格锁定在 `envs/prod/` 子树下。
2. **YAML 单文件内置「环境身份头横幅」+ 显式 `metadata.namespace` 与顶层环境注解**：
   - 平台写入的每个 `deployment.yaml`、`service.yaml`、`ingress.yaml`、`kustomization.yaml` 顶部自动生成醒目只读横幅（注明 `环境 / 目标集群 / Namespace / 平台应用 / 集群负载名`）。
   - `deployment.yaml` 及伴生资源顶层**显式写入 `metadata.namespace: <目标环境真实NS>`** 及顶层注解 `unideploy.io/environment: "<env>"`、`unideploy.io/application: "<app>"`（仅写顶层 `metadata`，不触碰 `spec.template`，满足存量导入 0 重启铁律），即使将单文件下载到本地对比也绝不会看串环境。
3. **Git Commit 提交信息强制 `[<env>/<app>]` 前缀**：
   - 所有平台落库的 GitLab Commit Message 统一格式为 `<action>(<env>/<app>): <summary> by <operator>`（例如 `init(uat/order-service): onboard workload in namespace mall-uat by xavier`、`deploy(prod/order-service): update image to v1.4.2 by alice`、`rollback(prod/order-service): restore directory to commit a1b2c3d by ops`），Git 历史审计按环境一眼分明。
4. **前端 YAML 面板常驻完整路径与环境强色标**：
   - `DeploymentTemplatePanel.tsx` 与发布 Diff 弹窗顶部常驻显示 `仓库名 / 分支 / envs/<env>/<app>/<file>.yaml` 面包屑及环境强色标徽章（`PROD` 红色高危边框、`UAT` 橙色、`DEV/TEST` 蓝绿色），防止多浏览器页签切换时误操作。

---

## 2. 后端与 K8s 底座整改清单（15 项）

| 优先级 | 编号与整改项 | 现状痛点与风险 | 确定改造方案 |
| :--- | :--- | :--- | :--- |
| **P0** | **1. 废除公共 Helm 模板，切换 Kustomize 并重构删除校验、双层漂移回填与 `selfHeal` 开关** | 公共 `templates/*` 爆炸半径大；`deployment_observe.go`、`drift_backfill.go`、`configSnapshotSyncer` 及 `application_service.go`（`verifyLiveCleanupArgoApp`/`liveCleanupGitClient` 校验 `helm.valueFiles` 与硬编码 `"templates/generic"`）存在隐蔽 Helm 耦合；且切 Kustomize 后若漂移回填仅写 `deployment.yaml` 会被 `kustomization.yaml` 旧 patch 反向覆盖继续 `OutOfSync`。 | ① 移除公共 `templates/*`，落盘 `deployment.yaml` + `kustomization.yaml`（写入前经 `krusty` 内存试渲染校验），ArgoCD 标配 `RespectIgnoreDifferences=true` + `PruneLast=true`，并在环境页 `GitOpsSourceCard` 暴露显式 **`selfHeal` 自动自愈开关**；<br>② 同步改造 `deployment_observe.go`、`application_deployment_config_sync.go` 及 `application_service.go`/`repository/application_deletion.go`（删应用/解绑改为核验 `spec.source.path == "envs/<env>/<app>"`，移除 `helm.valueFiles` 与 `"templates/generic"` 判断）；`drift_backfill.go` 升级为**「`kustomization.yaml` + `deployment.yaml` 双层协同回填 + `krusty` 终态零差异校验」**（生产回填同样纳入配置审批单）。 |
| **P0** | **2. 解耦 ArgoCD 多集群目标地址与 `AppProject`（含同实例多环境漂移精确归属）** | 硬编码 `https://kubernetes.default.svc` 且默认将 `spec.project` 设为 `env.Name`（新装/单中心 ArgoCD 默认仅有 `default` Project 会直接报错）；`dashboard/drift.go` 仅按 `env.K8sClusterURL` 或后缀猜测归属，在同 ArgoCD + 同线下集群分 Namespace 多环境下会重复归属或误判，且同实例被重复拉取 N 次列表。 | ① `environments` 表新增 `argocd_destination_server`（默认 `https://kubernetes.default.svc`）与 `argocd_project`（默认 `"default"` 开箱即用，并在环境「测试连接」中预检 Project 存在性及 Destination 授权）；<br>② ArgoCD `Application` 顶层统一打上 `unideploy.io/environment-id` 与 `unideploy.io/application-id` 标签；更新 `dashboard/drift.go` 优先按 `application_gitops_bindings` 权威表 + CR 标签精确归属环境，并按 `normalize(argocd_url)` 合并共享 `driftCache` 单次拉取。 |
| **P0** | **3. 修复目标集群最小 RBAC 全权限对齐、新建 Namespace 时序与 Secret 零读权限 SSA 归属保护** | 对照 `deploy/k8s/target-cluster-rbac.yaml` 实查：① 缺 `secrets` 写权限导致 `pull_secret.go` 必 `403`；② 完全删 `Namespaces.Create` 会在新 NS 首次发版时早于 ArgoCD 报 `404` 死锁；③ 现有 `pods` 缺 `"delete"`（单 Pod 重建会 `403`）、完全缺 `services` 与 `networking.k8s.io/ingresses`（伴生导入与访问入口探测会 `403`）；④ 旧 `Update` `managedFields` 会使新 SSA `Force: false` 报 `409`。 | ① `target-cluster-rbac.yaml` 精确对齐最小权限：对 `secrets` 仅授 `["create", "patch"]`（**对 `secrets`/`configmaps` 保持 0 读权限**），`namespaces: ["get", "list", "create"]`（受 `allow_create_namespace` 控制），`pods: ["get", "list", "delete"]`，`services` 与 `networking.k8s.io/ingresses: ["get", "list"]`，`statefulsets/replicasets/cronjobs/horizontalpodautoscalers: ["get", "list"]`，`metrics.k8s.io/pods: ["get", "list"]`；<br>② 用户业务 Secret 严守 SSA `FieldManager: "unideploy-app-" + app.ID` 且 `Force: false`（跨应用同名原生 `409` 防覆盖）；全局唯一一对一前缀 `unideploy-regcred-<appName>` 支持 `Force: true` 平滑接管旧 `Update` `managedFields`；`RefreshRegistryPullSecrets` 改查绑定表。 |
| **P0** | **4. 成对管理资源 `requests` 与 `limits`** | 只管 `limits` 导致新建应用 `requests=limits` 浪费宿主机调度容量，存量应用受 `limit >= request` 限制无法缩容。 | 接口、快照与 Kustomize patch 成对管理 `cpu_request` / `memory_request` / `cpu_limit` / `memory_limit`（UI 提供合理超卖比预设档位，置空时显式 `null`/`remove` 清除基线旧值）。 |
| **P0** | **5. 解除生产/审批环境“无法改配额与配置”死锁（`Config-Change Deployment` + 乐观锁 + 外部 Git 留痕）** | `valuesProdEditGate` 对 `is_production` / `require_approval` 环境一刀切 `403` 禁止保存配额与 YAML，而标准发布弹窗仅能改 `image_tag`，导致生产环境在平台内完全无法扩缩容、调内存或改环境变量；且缺少外部直改 GitLab 的历史留痕。 | ① 免审批环境保存运行配置/YAML/滚动重启直写 GitLab 并自动落 `change_type = config / restart` 部署记录；**生产或需审批环境生成带待变更文件快照（`pending_files`）与 `krusty` 渲染 Diff 的 `pending_approval` 记录（非镜像变更单自动继承填入当前生效 `image_tag` 保持 `ExpectedVsActualCard` 与回滚基线兼容；批准前绝不写 GitLab，批准瞬间携带 `base_commit_sha` 乐观锁提交 GitLab）**；<br>② 全配置写接口强校验 `base_commit_sha` 防多人并发覆盖；`configSnapshotSyncer` 识别非平台提交时自动写入 `trigger_source = external_git` 变更溯源记录（DORA 大盘自动排除只读外部同步与休眠停机）。 |
| **P0** | **6. 修复 `notification_outbox` PostgreSQL `UUID` 类型炸弹并补齐通知卡片深链** | `model/notification_outbox.go` 将 `deployment_id` 定义为强类型 `type:uuid`，写入漂移告警聚合键 `"drift:<env>:<app>"` 在真实 PostgreSQL 必报 SQL 类型语法错误。 | ① `0085` 迁移（接续当前最新 `0084`）将 `notification_outbox.deployment_id` 拓宽为 `VARCHAR(255)`（或拆出 `aggregate_key` 并允许 `deployment_id` 可空）；<br>② 补齐企微 / 飞书 / 钉钉 Webhook 卡片模板及 `external_url` 深链直达（一键跳审批抽屉或失败诊断页）与测试发送接口。 |
| **P0** | **7. 生产 Pod 只读排障与高危 `exec` 解耦 + 补齐 `--previous` 崩溃日志 / `initContainers` / 单 Pod 重建 / 实时资源水位** | `pod_handler.go` 用默认 `false` 的 `prodOpsEnabled` 将生产只读看日志与事件一刀切封死；`AppLogs` 不支持 `previous`（`CrashLoopBackOff` 看不到上次崩溃堆栈）、缺 `initContainers`、缺单异常 Pod 驱逐重建；且 Pod 列表无实时 CPU/内存实际用量参考。 | ① **读写分离**：生产环境只读日志与 K8s Events 正常按 RBAC `pods:logs` + 应用成员归属放行；高危 `pods:exec` 终端与网络探测保留独立开关（生产默认关闭 + 会话审计）；<br>② `AppLogs` 新增 `previous=true`；`PodSummary` 补齐 `init_containers` 并**以 `<=1.5s` 最佳努力非阻塞读取集群 `metrics.k8s.io/v1beta1` 实时 CPU/内存水位（未装 `metrics-server` 或无权限时静默置空优雅降级，绝不阻塞 Pod 列表）**；新增校验 Deployment 归属的 `DELETE .../pods/:ns/:name` 单实例安全驱逐重建并落审计。 |
| **P1** | **8. 砍掉冗余双 JSONB 绑定与“毕业”状态机** | `applications.takeover`、`applications.gitops` 与 `application_gitops_bindings` 三处冗余，毕业逻辑沉重且易出跨环境 Bug。 | 存量导入回归一次性向导；彻底删除 `takeover`/`gitops` 两列 JSONB 与整套毕业代码（含 `graduationReconciler` Leader 任务），仅以 `application_gitops_bindings` 表为唯一事实源（含 `origin`、`auto_sync`、`hpa_managed`）。 |
| **P1** | **9. 解耦平台应用名与集群 Workload 名（含软删/空串安全唯一索引、跨环境防撞与全调用点替换）** | 强假设 `app.Name == Deployment.metadata.name`，异名服务无法归拢晋升；`0068` 表未防重复绑定同一集群负载（且 GORM 软删除或创建期默认空串 `''` 下普通唯一索引会误报冲突），共享 ArgoCD 超长截断或连字符拼接歧义会撞名。 | ① `application_gitops_bindings` 新增 `workload_name`，在创建/绑定/导入时**立即回填非空 `workload_name` 与 `argocd_application`**，并建立部分唯一索引 `UNIQUE(environment_id, namespace, workload_kind, workload_name) WHERE deleted_at IS NULL AND workload_name <> ''` 与 `UNIQUE(environment_id, argocd_application) WHERE deleted_at IS NULL AND argocd_application <> ''`；服务层额外强校验**同一 `argocd_url` 下跨环境 `argocd_application` 全局唯一**、**同一目标 K8s 集群下跨环境禁止绑定相同 `(namespace, workload_kind, workload_name)`**；`ArgoCDApplicationName` 63 字符截断时**仅截断前缀 `<appName>` 并固定保留尾部 `-<hash6>-<envName>`**；<br>② 全量替换 K8s 查询处的裸 `app.Name`：覆盖 `deployment_observe.go`、`deployment_workload.go`（资源树/事件/日志）、`pod_service.go`、列表 `RuntimeStatus` 聚合及 `drift_attribution.go`。 |
| **P1** | **10. 发版前目标仓库「镜像真实存在性预检」+ 堵住浮动 Tag“假成功”与生产 `:latest`** | 外部 CI 推送镜像在平台表无记录，或历史镜像被 Harbor GC 清理后盲写 GitLab 会直接引发线上 `ImagePullBackOff`；同名浮动 Tag 重发时 Git 无变更不重启 Pod。 | ① 写 GitLab 前（含审批通过执行前）调目标环境 Harbor/SWR 凭证执行轻量 `HEAD Manifest` 预检，确认镜像真实存在才落库；镜像候选接口融合平台构建制品与远端仓库实时 Tag 列表（含 Digest）；<br>② 生产拦截 `:latest` 并支持 `@sha256:...`；非生产同名 Tag 重发或 `Force=true` 自动更新 `restartedAt` 触发真实滚动拉取。 |
| **P1** | **11. 补齐「一键滚动重启」与非生产「一键停机休眠（Scale to 0）及原副本恢复」** | 缺少安全滚动重启入口；测试/UAT 大量闲置微服务白占内存或需临时停消费，缩为 0 后难以记住原副本数且易在大盘误报故障红灯。 | ① 新增「一键滚动重启」（更新 `restartedAt` 走 ArgoCD 同步）；<br>② 绑定表记录 `last_nonzero_replicas`，支持一键休眠停机（`replicas: 0`）与按原副本数一键恢复，休眠态单独标识不计入异常红灯。 |
| **P1** | **12. 收口「项目组批量继承 × 应用成员 × 环境级别」三级权限矩阵** | 微服务超 50 个后扁平列表难管理、新成员入组需逐个应用加权限；且应用研发对所有非生产环境权限相同，在 QA 控版的 UAT 下易误改配额。 | ① 引入轻量「项目/业务组（`project_groups` + `project_group_members`）」，`applications.project_id` 可空（`ON DELETE SET NULL` 绝不级联删应用），用户有效应用角色取 `max(应用直属角色, 项目组继承角色)` 实现按组一键批量授权；<br>② 统一收口 `CanOperateAppInEnv(user, app, env, action)`，与环境级可选角色限制联动，统一管控发版、运行配置、YAML、滚动重启与单 Pod 重建。 |
| **P1** | **13. 基础设施凭证（镜像仓 / GitLab / Kubeconfig）引用反查、到期预警与 PullSecret 批量补推** | GitLab PAT 或 Kubeconfig 证书半夜静默过期会导致全线发版瘫痪；删/改凭证时看不清关联影响面及集群 `PullSecret` 同步成败。 | 凭证/GitLab 仓/环境表增加可选 `expires_at`（提前 7 天首页与通知预警）及被引用应用/环境反查接口；镜像凭证提供一键重推全部关联集群 `PullSecret` 并返回逐项同步回执。 |
| **P1** | **14. 细化 GitOps 仓库分布式锁粒度** | `lockGitOpsRepo(repoURL)` 全仓单锁串行，应用多时开发测试发版会排队阻塞生产发版。 | 支持环境级配置分支（如 `env/dev`、`env/prod`），锁粒度细化为 `lock(repoURL + "#" + revision)` + 分支 HEAD 冲突轻量重试。 |
| **P2** | **15. 显式锚定主容器、双向树 Diff 整目录回滚预览与多负载 `workload_kind` 扩展预留** | 多容器默认改 `containers[0]` 有误改风险；原 `RestoreValues` 仅恢复单文件且回滚前看不到配置变化 Diff；写死仅支持 `Deployment`。 | `application_gitops_bindings` 新增 `target_container` 与 `workload_kind`（一期默认 `Deployment`；Kustomize patch 生成器动态映射 `apiGroup` 与 PodTemplate 路径，零架构返工预留三期 `StatefulSet` 与 `batch/v1 CronJob`[含页面手动立即触发单次 Job]）；回滚支持「仅回滚镜像」与「双向 Git Tree Diff 整目录完整还原」双模式并提供 `krusty` 回滚预览 Diff 接口。 |

---

## 3. CI 原生构建（Native BuildKit）底座加固清单（4 项）

| 优先级 | 整改项 | 现状问题 | 确定改造方案 |
| :--- | :--- | :--- | :--- |
| **P0** | **16. 修复构建命名空间 `ResourceQuota` 与单次构建内存失配** | `native-builder.yaml` 上限 `limits.memory: 16Gi`，但 `native/job.go` 单次硬编码 `Limit 8Gi`，导致第 3 个并发构建必报 Quota 拒绝失败。 | 同步调大 `native-builder.yaml` 配额；构建规格分档（小 `1C/2Gi`、中 `2C/4Gi`、大 `2C/8Gi`）；配额满时在平台侧排队等待而非直接标红失败。 |
| **P1** | **17. 开启 BuildKit 自适应远端镜像层缓存（Harbor / 华为云 SWR 双适配）** | `buildkit-cache` 仅用临时 `emptyDir` 且未开远端缓存，每次均为 100% 冷构建（慢 5～10 倍）；且华为云 SWR 经典版不支持独立的 `type=registry` OCI Cache Manifest。 | 按目标凭证类型自适应：**自建 Harbor 默认启用 `--export-cache=type=registry,ref=<repo>:buildcache,mode=max`；华为云 SWR（`huaweicloud_swr`）自动切换为 `--export-cache=type=inline`（配合 `--import-cache=type=registry`）**，并提供流水线缓存关闭降级开关。 |
| **P1** | **18. 收紧构建特权边界、清理硬编码域名与构建节点 `ephemeral-storage` 围栏** | `git-clone` 多余开启 `Privileged: true`；构建 Pod 缺专用节点调度；源码写死开发 Harbor 域名；集中到测试集群构建后临时卷突发易触发宿主机 `DiskPressure`。 | `git-clone` 改用 Pod `fsGroup/runAsUser: 1000`；支持构建节点 `nodeSelector` + `tolerations`；清理 `job.go` 硬编码域名；在 `unideploy-builds` 配额中补充 `ephemeral-storage` 上限保护宿主磁盘。 |
| **P2（三期演进）** | **19. 从“单次特权 BuildKit Pod”平滑演进至“常驻 `buildkitd` Daemon 服务池”（对标大厂/竞品最佳实践）** | 单次 Job Pod 模式虽隔离简单且闲时零消耗，但每次需拉起特权容器并走远端网络拉缓存。 | **Batch 1 保持单次 Job Pod 模式稳定落地**（维持 `native-builder.yaml` `persistentvolumeclaims: "0"` 围栏）；**Batch 3 提供可选的常驻 `StatefulSet` `buildkitd` 守护进程池模式**（开启时在测试构建集群对应放开 `persistentvolumeclaims` 配额挂载本地 SSD PVC 层缓存），流水线构建任务 Pod 降级为**零特权（`privileged: false`）**轻量客户端通过 `buildctl --addr tcp://buildkitd:1234` 提交构建，兼具秒级冷启动、本地磁盘高速缓存与任务容器零特权安全。 |

---

## 4. 代码资产保留、重构与清理下线模块对照总表

| 处理类别 | 涉及目录 / 核心文件 | 具体处置策略 |
| :--- | :--- | :--- |
| **100% 核心保留**<br>（不动架构筋骨） | `internal/pipeline`（DAG 引擎、租约 fencing、`argocd_deploy` 等 7 执行器）、多级审批中心、`internal/ldap` & OAuth2 & RBAC、`internal/eventbus` & 审计/通知 Outbox、`internal/netguard`（SSRF 防护）、5s 轮询 + Webhook + Reconciler 收敛骨架、DORA 大盘、`host_docker_service.go`（主机部署） | **完整保留复用** |
| **定向薄层重构**<br>（清单与绑定层） | **后端**：`internal/service/{application_service.go,application_gitops_init.go,application_env_onboard.go,application_values.go,application_deployment_config.go,application_deployment_config_sync.go,deployment_gitops.go,deployment_observe.go,deployment_workload.go,deployment_pull_secret.go,deployment_ops.go,pod_service.go,drift_backfill.go}`、`internal/repository/application_deletion.go`、`internal/handler/{pod_handler.go,credential_handler.go}`、`internal/model/notification_outbox.go`、`internal/takeover/{files.go,argosync.go,scan.go}`、`internal/native/{resolver.go,job.go}`、`internal/registry/huaweicloud_swr.go`、`internal/dashboard/drift.go`、`internal/k8s/{pull_secret.go,deployment_find.go}`、`internal/argocd/{client.go,templates/application.yaml}`、`internal/storage/s3.go`、`internal/config/config.go`。<br>**前端**：`pages/applications/{CreateApplicationModal.tsx,OnboardEnvironmentModal.tsx,ApplicationEditor.tsx,DeploymentTemplatePanel.tsx,UnifiedPublishModal.tsx,DeleteApplicationModal.tsx,DetailHeader.tsx,EnvTabBar.tsx,ApplicationListPage.tsx}`、`pages/approvals/ApprovalDrawersAndModal.tsx`、`pages/takeover/{TakeoverPage.tsx,TakeoverPreviewPage.tsx}`、`components/pod/{PodsPanel.tsx,PodLogsModal.tsx}`、`components/deployment/useDeploymentActions.tsx`、`pages/environmentForms.tsx`、`pages/dashboard/DriftDrawers.tsx`。 | **按第 1～8 章前后端契约成套重构** |
| **直接下线清理**<br>（彻底减负瘦身） | **后端与脚本**：`templates-seed/*`、`backend/internal/takeover/seedcharts/*`、`scripts/gen-templates.sh`、`scripts/upload-templates.sh`、`GitLabRepoHandler.SyncTemplates`、`takeover/reverse.go`（复杂 values 反推）、`takeover/chartsource.go`（本地拉 Chart 渲染）、`service/application_graduation.go` 及 `graduationReconciler`。<br>**前端**：`pages/applications/GraduateApplicationModal.tsx`、`TakeoverStatusBanner.tsx` 毕业分支、`api/applications.ts` 的 `graduateApplication`、`GitLabRepoSettings.tsx` 同步模板按钮、`TakeoverPreviewPage.tsx` 反推一致性统计栏与 `Chart.yaml`/`values.yaml` 页签。 | **直接移除并同步清理旧测试** |

---

## 5. 多环境全链路流转、混合镜像仓（自建 Harbor + 华为云 SWR）与双场景接入体系

```mermaid
flowchart LR
    subgraph buildPool["指定构建集群（如测试 K8s 集群）"]
        bk["BuildKit 任务 Pod<br/>（生产集群 0 特权构建 Pod）"]
    end

    subgraph regs["混合镜像仓库双轨并存"]
        harbor["自建 Harbor<br/>（test / uat 环境绑定）"]
        swr["华为云 SWR<br/>（prod 生产环境绑定）"]
    end

    bk -->|"方式 A：prod 独立构建直推（SWR HMAC 派生凭证）"| swr
    bk -->|"test/uat 构建推送"| harbor
    harbor -->|"方式 B：一键晋升（crane 纯内存无特权跨仓流式同步 + Digest 强校验）"| swr
```

### 5.1 构建执行集群借用 + 保留各环境平铺独立构建与流水线（不折叠）
1. **全环境放开 `build_env_id` 构建集群指定**：移除 `internal/native/resolver.go` 中仅 `Host` 环境可借用 `build_env_id` 的限制，允许所有 K8s 环境指定借用的构建集群（如统一指定**测试 K8s 集群**作为默认构建池）。在 `prod` 环境触发构建时，特权 BuildKit Pod 实际在测试集群内运行并直推生产华为云 SWR，**生产 K8s 集群保持 0 特权构建 Pod、0 编译 I/O 抢占**。
2. **保留分环境独立构建与流水线一级平铺展示**：应用详情各环境 Tab 下的「构建配置（`0066`）」与「构建流程 DAG（`0077`）」保持平铺可见、不隐藏不折叠，完整支持前期各环境独立拉分支构建与手动部署的使用习惯。

### 5.2 自建 Harbor（测试/UAT）+ 华为云 SWR（生产）双方式并存与 SWR 协议修复
1. **两种发生产方式无缝并存**：
   - **方式 A（生产独立构建直发华为云 SWR）**：`prod` 页签独立触发构建（测试集群执行 → 推送华为云 SWR）→ `prod` 手动选该 SWR 镜像部署（过审批上线）。
   - **方式 B（从 UAT Harbor 一键跨仓晋升至华为云 SWR）**：在 `uat` 已成功部署记录上点「晋升到生产」——若生产 SWR 尚无该 Tag，后端通过 Go 官方 `google/go-containerregistry/pkg/crane` 拿着源端内网 Harbor 凭证（兼容内网私有 IP / 自签证书）与目标端 `SWRDockerLoginCredential` 派生凭证，**无特权纯内存流式同步镜像至华为云 SWR 并强校验 `sha256 Digest` 一致**后自动进入生产审批/部署。
2. **修复现有华为云 SWR 客户端的两个隐藏真 Bug（重要投产前置修复）**：
   - **`internal/registry/huaweicloud_swr.go` 真实协议修正**：修复现有 `fetchToken` 误将 AK/SK 当作 IAM 控制台用户名/密码请求 `/v3/auth/tokens`（且 `methods: ["token"]` 结构错误）及 `ListTags` 误拼不存在的 `/v2/{projectID}/{repo}/tags/list` 路径问题；统一修正为**华为云标准 APIGW AK/SK `SDK-HMAC-SHA256` 请求头签名 + 真实 `/v2/manage/namespaces/{namespace}/repos/{repository}/tags` 接口**（或标准 Docker V2 Bearer Token 协议，免填繁琐 `project_id` 且一次请求拿齐 Tag/Digest/时间）。
   - **`LookupRegistryAuth` 补齐 SWR 派生**：修复 `application_env_onboard.go` 中主机部署拉取镜像未调 `SWRDockerLoginCredential` 派生密码及 `RegistryURL` 为空的问题。

### 5.3 应用详情「`+ 接入环境`」无存量 / 有存量双场景原地一站式闭环
改造 `application_env_onboard.go` 与 `OnboardEnvironmentModal.tsx`，无需再把单应用扩环境踢出到全局 `/takeover` 批量工作台（全局工作台专注新集群初装批量导入，单应用扩环境在详情弹窗内一站式闭环）：
1. **场景 A：目标环境【无存量负载】（全新初始化接入）**
   - **支持新建 Namespace**：解除 `BindEnvironment` 对“尚不存在的 Namespace”的死拦报错；环境支持 `allow_create_namespace`（默认开启），下拉框既可选已有 Namespace 也可直接输入合法 RFC1123 新 Namespace 名（首次部署由 ArgoCD `CreateNamespace=true` 自动创建）。
   - **支持从已有环境克隆配置**：默认推荐 **「从当前应用已有环境克隆基线配置（如从 `uat` 克隆服务端口、健康探针、`request/limit` 配额与普通环境变量键骨架，自动替换目标 Namespace）」**，亦可选「空白标准配置初始化」；同时自动带入目标环境配置的默认镜像仓库凭证（如 `prod` 自动初始化华为云 SWR 构建配置）。
2. **场景 B：目标环境【已有存量运行负载】（支持同名自动命中 + 异名手动选择原地收编）**
   - 自动探测同名未纳管 Deployment；若现网负载异名（如生产现网叫 `order-prod`、平台应用叫 `order`），顶部支持切换「选择集群已有存量负载收编」，选定目标 Namespace 下的实际 Deployment 写入绑定表 `workload_name`。
   - 弹窗内原地完成护栏检查（HPA 自动切副本免管态、敏感 env 提示、选 `target_container`、勾选关联 `Service/Ingress`）并按**首同步零差异铁律（0 重启现网 Pod）**一键接入当前应用的环境胶囊 Tab。

### 5.4 多环境生命周期治理的 4 项配套细节
1. **环境生命周期排序（`sort_order`）与晋升流向（`promote_from_env_id`）**：`environments` 表增加 `sort_order`，应用详情顶部环境胶囊 Tab 严格按 `dev → test → uat → prod` 从左到右固定排序（防误点生产）；可选配置允许晋升的上游环境，点晋升默认自动定位下一站。
2. **发版/晋升「跨环境配置差异预警（Cross-Env Config Diff）」**：晋升或发生产确认弹窗自动比对上游环境（如 `uat`）与目标环境（`prod`）的环境变量 **Key 集合**（只比对键名缺失，不覆盖生产专属值）及端口/探针配置，高亮提醒目标环境缺失的新增环境变量 Key，严防漏配变量导致上线启动崩溃。
3. **单环境解绑（Unbind Single Environment）**：支持单独解除应用下某个废弃测试环境的绑定（遵循默认非级联安全策略摘除该环境绑定行与 ArgoCD Application，不影响该应用的其他环境）。
4. **环境变更封网开关（`is_frozen` + `freeze_reason`，可选运维护栏）**：区别于停用环境（`is_active=false` 会阻断探活与日志查看），封网期间观测、看日志与紧急回滚照常可用，仅在常规部署/晋升入口友好拦截（管理员可紧急放行）。

### 5.5 ArgoCD 实例部署拓扑定调与「共享 ArgoCD 同应用多环境」5 重防撞护栏

1. **推荐“双 ArgoCD 实例”拓扑（兼顾控制面省资源与生产物理隔离）**：
   - **非生产共享 1 套 ArgoCD**：`dev`、`test`、`uat` 共用同一套内网非生产 ArgoCD（无论它们是同一线下 K8s 集群的不同 Namespace，还是通过 `argocd_destination_server` 注册的多套测试/UAT 集群），避免每个测试环境重复部署一套占用 2～3GiB 内存的 ArgoCD 控制面。
   - **生产独占 1 套 ArgoCD**：华为云生产集群内部独立部署专属生产 ArgoCD（`argocd_destination_server` 直指本集群 `https://kubernetes.default.svc`），上线前按网络规划单向打通生产 ArgoCD 回连内网 GitLab 配置仓（或绑定独立的 `gitops-prod.git` 仓库），实现生产控制面、凭证与非生产 100% 物理隔离。
2. **同一套共享 ArgoCD 内“一个应用绑定多个环境（如 `dev / test / uat`）”的 5 重防撞机制**：
   - **防撞 ①（`Application` 强制环境后缀 + 保尾截断 + 同实例全局唯一）**：不管是新建还是存量导入，ArgoCD `Application` CR 名称一律强制为 `<appName>-<envName>`（绝不使用裸 `<appName>`）；当总长超过 K8s 63 字符上限时，**仅截断前缀 `<appName>` 并固定保留尾部 `-<hash6>-<envName>`**（绝不把环境后缀切丢）；同时在绑定与导入预检时，校验**同一 `argocd_url` 下所有环境的 `argocd_application` 全局不重名**（防止 `order-dev`+`test` 与 `order`+`dev-test` 连字符拼接撞车）。
   - **防撞 ②（同集群跨环境目标负载防互抢 `SharedResourceWarning`）**：当 `dev` 与 `test` 共用同一套线下 K8s 集群时，服务层强校验：**凡指向同一目标 K8s 集群的不同环境，严禁绑定相同的 `(namespace, workload_kind, workload_name)`**（同集群多环境必须分属不同 Namespace 或不同 Workload 名），从根源杜绝 `order-service-dev` 与 `order-service-test` 两个 ArgoCD 应用对着同一个 Deployment 无限互相覆盖。
   - **防撞 ③（同集群分 Namespace 漂移精确归属与单次拉取缓存）**：所有平台创建的 ArgoCD `Application` CR 顶层强制注入 `unideploy.io/application-id`、`unideploy.io/environment-id`、`unideploy.io/environment-name` 标签；`dashboard/drift.go` 优先按 `application_gitops_bindings` 表与 CR 标签精确归属环境（彻底修复旧代码在同 ArgoCD + 同集群多 Namespace 下靠 `DestinationServer` 重叠匹配或靠后缀猜测的问题），且 `driftCache` 按 `argocd_url` 合并拉取，3 个环境共用 1 套 ArgoCD 每周期仅发起 1 次列表请求。
   - **防撞 ④（Webhook 回调跨实例消歧）**：`HandleArgoCDStatusChange` 支持按 Webhook 来源 / `argocd_url` 作用域匹配在途发布单，结合带 `-<envName>` 后缀的唯一应用名与 5s 独立轮询兜底，确保多环境并发发版绝不串单。
   - **防撞 ⑤（可选 `AppProject` 环境级权限围栏）**：共享 ArgoCD 内默认可共用 `argocd_project = "default"` 零配置起步；若需严格限制 `dev` 应用绝不可同步至 `uat` Namespace，只需在该 ArgoCD 内划分 `proj-dev` / `proj-uat` 并在环境配置填写对应 `argocd_project`。

---

## 6. 发布触发策略：默认手动触发为主，双模式可选兼容

1. **制品构建触发（双方式并存）**：
   - **手动触发（默认）**：研发或测试在页面手动点构建；
   - **Git 自动触发（流水线可选开关）**：按需开启 Git `push` / `tag_push`（含可选 Monorepo 路径过滤）自动编译产出候选镜像，正式环境不自动发包。
2. **环境发布控版（默认开放手动发版，按环境可选开启控版门禁）**：
   - **默认模式**：页面手动选择镜像版本点部署 / 手动晋升（生产由审批链把关），轻量无束缚；
   - **可选控版开关（默认关闭，适配测试人员控版团队）**：补充内置 `qa` 角色，环境设置提供可选开关 ① `允许发布角色限制`（如锁给 `qa/ops`，防研发乱冲测试现场）、② `仅允许从前置环境成功记录晋升`、③ `上线成功后反向给源码补打归档 Git Tag`。

---

## 7. K8s 关联资源与 CD 增量功能边界

1. **`Service` & `Ingress`**：应用详情环境页增加「访问入口」卡片（展示集群内 `svc:port` 与外部域名链接）；新建/导入支持轻量暴露端口/域名生成同目录 `service.yaml` / `ingress.yaml`，不做复杂控制器注解表单（高级路由规则走 `ingress.yaml` 原文 Diff 编辑）。
2. **`ConfigMap`**：基于 Kustomize `configMapGenerator` 管理应用配置文件，修改配置自动生成新哈希后缀触发 Pod 安全滚动，随 Git Commit 与镜像原子回滚。
3. **`Secret`**：**严禁任何 `secret.yaml`（含 base64）进入 GitLab**；统一由平台 PostgreSQL `AES-256-GCM` 加密落库（只写不回显）并通过目标集群窄权限 SSA 直推，Git 仅存 `secretRef` 引用名。
4. **高价值 CD 增量与上线后护栏路线**：① `ReadinessProbe` 就绪探针极简开关（消除发版 `502` 闪断）；② 发布/审批单展示 **「最终渲染态 K8s YAML Diff」**；③ 发布失败 **「一句话自动根因诊断（OOM / Crash 日志 / 拉镜像失败 / 调度失败聚合）」**；④ **发版变绿后「5 分钟异步稳定观察窗（Post-Deploy Watch）」**（不阻塞已 `success` 部署终态与 DAG 节点；若 5 分钟内新 Pod 出现 `restarts` 较完成基线增长或 `OOMKilled/CrashLoopBackOff`，以幂等键 `post_watch:<deployment_id>` 单次投递 `NotificationOutbox` 企微/飞书高优告警并附一键回滚深链）；⑤ 三期拓展 `StatefulSet / CronJob` 纳管、轻量级 **「先发 1 台金丝雀验证（Canary）」** 与 **「多应用组合发版单（Release Train）」**。

---

## 8. 前端（`frontend/src/`）全模块成套改造清单（8 大模块，与后端 1:1 闭环）

| 模块编号与涉及前端组件 | 现状交互痛点 / 断层 | v2.0 前端完整交互改造方案 |
| :--- | :--- | :--- |
| **1. 新建应用向导去 Helm 化闭环**<br>`CreateApplicationModal.tsx`<br>`CreateAppConfirmStep.tsx` | 命名空间下拉锁死不能新建；废除公共 Helm 模板后未采集服务端口与初始规格；右侧帮助文案仍写着生成 `values.yaml`。 | ① 命名空间支持选已有或直接输入合法新 Namespace（受环境 `allow_create_namespace` 控制）；<br>② 增加极简**「服务监听端口（默认 `8080`，可选“无端口后台 Worker”及一键勾选同步创建 `Service`）」**与**「初始资源规格预设卡片（轻量 / 标准 / 大内存一键选）」**；<br>③ 清理全部旧 `values.yaml` 提示文案并自动带入目标环境默认镜像仓。 |
| **2. 全局/环境编辑拆分 + 生产配置变更审批闭环**<br>`ApplicationEditor.tsx`<br>`RuntimeConfigDrawer`（新）<br>`ApprovalDrawersAndModal.tsx` | 混合编辑全局 `git_repo` 与单环境配额存在非原子双请求；生产环境配置被 `403` 锁死只读完全无法扩缩容；审批抽屉仅显示一行 `镜像 Tag`。 | ① 顶部「编辑应用」仅管全局元数据；环境页独立出**「运行配置」抽屉**（`replicas`[HPA 托管时置灰提示]、`request+limit` 档位与手填、非敏感 `env`、`ReadinessProbe`、配置文件）；<br>② 免审批环境直接保存生效，**生产/需审批环境底部自动切换为「提交配置变更审批」**；<br>③ `ApprovalDrawersAndModal.tsx` 升级展示**变更类型徽章（镜像发布 / 扩缩容与配额 / 配置与 YAML / 滚动重启 / 回滚）+ 内嵌最终渲染态 YAML `DiffView`**。 |
| **3. 多文件 Kustomize YAML 面板 + 环境强色标 + 乐观锁提示**<br>`DeploymentTemplatePanel.tsx`<br>`DeploymentHistory.tsx` | 裸 `<Input.TextArea>` 只读单文件 `values.yaml`；多页签切换易看混环境；多人并发改或外部直改 GitLab 无提示无记录。 | ① 升级为多文件页签（`kustomization.yaml` / `deployment.yaml` / `service.yaml` / `ingress.yaml`）+ 行号 + **前端本地 YAML 语法预检** + 提交前 `DiffView`；元信息区移除 `Chart 路径`；<br>② 顶部常驻 `仓库 / 分支 / envs/<env>/<app>/<file>.yaml` 面包屑与**环境强色标徽章（`PROD` 红框高危警示）**；<br>③ 命中 `base_commit_sha` 并发冲突时弹窗提示最新提交人并支持刷新合并；部署历史展示 `外部 Git 变更` 溯源记录。 |
| **4. 存量导入工作台 & 详情页双场景「`+ 接入环境`」**<br>`TakeoverPage.tsx`<br>`TakeoverPreviewPage.tsx`<br>`OnboardEnvironmentModal.tsx` | 预览页仍展示反推一致性与 `Chart.yaml`/`values.yaml`；详情扩环境遇存量异名负载被迫跳出到全局接管台。 | ① 全局导入台预览直接展示清洗后的原生 `deployment.yaml` + `kustomization.yaml`，支持挂靠已有平台应用、选 `target_container`、勾选关联 `Service/Ingress`、HPA 副本免管导入；<br>② `OnboardEnvironmentModal.tsx` 原地闭环**「无存量全新初始化（支持新 NS + 从已有环境如 `uat` 一键克隆基线）」**与**「有存量同名/异名负载 0 重启原地收编」**。 |
| **5. 双源镜像选择、回滚 Diff 预览与非级联删除保护**<br>`UnifiedPublishModal.tsx`<br>`useDeploymentActions.tsx`<br>`DeleteApplicationModal.tsx` | 发版仅读平台构建表（外部推仓镜像难选）；回滚只有一个 `restore_values` 盲盒复选框；删除弹窗未醒目区分“仅解除纳管”与“销毁负载”。 | ① `UnifiedPublishModal.tsx` 融合**「平台构建制品（带 Commit）」+「目标环境 Harbor/SWR 远端实时 Tag（带 Digest 与推送时间）」**，生产拦截 `:latest`，非生产同名浮动 Tag 支持勾选强制滚动重拉，并集成跨环境缺失 `env` Key 预警；<br>② 回滚弹窗升级为**「仅回滚镜像（推荐）」vs「整目录配置与镜像完整还原」**单选，并实时内嵌 `krusty` 回滚前后 YAML Diff；<br>③ `DeleteApplicationModal.tsx` 默认锁定“仅解除平台纳管（保留现网运行 Pod）”，销毁负载需显式高危二次确认；补充单环境解绑交互。 |
| **6. Pod 排障四件套、实时水位、滚动重启、休眠胶囊与权限解释**<br>`PodLogsModal.tsx`<br>`PodsPanel.tsx`<br>`DetailHeader.tsx` / `EnvTabBar.tsx` | `CrashLoopBackOff` 看不到 `--previous` 崩溃堆栈、选不到 `initContainers`、无单 Pod 重建、看不到容器实时 CPU/内存水位；缺滚动重启与测试环境休眠停机入口。 | ① `PodLogsModal.tsx` 在 `restarts > 0` 时顶部高亮出现**「查看上次崩溃日志（Previous）」**开关，容器下拉分组展示 `主容器 / Sidecar / Init 容器`；<br>② `PodsPanel.tsx` 新增**「实时 CPU / 内存水位进度条（`>=80%` 橙色、`>=95%` 红色预警，集群无 `metrics-server` 时自动优雅隐藏）」**，操作列增加带二次确认的**「重建 Pod」**；<br>③ 环境页头部新增**「一键滚动重启」、「休眠停机 / 恢复运行」**与**「访问入口」卡片**；`EnvTabBar.tsx` 严格按 `sort_order` 排序并对休眠环境展示灰色 `已休眠 (0/0)` 徽章；受环境角色控版限制的按钮统一包裹 `<DisabledWithReason>` 悬浮解释原因。 |
| **7. 项目组筛选、批量成员授权与「多环境版本矩阵视图」**<br>`ApplicationListPage.tsx`<br>`ProjectGroupDrawer`（新） | 微服务上百后扁平列表难聚焦且需逐个应用加成员；单行列表难以一眼看清各应用在 `dev / test / uat / prod` 的版本对齐与待晋升状态。 | ① 顶部增加**「项目/业务组」全局筛选器**（持久化记忆上次选择）及项目组成员一键批量继承授权抽屉；<br>② 增加 **`标准列表 / 多环境矩阵`** 视图切换开关：矩阵按 `sort_order` 展开各环境列，单元格内直显该环境当前 `镜像 Tag + 健康状态点 + 快捷发布/晋升入口`，一屏总览全盘版本流转。 |
| **8. 系统设置基建治理、到期预警与漂移原生 Diff**<br>`CredentialSettings` / `GitLabRepoSettings`<br>`NotificationSettings`<br>`environmentForms.tsx` / `DriftDrawers.tsx` | 凭证/Token 无关联影响面与过期提醒；换镜像密码后不知各集群 `PullSecret` 同步结果；环境表单审批人全量拉用户。 | ① 凭证 / GitLab 仓 / 环境列表展示**「关联应用/环境计数（点击抽屉看明细）」**与**「到期倒计时预警标签」**；镜像凭证提供**「一键重推集群 PullSecret」**结果反馈；通知设置提供企微/飞书/钉钉卡片配置与**「发送测试通知」**；<br>② `environmentForms.tsx` 补齐 `ArgoCD 目标集群地址`、`ArgoCD Project（默认 default）`、`GitOps 分支`、环境封网与可选控版开关，审批人切至轻量 `/users/options`；`DriftDrawers.tsx` 升级为原生 YAML Unified Diff。 |

---

## 9. 平台自身安装与中间件架构（单机 Compose / K8s 双形态任选 + 内外置可插拔）

管理员**只维护唯一一份 `deploy/unideploy.yaml`**，通过 `mode: compose | k8s` 任选部署形态；四大基础设施（PostgreSQL / Redis / S3 对象存储 / 监控栈）**默认 `external: false` 自动创建并初始化，改为 `external: true` 即直连外部已有中间件且零冗余内置实例**。

```mermaid
flowchart TD
    cfg["唯一主配置文件：deploy/unideploy.yaml"]
    sec["机密种子文件：deploy/.unideploy.secrets<br/>（首次自动生成 32B 加密密钥 / JWT / 内置随机口令，升级只读不覆盖）"]
    cli["一键部署与运维脚本：./deploy/unideployctl.sh<br/>（preflight / install / upgrade / backup / restore / offline-bundle）"]

    cfg --> cli
    sec --> cli
    cli -->|"mode: compose"| comp["Docker Compose Profiles<br/>动态启用 builtin-postgres / redis / s3 / monitoring"]
    cli -->|"mode: k8s"| k8s["Kustomize Components<br/>deploy/k8s 保留无状态核心，按需挂载 deploy/components/*"]
```

### 9.1 平台部署层需同步排掉的 4 个障碍
1. **净化 `deploy/docker-compose.yml`**：移除硬编码的 `depends_on: [postgres, redis, minio]` 及覆盖环境变量的固定 `DB_HOST: postgres` / `REDIS_ADDR: redis:6379` / `S3_ENDPOINT: minio:9000`；将 `unideploy-mgmt`、`lb.kubesphere.local`、`builder-kubeconfig.local`、`harbor.test` 剥离至开发专用 `compose.dev.override.yml`。
2. **外置云对象存储兼容与构建中转桶自动过期兜底（`internal/storage/s3.go`）**：移除硬编码 `Region: "us-east-1"`，支持 `s3.region` 与 `s3.bucket_lookup`（`auto | dns | path`，兼容阿里云 OSS / 腾讯云 COS Virtual-Hosted 寻址），`external: true` 时支持跳过账号级 `MakeBucket`；同时为 `runs/` 构建工作区中转前缀配置 **3 天自动过期生命周期（Lifecycle TTL 3d / 后台定时清扫兜底）**，防止异常中断遗留的 `2Gi` 工作区孤儿包撑爆磁盘。
3. **外置企业 Redis / PostgreSQL 兼容（`internal/config/config.go`）**：Redis 补充 `username` 与 `tls_enabled`；PG 默认强制 TLS（内置 PG 自动签发证书），`postgres.external: true` 时允许显式 `allow_insecure_ssl: true` 兼容企业内网非 SSL 存量库并输出安全告警。
4. **拆分 `deploy/k8s/` 有状态耦合（规避 `namespace: unideploy` 转换器污染并兼容 CI `kubeconform`）**：保持 `deploy/k8s/kustomization.yaml` 原路径作为 `unideploy` 命名空间无状态核心 Base；将同属 `unideploy` 命名空间的 `postgres`（含备份 CronJob 与脚本生成器）、`redis`、`minio`、`monitoring` 拆为独立 Kustomize `deploy/components/*`（由 `deploy/overlays/{dev,prod}` 组合挂载校验）；**注意 `native-builder*.yaml`（属 `unideploy-builds` 命名空间）与 `target-cluster-rbac.yaml`（属目标集群 `unideploy-system` 命名空间）必须继续作为独立清单下发与独立 `kubeconform -strict` 校验，严禁挂入带 `namespace: unideploy` 的 Kustomize Component 防止命名空间被静默改写**。

### 9.2 单机 Compose 与 K8s 双形态对等矩阵

| 能力维度 | `mode: compose`（单机 Docker Compose 部署） | `mode: k8s`（Kubernetes 集群高可用部署） |
| :--- | :--- | :--- |
| **适用场景** | 独立运维虚机、中小团队、UAT / 轻量生产 | 中大型生产环境（`backend` 多副本 Lease 选主 + PDB + HPA） |
| **内置中间件自动创建** | 激活对应 Compose `profiles` 挂载宿主机持久化卷、自动签发内部 TLS 证书，并配套启动轻量 `postgres-backup` 定时备份侧车（复用 `db-backup-cronjob.sh`） | 拼装对应 `deploy/components/*`，按 `k8s.storage_class`（留空走默认 SC）自动申请 PVC 并部署备份 CronJob |
| **切换外部中间件** | 停用对应 `profile`（不启动内置容器），直连外部 RDS / Redis / OSS | 不挂载对应 `component`（不创建内置 StatefulSet），仅渲染外部连接 `Secret` |
| **与 K8s 构建集群协同** | 构建集群直接走页面登记环境的 `kubeconfig`（`native/resolver.go`）。内置 MinIO 供远端 K8s 构建 Pod 上传最大 `2Gi` 工作区时，严禁走前端 Nginx `/s3/` 子路径重写反代（防破坏 SigV4 签名与 `512m` 限制），统一通过宿主机独立端口（如 `:9000` 或无路径改写独立域名 + `proxy_request_buffering off`）直通，自动对齐 `S3_PRESIGN_ENDPOINT` | 构建 Pod 与内置 MinIO 同集群直接走内部 Service 域名，跨集群构建走外部无体积限制端点，自动对齐 `S3_PRESIGN_ENDPOINT` |

### 9.3 一键部署脚本 `./deploy/unideployctl.sh` 标准子命令与扩展配置
- **全生命周期子命令**：`preflight`（环境、宿主机端口冲突、磁盘及外置中间件连通性实测） / `install [--render-only] [--build]`（`cp deploy/unideploy.yaml.example deploy/unideploy.yaml && ./deploy/unideployctl.sh install` 两步一键装机） / `upgrade [--render-only] [--build]`（严格只读保留 `.unideploy.secrets` 密钥种子重渲染平滑升级） / `status` / `logs` / `stop` / `restart` / `uninstall [--purge-data] --yes` / `backup & restore`（自动停后端放锁，数据库与 `.unideploy.secrets` 捆绑备份恢复） / `offline-bundle`（自动调用 `prepare-images.sh` 制备辅助镜像，`--load` 自动回退 `docker` / `nerdctl -n k8s.io` / `ctr -n k8s.io`） / `install-buildkitd`（自动放宽 `unideploy-builds-quota` PVC 配额并适配 `k8s.storage_class`）。
- **自定义环境变量跨升级保留**：同目录下可选创建 `deploy/.env.local`（`KEY=VALUE`），`install` / `upgrade` 自动合并进 `deploy/.env` 与 K8s `unideploy-secrets`，确保 `OAUTH2_*`、`BUILDKITD_TOML`、`ARGOCD_WEBHOOK_TOKEN`、`GIT_WEBHOOK_SECRET` 等扩展配置升级不丢失。

---

## 10. CI 门禁对齐、实施批次与 UAT 零业务影响切换完整 SOP

### 10.1 现有 CI 五大门禁对齐要求（`.github/workflows/ci.yml`）
1. **SQL 迁移与 GORM AutoMigrate 漂移门禁**：接续 `0084` 迁移，落地 `0085`～`0088` 四份 v2.0 迁移（`0085_v2_gitops_foundation.sql`、`0086_v2_batch2_governance.sql`、`0087_v2_batch3_advanced.sql`、`0088_v2_parity_and_enhancements.sql`，全仓共 **87 个迁移脚本**，含 `0050` 历史永久缺号）：删双 JSONB 列、扩 `application_gitops_bindings` 列与两个部分唯一索引、扩充 `environments` ArgoCD/排序/封网/常驻 `buildkitd`/归档 Git Tag/定时休眠列、修正 `notification_outbox.deployment_id` 类型、补充凭证 `expires_at` 与 `insecure_skip_tls_verify`、部署记录 `change_type`/`pending_files`/诊断/金丝雀/5 分钟观察窗、流水线 `tag_push` 与 Monorepo `watch_paths`、以及 `project_groups`、`application_secrets`、`release_trains` 新表，与 Go Model GORM Tag 1:1 严格对齐，确保集成测试漂移比对与 `tests/e2e` 双绿。
2. **分包覆盖率红线（`scripts/check-go-coverage.sh`）**：下线旧反推/毕业代码时成套清理旧测试并补齐 Kustomize 读写与导入清洗单测，确保全部真实门禁（`netguard >= 60%`、`middleware >= 55%`、`pipeline >= 50%`、`takeover >= 50%`、`service >= 45%`、`sshclient >= 25%`、总覆盖率 `>= 55%`）不退化。
3. **依赖漏洞阻断（`govulncheck` + `trivy fs` + `npm audit`）**：引入 `sigs.k8s.io/kustomize/api/krusty`、`google/go-containerregistry/pkg/crane` 及前端 YAML 编辑器组件须通过零 HIGH/CRITICAL 可修复漏洞扫描。
4. **K8s 清单与监控/备份配置扫描门禁（`kubeconform -strict` + `promtool` + `test-db-backup-cronjob.sh`）**：保持 `deploy/k8s/kustomization.yaml` 原路径作为无状态 Base，对挂载全量 `deploy/components/*` 的 `deploy/overlays/{dev,prod}` 执行 `kubeconform -strict` 校验，并完整保留 `deploy/prometheus/*` 与备份脚本回归测试契约。
5. **双端 E2E 冒烟**：同步更新 `backend/tests/e2e/smoke_test.go` 与 `frontend/e2e/` Playwright 冒烟夹具至 `envs/<env>/<app>/` Kustomize 目录契约。

### 10.2 分批次实施顺序
- **Batch 1（核心底座切换 + 5 大代码死结/Bug 根治 + CI 配额修复 + 一键安装体系 + UAT 重置）**：
  - *GitOps 与多环境底座*：`envs/<env>/<app>/` 4 层环境强隔离 + Kustomize 原生 YAML 闭环（`TypeMeta` 补齐、首同步零差异、`$patch: delete`、非级联默认安全、`deployment_observe`/`drift_backfill` 去 Helm 化、HPA 副本免管兼容、共享 ArgoCD 5 重防撞护栏）、清理双 JSONB 与毕业代码、`argocd_destination_server` + `argocd_project` + `workload_name` + `target_container` + `sort_order` + 全环境 `build_env_id` 构建集群借用；
  - *5 大现存死结与协议修复*：**生产/审批环境「配置变更即审批单（`Config-Change Deployment`）」闭环**、**修复 `huaweicloud_swr.go` 真实签名与 Tag 列表协议**、**修复 `notification_outbox` PostgreSQL `UUID` 类型错误**、**生产 Pod 只读日志/事件解绑 + `--previous` 崩溃日志 + `initContainers` + 单 Pod 重建**、**发版前目标仓库镜像 `HEAD Manifest` 存在性预检**、`target-cluster-rbac.yaml` SSA 权限修复；
  - *CI 构建、平台安装与前端配套*：`native-builder` 配额对齐与 Harbor/SWR 自适应缓存、落地 `unideploy.yaml` + `unideployctl.sh`、前端新建应用向导（端口/规格/新 NS）+ 双场景「`+ 接入环境`」+ 多文件 YAML 面板 + 审批抽屉 Diff + Pod 排障增强，确保 CI 全绿并完成 UAT 无损重置。
- **Batch 2（跨仓晋升 + 全套日常体验、实时水位、项目组治理补齐）**：`crane` 无特权 Harbor→华为云 SWR 自动跨仓同步晋升 + 跨环境缺失 `env` Key 预警、**Pod 列表 `metrics-server` 实时 CPU/内存水位进度条（无组件优雅降级）**、**「项目/业务组」筛选与按组批量成员继承授权**、回滚双模式与 `krusty` Diff 预览、一键滚动重启与非生产「一键停机休眠（Scale to 0）/恢复」、「应用成员 × 环境级别」操作权限收口与前端 `<DisabledWithReason>`、`base_commit_sha` 乐观锁与外部 Git 变更留痕、普通 `env` + `ReadinessProbe` + 轻量 `Service/Ingress` 访问入口 + 单环境解绑、应用列表「多环境版本矩阵视图」、凭证引用反查/到期预警/`PullSecret` 批量重推与企微/飞书/钉钉卡片深链通知、可选环境角色控版与封网开关。
- **Batch 3（进阶治理、常驻 BuildKit 池、上线观察窗与高阶 CD）**：`configMapGenerator` 配置文件、平台加密业务 Secret 下发、**发版变绿后「5 分钟异步稳定观察窗」异常重启/OOM 主动告警**、**`StatefulSet / CronJob` 扩展纳管**、可选常驻 `buildkitd` Daemon 构建服务池（构建任务 Pod 去特权化）、发布异常一句话根因诊断、轻量金丝雀与多服务组合发版单。

### 10.3 UAT 下线旧平台、清库重装与真实业务无损重纳管完整操作手册（现网真实业务 100% 零中断、零重启）

**核心安全原理**：UniDeploy 平台自身并非 K8s 业务控制器，正在运行的真实业务 Pod 归目标 K8s 集群自身的 `Deployment` 控制。只要严格遵守以下 **4 条铁律红线** 并按 **6 步拆弹顺序** 操作，从物理机制上既不会触发 K8s 垃圾回收（GC）删 Pod，也不会触发 Deployment PodTemplate Hash 变更滚动重启 Pod。

#### 绝对不可违反的 4 条操作红线
- **红线 1（防旧平台后台任务回写）**：**必须先停掉旧版 `unideploy-backend`** 再动 ArgoCD；否则旧平台 60s 一次的 `deployment.recoveryScanner` 等后台任务可能把在途记录重新同步回 ArgoCD。
- **红线 2（防 `resources-finalizer` 级联杀业务 Pod）**：旧版非接管态创建的 ArgoCD `Application` 带有 `resources-finalizer.argocd.argoproj.io`，**严禁直接 `kubectl delete application` 或不带保护参数删除**，必须采用下方「三步物理拆弹法（先置空 `syncPolicy` 与 `finalizers` → 校验确认空 → 再 `--cascade=orphan` 删除）」。
- **红线 3（防 `prune: true` 清空业务 Pod）**：**严禁在摘除全部关联 ArgoCD `Application` 之前先清空 GitLab 仓库**，否则开启了 `automated.prune: true` 的 ArgoCD 会把现网业务 Deployment 当作废弃资源删光。
- **红线 4（防误改 Pod 模板触发重启 & 防误删在用拉取凭证）**：清理遗留标签时**只允许操作 Deployment 顶层 `metadata`**，**绝对禁止修改 `spec.template.metadata.labels`（改 Pod 模板标签会立刻触发全量滚动重启）**；且**绝对不要删除业务 Namespace 中已有的 `unideploy-regcred-*` 镜像拉取 Secret**（防止切换空窗期节点故障重调度业务 Pod 时拉不到私有镜像）。

#### 标准 6 步零风险执行手册

1. **第一步：冻结旧版 UniDeploy 前后端服务进程，并从旧数据库精确导出纳管清单（对业务 Pod 零影响）**
   - 确认当前无正在执行中的业务发版，保存现网全集群 Pod 运行基线（含 `RESTARTS` 与 `AGE`）：
     ```bash
     kubectl get pods -A -o wide > /tmp/uat-pods-baseline.txt
     ```
   - 仅停掉旧版 UniDeploy 前后端服务（**先不要停旧版 PostgreSQL**，以便下一步精确导出清单；管理平台停机不影响任何现网真实业务流量）：
     ```bash
     # 若旧版为 Docker Compose 部署：
     cd deploy && docker compose stop unideploy-frontend unideploy-backend

     # 若旧版为 K8s 部署（仅缩容 unideploy 平台命名空间的无状态前后端，严禁碰业务命名空间）：
     kubectl -n unideploy scale deploy unideploy-frontend unideploy-backend --replicas=0
     ```
   - 从旧版 PostgreSQL 执行只读查询，**100% 全覆盖导出旧平台纳管的全部 ArgoCD 应用清单**（同时覆盖 `0068` 环境绑定表、`applications.takeover` 接管绑定，以及 `0068` 之前 `environment_id` 为空未回填绑定表、仅存于 `applications.gitops` + `deployment_records` 的早期普通应用，既不漏一条平台应用，又防止在共用 ArgoCD 上误摘手工非平台应用）：
     ```sql
     SELECT a.name AS app_name, e.name AS env_name, b.namespace,
            COALESCE(NULLIF(b.argocd_application, ''), a.name || '-' || e.name) AS argo_app
     FROM application_gitops_bindings b
     JOIN applications a ON a.id = b.application_id AND a.deleted_at IS NULL
     JOIN environments e ON e.id = b.environment_id AND e.deleted_at IS NULL
     WHERE b.deleted_at IS NULL
     UNION
     SELECT a.name AS app_name, e.name AS env_name,
            COALESCE(NULLIF(a.takeover->>'namespace', ''), a.name) AS namespace,
            COALESCE(NULLIF(a.takeover->>'argocd_application', ''), a.name || '-' || e.name) AS argo_app
     FROM applications a
     JOIN environments e ON e.id::text = a.takeover->>'environment_id' AND e.deleted_at IS NULL
     WHERE a.deleted_at IS NULL AND a.takeover IS NOT NULL AND a.takeover->>'status' = 'registered'
     UNION
     SELECT DISTINCT a.name AS app_name, e.name AS env_name,
            COALESCE(NULLIF(dr.namespace, ''), COALESCE(NULLIF(a.gitops->>'namespace', ''), a.name)) AS namespace,
            COALESCE(NULLIF(dr.argocd_application_name, ''), a.name || '-' || e.name) AS argo_app
     FROM deployment_records dr
     JOIN applications a ON a.id = dr.application_id AND a.deleted_at IS NULL
     JOIN environments e ON e.id = dr.environment_id AND e.deleted_at IS NULL
     WHERE COALESCE(e.env_type, 'gitops') <> 'host'
       AND (dr.argocd_application_name <> '' OR a.gitops IS NOT NULL);
     ```

2. **第二步：「三步物理拆弹法」非级联摘除清单内的 ArgoCD `Application`（数学级保证不删业务 Pod）**
   - 对第一步导出的每一个 `<argo_app>` 按序执行以下三步（不要跳步）：
     ```bash
     # ① 先同时置空 automated 自动同步策略与 finalizers 级联删除钩子：
     kubectl -n argocd patch application <argo_app> --type=merge \
       -p '{"metadata":{"finalizers":null},"spec":{"syncPolicy":null}}'

     # ② 强校验确认输出必须为空行（若输出仍含 resources-finalizer，严禁执行第 ③ 步！）：
     kubectl -n argocd get application <argo_app> -o jsonpath='{.metadata.finalizers}{"\n"}'

     # ③ 叠加 --cascade=orphan 双保险，仅删除 Application 空壳对象本身：
     kubectl -n argocd delete application <argo_app> --cascade=orphan
     ```
   - **即时核验**：执行 `kubectl get pods -A -o wide` 与 `/tmp/uat-pods-baseline.txt` 对比，确认所有真实业务 Pod 全部 `Running` 且 `RESTARTS` 次数零增长。

3. **第三步：物理复核无任何残留引用后，安全清空或切换 GitLab GitOps 配置仓**
   - **动仓库前最后一道物理核验**：除了核对第一步清单中的所有 `<argo_app>` 已不存在，直接在 ArgoCD 侧按旧 GitLab 配置仓地址做一次反查，**确认输出必须为 0 行**（确保没有任何历史遗留 Application 还在监听该仓库执行 `prune`）：
     ```bash
     kubectl -n argocd get applications \
       -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.spec.source.repoURL}{"\n"}{end}' \
       | grep '<旧GitLab配置仓路径关键字>'
     ```
   - 确认输出为空后，清空旧 GitLab 配置仓（或更稳妥地：**新建一个干净的空分支/新仓库给 v2.0 使用，旧分支归档留作历史备份**）。

4. **第四步：清理现网业务资源顶层的旧追踪标记与旧 UUID 凭证归属注解（0 重启、0 断流）**
   - **移除业务 Deployment（及同目录曾由旧平台创建的 Service/Ingress）顶层 `metadata` 的两个 ArgoCD 实例标签与追踪注解**（代码 `k8s/deployment_find.go` 同时检查 `app.kubernetes.io/instance` 与 `argocd.argoproj.io/instance`，两项均需移除；注意**仅操作顶层 `metadata`，严禁触碰 `spec.template`**）：
     ```bash
     kubectl -n <业务ns> label deployment <业务deploy名> \
       app.kubernetes.io/instance- argocd.argoproj.io/instance-
     kubectl -n <业务ns> annotate deployment <业务deploy名> \
       argocd.argoproj.io/tracking-id-
     ```
   - **若该业务 Namespace 存在 `unideploy-regcred-*` 拉取 Secret（未绑定私有仓凭证的应用无此 Secret，直接跳过），保留该 Secret，仅清除其旧库 UUID 归属注解与旧 `Update` `managedFields`**（保留 Secret 确保现网业务 Pod 随时具备拉取私有镜像能力；移除旧 `application-id` 与 `managedFields` 并配合 v2.0 对 `unideploy-regcred-<appName>` 专属前缀的 `Force: true` 平滑认领，双重确保换新 UUID 后首次发版绝不报 `409`）：
     ```bash
     kubectl -n <业务ns> annotate secret unideploy-regcred-<app名> \
       unideploy.io/application-id-
     kubectl -n <业务ns> patch secret unideploy-regcred-<app名> --type=json \
       -p='[{"op":"remove","path":"/metadata/managedFields"}]'
     ```
   - **再次核验**：`kubectl -n <业务ns> get pods` 确认业务 Pod 0 重启。

5. **第五步：彻底下线并清空旧版 UniDeploy 平台自身数据库与存储（严格隔离在平台自身范围内）**
   - **若旧版为 Docker Compose 部署**：在旧版 `deploy/` 目录执行 `docker compose down -v`（仅销毁平台自身容器及平台本地 PG/Redis/MinIO 数据卷）。
   - **若旧版为 K8s 部署**：仅清理 `unideploy`（平台自身）与 `unideploy-builds`（构建临时空间）两个平台专属命名空间及其内部平台 PVC（集群级平台 `ClusterRole/ClusterRoleBinding` 保留由新版安装脚本幂等 `apply` 更新即可），**严禁触碰任何业务命名空间及 `argocd` 命名空间**。

6. **第六步：一键安装 v2.0 新平台并执行「首同步零差异」重纳管（重纳管全程同样 0 重启）**
   - 配置 `deploy/unideploy.yaml`（选择 `mode: compose` 或 `mode: k8s` 及中间件内外置项），执行一键装机：
     ```bash
     ./deploy/unideployctl.sh install
     ```
   - 登录新版 UniDeploy → 登记 UAT 环境（自动预检连通性与 `argocd_project`）与 GitLab 配置仓 → 进入「存量导入工作台」扫描并导入现网正在运行的真实业务 Deployment：
     - 依据 **§1.3 铁律 2（首同步零差异）**，首次导入生成的原生 `deployment.yaml` + `kustomization.yaml` 不注入 `restartedAt`，`krusty` 渲染出的 `spec.template` 与现网正在运行的业务 Deployment 完全一致；
     - 预览确认无 Pod 模板差异后同步，ArgoCD 直接进入 `Synced + Healthy`，**UAT 现网真实业务在“停旧平台 → 拆 ArgoCD → 清库重装新平台 → 重新纳管上线”全生命周期实现 100% 零停机、零 Pod 重启**。
