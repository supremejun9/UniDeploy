# 存量应用导入（接管）· 运维与端到端验证手册

> 面向 SRE / 运维与交付工程师。覆盖 UniDeploy v2.0 原生 Kustomize 存量工作负载导入（原“接管”）的前置准备、深度护栏、日常监控、端到端手动验证流程、故障排查与非级联安全退场操作。
> 原理与架构见 [ARCHITECTURE.md](ARCHITECTURE.md) §8 与 [V2_ARCHITECTURE_UPGRADE_PLAN.md](V2_ARCHITECTURE_UPGRADE_PLAN.md) §1.3。

## 1. 导入前的准备

### 1.1 GitOps 配置仓库（无需上传任何公共 Helm 模板）

v2.0 已彻底废除旧版公共 Helm 模板仓（`templates/*` 与 `upload-templates.sh` 已下线），所有应用统一以**自包含原生 K8s YAML + `kustomization.yaml`** 存放在 GitLab 配置仓的 `envs/<环境名>/<应用名>/` 目录下：

| 项 | 要求 |
| --- | --- |
| 仓库 | 建议独立干净 GitLab 仓库（如 `devops/gitops-configs`）；生产环境支持绑定独立仓库 `devops/gitops-prod` 物理隔离权限 |
| Token | GitLab Project Access Token（scope `api`，角色 Maintainer），AES-256-GCM 加密落库不回显；填写 `expires_at` 可享提前 7 天到期预警 |
| 分支 | 默认分支（如 `main`），亦可在环境级配置独立分支（如 `env/uat`、`env/prod`，分支内路径仍保持 `envs/<env>/<app>/`） |
| 保护分支 | 若分支受保护，须允许该 Token 身份直接 push，否则写入返回 `401/403` |

配置入口：UniDeploy → 系统设置 → **GitOps 配置仓库** → 新建并点击 **测试连接**（校验项目可达、分支存在与写权限）。

导入落盘目录示例（`envs/<环境名>/<应用名>/`）：

```text
envs/uat/order-service/
├── deployment.yaml      # 清洗后的现网基线（或 statefulset.yaml / cronjob.yaml，带环境身份头横幅与显式 namespace）
├── service.yaml         # 可选：勾选伴生 Service 一并导入
├── ingress.yaml         # 可选：勾选伴生 Ingress 一并导入
└── kustomization.yaml   # 容器级 Strategic Merge Patch（首次导入不注入 restartedAt，保障现网 Pod 0 重启）
```

### 1.2 平台权限与目标集群最小 RBAC

| 操作 | 平台权限点 | 建议授予角色 |
| --- | --- | --- |
| 扫描集群存量负载 | `environments:view` | `ops`、`qa` |
| 预览 / 执行导入 / 重试 / 历史清理核验 | `deployments:create` | `ops`（生产环境还需对应生产发布权限） |
| 任务与进度查看 | `deployments:view` | `ops`、`qa`、`developer` |
| GitOps 配置仓库管理 | `settings:manage` | `admin` |

**目标集群 RBAC 必配**：在被管理的目标 K8s 集群执行：

```bash
kubectl apply -f deploy/k8s/target-cluster-rbac.yaml
```

该清单对 `secrets` 与 `configmaps` 严格保持 **0 读权限**，同时包含存量导入必需的 `deployments` / `statefulsets` / `replicasets` / `cronjobs` / `jobs` / `services` / `ingresses` / `horizontalpodautoscalers` 只读扫描权限（缺少 `autoscaling` 组 `horizontalpodautoscalers` 的 `list` 权限将在执行阶段触发 fail-closed 安全拦截）。

### 1.3 存量工作负载梳理

1. 按环境梳理待导入的 `Deployment`、`StatefulSet`、`CronJob` 清单（`kubectl get deploy,sts,cronjob -A`）：
   - 标注是否已被 ArgoCD Application 纳管或存在上游 Controller `ownerReferences`（不可重复导入）；
   - 标注是否存在明文敏感环境变量（需先迁移至 K8s Secret 或导入后改走平台加密 Secret）；
2. 制定分批导入计划：测试/UAT 环境 → 非核心生产服务 → 核心生产服务（建议每批 ≤ 10 个）；
3. 导入前保存现网 Pod 运行基线（`kubectl get pods -n <ns> -o wide`），用于验收导入全程 **0 重启**。

---

## 2. 深度护栏与兼容规则

平台在「扫描」与「执行前实时复检」双阶段强制执行深度护栏（`backend/internal/takeover/guardrails.go`）：

| 护栏项 | 级别 | 触发条件 | v2.0 平台处置方式 |
| --- | --- | --- | --- |
| **明文敏感环境变量** | **阻断（拒绝导入）** | 主容器或任意 `initContainers` 的 `env.value` 直接写明文敏感信息：① 键名命中 `password`/`passwd`/`secret`/`token`/`api_key`/`access_key`/`private_key`/`credential`（自动排除 `*_length`/`*_ttl`/`*_timeout`/`*_path`/`*_file`/`*_header`/`*_mode`/`*_enabled` 等非敏感配置）；② 值命中带口令连接 URI（如 `postgres://user:pass@host`、`redis://:pass@host`）或 JVM/CLI 内联密钥（如 `-D*.password=...`、`--token=...`） | 严防明文密码进入 GitLab。须先将敏感项迁入 K8s Secret 并改为 `envFrom` / `valueFrom.secretKeyRef` 引用，再重新扫描导入 |
| **HPA 探测失败（fail-closed）** | **阻断（执行阶段拦截）** | 优先查询 `autoscaling/v2`，`404` 自动降级 `autoscaling/v1`；若均失败（如 kubeconfig 缺 `horizontalpodautoscalers` `list` 权限），扫描透出 `hpa_probe_warning`，执行阶段严格 fail-closed 拒绝 | 按 `deploy/k8s/target-cluster-rbac.yaml` 补齐 `autoscaling` 权限，`kubectl auth can-i list horizontalpodautoscalers.autoscaling -A` 返回 `yes` 后重扫 |
| **HPA 副本托管兼容** | **自动兼容（0 重启纳管）** | 目标 `Deployment` / `StatefulSet` 存在关联的 `HorizontalPodAutoscaler` | 自动标记 `hpa_managed=true`：`kustomization.yaml` patch 省略静态 `replicas` 字段，UI 副本数置灰提示“由集群 HPA 动态接管”，并自动向 ArgoCD Application 注入 `/spec/replicas` `ignoreDifferences`，彻底消除副本拉锯 |
| **多容器 / Sidecar 锚定** | **交互确认** | Pod 模板包含多个容器（如业务主容器 + Envoy/日志 Sidecar） | 原生 YAML 完整保留所有 Sidecar 与 `initContainers`；导入时显式选定 `target_container`，后续发版仅精准覆盖该主容器镜像 |
| **伴生 Service / Ingress** | **可选同步导入** | 同命名空间存在关联该工作负载 Selector 的 `Service` 及指向该 Service 的 `Ingress` | 预览/导入时可勾选一并清洗生成同目录 `service.yaml` / `ingress.yaml` 并纳入 `kustomization.yaml` `resources` |
| **共享 ArgoCD 5 重防撞** | **强校验阻断** | 多环境共用同一套 ArgoCD 或同一目标 K8s 集群 | Application 名强制 `<app>-<env>`（超 63 字符保尾哈希截断）、同 `argocd_url` 全局重名拦截、同集群跨环境禁止绑定同一 `(namespace, kind, workload_name)` |

---

## 3. 端到端手动验证指南（测试/预发环境回归 SOP）

> 按本节可在真实集群完整验证「扫描 → 原生 YAML 预览与 `krusty` 零差异校验 → 导入 → 0 重启同步 → 安全非级联退场」闭环。

### 3.1 构造 4 类典型存量工作负载样本

```bash
kubectl create namespace uat-verify

# 样本 A：标准多副本 Deployment（带自定义不可变 selector 标签，验证 Rancher/手工异构标签无损保留）
cat <<'EOF' | kubectl -n uat-verify apply -f -
apiVersion: apps/v1
kind: Deployment
metadata:
  name: order-svc
spec:
  replicas: 2
  selector:
    matchLabels:
      app: order-svc
      version: stable
  template:
    metadata:
      labels:
        app: order-svc
        version: stable
    spec:
      containers:
        - name: order-svc
          image: nginxinc/nginx-unprivileged:1.27-alpine
          ports:
            - containerPort: 8080
EOF

# 样本 B：受 HPA 托管的 Deployment（验证 hpa_managed=true 自动免管 replicas）
kubectl -n uat-verify create deployment billing-hpa --image=nginxinc/nginx-unprivileged:1.27-alpine
kubectl -n uat-verify autoscale deployment billing-hpa --cpu-percent=70 --min=2 --max=5

# 样本 C：存量 CronJob（验证多负载类型导入与后续页面手动触发 Job）
kubectl -n uat-verify create cronjob nightly-report \
  --image=busybox:1.36 --schedule="0 3 * * *" -- /bin/sh -c "date && echo report-ok"

# 样本 D：含明文密码的违规 Deployment（验证深度护栏阻断）
kubectl -n uat-verify create deployment insecure-demo --image=nginxinc/nginx-unprivileged:1.27-alpine
kubectl -n uat-verify set env deployment/insecure-demo DB_PASSWORD=PlainSecret123!
```

记录导入前 Pod UID 与重启基线：

```bash
kubectl -n uat-verify get pods -o custom-columns=NAME:.metadata.name,UID:.metadata.uid,RESTARTS:.status.containerStatuses[0].restartCount
```

### 3.2 扫描 → 预览 → 导入 → 0 重启同步验证

1. **扫描核验**：进入侧边栏 **接管工作台**（`/takeover`）（或单应用详情页 **接入环境 → 选择集群已有存量负载收编**），选择对应环境点击 **扫描**：
   - `order-svc`（`Deployment`）与 `nightly-report`（`CronJob`）：状态 **可接管**；
   - `billing-hpa`（`Deployment`）：状态 **可接管**，并带 **HPA 托管** 标识；
   - `insecure-demo`：**不可勾选**，提示命中明文敏感环境变量 `DB_PASSWORD`。
2. **预览核验**：勾选 `order-svc`、`billing-hpa`、`nightly-report` 点击预览：
   - 查看清洗后的 `deployment.yaml` / `cronjob.yaml` 与 `kustomization.yaml`（已自动回填 `apiVersion`/`kind` 与环境身份横幅，剔除 `managedFields`/`uid`/`resourceVersion`，未注入 `restartedAt`）；
   - `billing-hpa` 的 `kustomization.yaml` 中不包含静态 `replicas` 字段；
   - `krusty` 试渲染校验通过，Pod 模板零差异。
3. **执行导入与同步**：点击批量导入，跳转任务页等待状态变为 **已接管，未同步** → 核对 ArgoCD Application 差异后，可单条点击 **同步**，或勾选多项 / 点击 **「一键同步全部」**（`POST /api/v1/takeover/tasks/:id/sync`，后台以最大 5 并发受控推进，单项失败不阻断其余项；若某应用接管后已有新发布或配置变更，会显式标出「接管后有变更」并预警），状态收敛至 **已接管，已同步**。
4. **核心三项结果断言**：

```bash
# 断言 1：现网业务 Pod UID 与 RESTARTS 与导入前 100% 一致（0 重启、0 重建！）
kubectl -n uat-verify get pods -o custom-columns=NAME:.metadata.name,UID:.metadata.uid,RESTARTS:.status.containerStatuses[0].restartCount

# 断言 2：GitLab 仓库已生成 envs/<环境名>/{order-svc,billing-hpa,nightly-report}/ 原生 Kustomize 清单（单次原子提交）

# 断言 3：ArgoCD Application 无级联删除 Finalizer，且 billing-hpa 自动带 /spec/replicas ignoreDifferences
kubectl -n argocd get application <billing-hpa-argocd-name> -o yaml | grep -E 'finalizers:|ignoreDifferences:|/spec/replicas'
```

---

## 4. 任务监控与常见问题排查

### 4.1 任务跟踪

- **接管工作台 → 任务**（`GET /api/v1/takeover/tasks`，分页参数 `page` / `page_size`，响应列表位于 `data.items`）：查看每个条目的 `workload_kind`、`workload_name`、`kustomize_path`（`envs/<env>/<app>`）、`hpa_managed`、GitLab Commit SHA 与 ArgoCD Application 状态；
- `failed` 条目在修复网络/凭证/权限根因后可点击 **重试失败应用**；`skipped` 条目属安全护栏有意跳过，需先消除冲突或敏感 env 后重新发起。

### 4.2 常见问题速查

| 现象 | 根因 | 处置方式 |
| --- | --- | --- |
| 扫描结果误显示「已纳管」 | 工作负载**顶层** `metadata.labels` 残留旧 `app.kubernetes.io/instance` 或 `argocd.argoproj.io/instance`，或 ArgoCD 实存同名 Application（注：v2.0 已忽略 `spec.template.metadata.labels` 中的历史标签，无需动 Pod 模板） | 确认无活跃 ArgoCD Application 管理后，仅移除工作负载顶层标签：`kubectl -n <ns> label deploy <name> app.kubernetes.io/instance- argocd.argoproj.io/instance-`（0 重启） |
| 提示「配置文件已存在且内容不同，需显式 overwrite」 | GitLab `envs/<env>/<app>/` 已存在文件 | 核实来源：若为废弃残留且无 ArgoCD 引用，勾选允许覆盖重跑；若为线上在用配置严禁覆盖 |
| ArgoCD 报 `HTTP 403: permission denied` 或 `project not permitted` | 环境配置的 ArgoCD Token 权限不足，或 `argocd_project` 未放行目标集群/命名空间 | 在环境管理点「测试连接」核验 `argocd_project`（默认 `default`），并在 `argocd-rbac-cm` 为该账号授权 `applications` 的 `get/create/update/delete/sync` |
| 导入后 `checksum/*` 注解随外部变化 | 历史 Helm/Operator 注入了顶层/Pod 模板 `checksum/*` 注解 | 平台创建 Application 时已自动为现网存量 `checksum/*` 生成 jsonPointer `ignoreDifferences` 免管；也可在应用环境页「免管字段」按需追加 |

---

## 5. 非级联安全退场（解绑）与历史清理只读核验

### 5.1 平台内标准安全退场（推荐）

v2.0 创建的所有 ArgoCD `Application` 默认**不挂载** `resources-finalizer.argocd.argoproj.io`：

- **单环境解绑**或**删除应用**时，删除弹窗默认锁定 **「仅解除平台纳管（保留现网运行 Pod）」**；
- 若勾选同步清理外部 ArgoCD 与 GitOps 目录，平台严格按 **「① 先非级联摘除 ArgoCD Application 并确认 CR 已消失 → ② 再提交 Git Commit 清理 `envs/<env>/<app>/` 目录」** 顺序执行，防止 ArgoCD `prune` 误删运行中的业务负载，同时不留 Git 脏文件。

### 5.2 运维手工单应用退场（应急 CLI）

若需绕过界面手工解除某个应用的 ArgoCD 纳管，**严禁不带保护参数直接删除带 finalizer 的历史 Application**：

```bash
# 1) 先置空 syncPolicy 与 finalizers（防止历史遗留 resources-finalizer 级联删除现网负载）
kubectl -n argocd patch application <argocd-app-name> --type=merge \
  -p '{"metadata":{"finalizers":null},"spec":{"syncPolicy":null}}'

# 2) 确认 finalizers 输出为空后，非级联仅删 Application 空壳
kubectl -n argocd get application <argocd-app-name> -o jsonpath='{.metadata.finalizers}{"\n"}'
kubectl -n argocd delete application <argocd-app-name> --cascade=orphan

# 3) 核验业务 Pod 零中断，再按需清理 GitLab envs/<env>/<app>/ 目录
kubectl -n <namespace> get pods -o wide
```

### 5.3 历史批量清理只读核验

平台已永久停用整批外部回滚按钮（原接口返回 `409 Conflict`）。对历史任务中曾派发过清理、待收尾的旧条目，管理员在原任务明细内填写核验依据触发只读核验——平台只读确认原仓库固定 HEAD 目录与 ArgoCD Application（原 Project 与全局双查）均已不存在后完成状态收尾，绝不补发外部删除。

## 6. 上线检查清单

见 [TAKEOVER_GO_LIVE_CHECKLIST.md](TAKEOVER_GO_LIVE_CHECKLIST.md)。
