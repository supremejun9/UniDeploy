# 存量应用接管 · 运维手册

> 面向 SRE / 运维团队。覆盖接管功能的前置准备、深度护栏、日常监控、故障排查与退场/核验操作。
> 原理与架构见 [ARCHITECTURE.md](ARCHITECTURE.md)，开发/测试环境完整走查见 [takeover-manual-verification.md](takeover-manual-verification.md)。

## 1. 接管前的准备

### 1.1 GitOps 模板仓库

| 项 | 要求 |
| --- | --- |
| 仓库 | 建议独立空仓 `devops/deploy-templates`（或复用现网交付仓，独立目录） |
| Token | Project Access Token，scope `api`，角色 Maintainer；有效期纳入轮换计划 |
| 分支 | 默认分支（配置时填写，通常 `main`），接管写入与 ArgoCD 读取均使用该分支 |
| 保护分支 | 若分支受保护，需允许 Token 所属身份 push；否则接管写入 401/403 |

配置入口：UniDeploy → 系统设置 → **GitOps 模板仓库**（用途为模板仓）。保存后必须点 **测试连接**（校验项目可达、分支存在、Token 权限）。Token AES-256-GCM 加密落库，不回显；轮换时在界面更新即可。

接管产物按环境隔离落盘：`apps/<环境名>/<应用名>/{Chart.yaml,values.yaml,meta.yaml}`，同一应用接管到 dev 与 uat 互不覆盖。存量无环境目录的 `apps/<应用名>/` 产物仍可登记与在线编辑（兼容读取），新接管只操作环境目录；升级前建议先清理旧目录或升级后在 GitLab 手工迁移。

### 1.2 通用模板上传

```bash
GITLAB_URL=https://gitlab.example.com \
GITLAB_PROJECT=devops/deploy-templates \
GITLAB_TOKEN=glpat-xxx \
GITLAB_BRANCH=main \
./scripts/upload-templates.sh
```

上传后核对 GitLab 仓库存在 `templates/{java-springboot,go-generic,node-generic,generic}` 四套 chart。模板更新（修改 values 默认值/manifest 模板）后重新执行脚本即可——**注意**：模板变更会影响后续接管渲染结果，但不影响已接管应用（其 Application 引用同一模板路径，auto-sync 会应用新模板；变更前先在测试环境验证渲染一致性）。

### 1.3 权限配置

| 操作 | 权限点 | 建议授予 |
| --- | --- | --- |
| 扫描 | `environments:view` | ops |
| 预览 / 执行 / 重试 / 历史清理核验 | `deployments:create` | ops（生产环境还需对应生产发布权限） |
| 任务查看 | `deployments:view` | ops、developer（本应用成员视角不适用于接管任务列表） |
| GitOps 模板仓库配置 | `settings:manage` | admin |

通过「系统设置 → 角色管理」按权限矩阵勾选；生产环境接管建议使用自定义角色而非 admin 直操。同时，目标 K8s 集群接入凭据需具备最小 RBAC（见 `deploy/k8s/target-cluster-rbac.yaml`），**务必包含 `autoscaling` API 组 `horizontalpodautoscalers` 的 `list` 权限**，否则执行阶段将触发 HPA fail-closed 拦截。

### 1.4 存量应用梳理

1. 按环境列出待接管 Deployment 清单（`kubectl get deploy -A`），标注：
   - 是否已被 ArgoCD / 其它 controller 管理（有 Application 或 ownerReferences 的**不可接管**）；
   - 应用类型（匹配 4 套模板中的哪套）；
2. 制定**分批接管计划**：先测试环境 → 非核心生产应用 → 核心应用；每批建议 ≤ 10 个；
3. 每批接管前记录现网规格快照（`kubectl get deploy <n> -o yaml > backup.yaml`）作为兜底依据。

## 2. 深度护栏与拦截规则

为防止接管后造成副本震荡、密钥明文进入 Git 仓库或遗漏伴生状态组件，平台在「扫描」与「执行前复检」两阶段强制执行四类深度护栏（`backend/internal/takeover/guardrails.go`）：

| 护栏项 | 级别 | 触发条件 | 处理方式 |
| --- | --- | --- | --- |
| **HPA 副本管理冲突** | **阻断（拒绝接管）** | 目标 Deployment 存在关联的 `HorizontalPodAutoscaler`（HPA 实时调节 `spec.replicas`，接管后写入静态 `replicas` 会与 ArgoCD 产生持续震荡或拉回副本数） | 在扫描列表与执行复检均拦截。若确认需纳管，应先评估在模板中去掉静态 replicas 或为该 Application 配置 `ignoreDifferences` 忽略 `/spec/replicas` |
| **HPA 探测失败（fail-closed）** | **阻断（执行阶段拦截）** | 扫描优先查询 `autoscaling/v2`，遇 `404` 自动降级到 `autoscaling/v1`；若两个版本均查询失败（典型原因：目标集群 kubeconfig 缺少 `autoscaling` `horizontalpodautoscalers` `list` 权限或集群网络故障），扫描结果透出 `hpa_probe_warning`，**执行阶段严格 fail-closed 拒绝接管** | 按 `deploy/k8s/target-cluster-rbac.yaml` 为目标集群 ServiceAccount 授予 `autoscaling`（`horizontalpodautoscalers`）的 `list` 权限，重新扫描确认告警消除 |
| **明文敏感环境变量** | **阻断（拒绝接管）** | 扫描主容器与所有 `initContainers` 中直接写在 `env.value`（而非 `valueFrom` Secret/ConfigMap）的敏感配置：① 键名命中 `password`/`passwd`/`secret`/`token`/`api_key`/`access_key`/`private_key`/`credential`（自动排除 `*_length`/`*_ttl`/`*_timeout`/`*_path`/`*_file`/`*_header`/`*_mode`/`*_enabled` 等非敏感后缀减少误报）；② **值内容命中带凭证的连接 URI**（如 `postgres://user:pass@host`、`redis://:pass@host`）或 **JVM/CLI 内联密钥参数**（如 `-D*.password=...`、`--token=...`） | 防止明文口令被反推提交进 GitLab 模板仓。须先将敏感项迁移到 K8s Secret 并改为 `envFrom` / `valueFrom.secretKeyRef` 引用，再重新扫描接管 |
| **伴生工作负载告警** | 告警（可确认后接管） | 同命名空间下存在匹配同一应用/标签的 `StatefulSet` 或 `CronJob`（通用模板仅接管单个 Deployment，不会一并管理伴生有状态/定时任务） | 确认伴生组件由独立流程维护后，可继续接管该 Deployment |
| **Sidecar 容器提示** | 提示（可确认后接管） | Pod 模板中除主容器（`containers[0]`）外还声明了额外容器（如日志收集、代理、mesh 注入） | 预览阶段核对模板渲染是否完整保留 sidecar（若未保留会出现 major 差异并自动跳过） |

> **扫描与执行双闸复检**：除发起批量接管时同步拦截外，后台执行每个应用前还会再次实时探测目标集群；若在扫描到执行之间集群新增了 HPA 或明文敏感 env，平台会在触碰 GitLab 与 ArgoCD 之前立即阻断并标记失败。

## 3. 接管流程的监控

### 3.1 任务列表

侧边栏进入一级入口 **接管工作台**（`/takeover`）→ 「任务」Tab（或 `GET /api/v1/takeover/tasks`）查看历次任务：

- 任务状态与逐应用条目（pending / running / success / failed / skipped / rolled_back）；
- 每个条目附带：模板名、渲染一致性（none/minor/major + diff）、GitLab commit SHA、ArgoCD Application 名、错误原因；
- 任务页 3s 轮询，任务到达终态后停止。

**破坏性变更**（无版本化，外部直调脚本需同步修改）：

- 分页参数：`limit/offset` → `page/page_size`（`page` 从 1 起，`page_size` 默认 20、上限 100）；
- 响应体：`{"tasks": [...]}` → `{"items": [...], "total", "page", "page_size"}`，取列表由 `data.tasks` 改读 `data.items`，总数改读 `data.total`。

### 3.2 告警建议

现有 Prometheus 规则无接管专项指标，上线初期建议人工巡检 + 以下临时手段：

- 接管任务执行后核对三项终态：集群 Deployment 未变、GitLab 有原子提交、ArgoCD Synced；
- 可基于 `takeover_tasks` 表自行配置失败率告警（`failed / (success + failed)`，阈值建议 10%/批触发人工介入）。

### 3.3 接管失败的处理原则

- **failed**：处理根因后点「重试失败应用」（重置 failed→pending 重跑完整流水线）；
- **skipped**：平台有意跳过（安全护栏），**不要盲目重试**（重试也不会执行 skipped 项），先按原因处理；
- 单个应用的接管互不影响，失败不影响同批已成功项。

## 4. 常见问题排查

### 4.1 渲染不一致（major，item skipped）

- **现象**：条目显示「渲染不一致（major），拒绝接管；详情见 diff」，diff 字段列出模板无法表达的路径（如 `spec.template.spec.containers[0].stdin`、`hostNetwork`、`hostPath` 挂载等）。
- **排查**：展开 diff 核对字段路径与两侧取值，判断：
  1. 字段是否业务必需？必需 → 该应用不适合通用模板接管，走定制模板（fork 一套模板加入该字段后重试）或维持现状；
  2. 字段是否为废弃/无效配置？可先清理 Deployment 上的冗余字段再接管（注意清理本身是一次滚动更新，需变更窗口）。
- **`spec.selector.matchLabels.*` 差异**：selector 是 immutable 字段，Rancher 等工具创建的 Deployment 常在 selector 上带附加标签（如 `version: secondary`）。新版反推会写入 values 的 `selectorLabels` 并由模板原样渲染（gitops-configs 模板仓 commit `ec5b87e` 起）。若仍出现该差异，说明模板仓 chart 或后端未升级到支持 `selectorLabels` 的版本——两者必须同时就位（先同步模板仓，再部署后端），否则接管后首次 sync 也会因 selector immutable 失败。
- **Rancher workload selector 形态（selector 不含 `app` 键）**：Rancher 的 selector 只有 `workload.user.cattle.io/workloadselector` 一键。新版反推（`74853911`）置位 values 的 `selectorOmitApp`，模板跳过固定 `app` 渲染，selector 与现网逐键一致；旧版在此形态下渲染多余的 `app` 键，首 sync 必被 immutable 拒绝，须升级后重反推。同批覆盖的还有：pod 模板 `metadata.name`（`podTemplateName`）、pod 模板 webhook 注解（`extraPodAnnotations`，如 `yangtse.io/*`、`instrumentation.opentelemetry.io/*`）、滚动发布参数（`minReadySeconds`/`progressDeadlineSeconds` 显式渲染回，防接管首发布重置节奏）、`affinity: {}` 空对象比对归一化（模板仓 `ccde779`）。
- **`checksum/*` 注解差异**：原 chart 的内容哈希注解（如 `checksum/nginx-config`）随 ConfigMap 变化，反推快照渲染当下一致，但后续 ConfigMap 变更必漂移。新版（`80349fc6`）接管创建 ArgoCD Application 时自动对现网已有的 `checksum/*` 键生成 `ignoreDifferences` 免管（逐键 jsonPointer）；仅新登记生效，存量 Application 需手动 patch。

### 4.2 GitLab 冲突（item skipped：需显式 overwrite）

- **现象**：「模板文件已存在且内容不同，需显式 overwrite 才能覆盖」。
- **排查**：在 GitLab 查看 `apps/<环境>/<应用>/` 现有内容来源：
  1. 历史接管残留 → 确认无 ArgoCD Application 引用后，勾选「模板文件已存在时允许覆盖」重新接管；
  2. 人工维护的配置 → **不要覆盖**，人工合并差异后再接管，或放弃该应用接管。

### 4.3 ArgoCD Sync 超时 / Degraded（item failed）

- **现象**：「ArgoCD 接管失败: ... Degraded ...」；Application 保留供排查。
- **排查顺序**：
  1. ArgoCD UI 查看该 Application 的 Sync/Health 详情与事件；
  2. 常见根因：模板仓分支不可达（ArgoCD 未配置该仓库凭据/网络不通）、values 引用路径错误、`CreateNamespace` 失败（RBAC）；
  3. 处理后点「重试失败应用」；如 Application 已存在但状态异常，先在 ArgoCD 侧修复或删除该 Application 再重试（重试会重新走 GitLab 写入，内容相同则无新提交）。

### 4.4 ArgoCD 权限拒绝（item failed：HTTP 403 permission denied）

- **现象**：「ArgoCD 接管失败: 查询 Application 失败: HTTP 403: permission denied」。
- **原因**：环境配置的 ArgoCD Token 被 ArgoCD 自身 RBAC 拒绝（与 UniDeploy 权限无关，常规部署同样会受影响）。常见于：`argocd-rbac-cm` 未给该账号 `applications` 权限、Token 为 project 级限定 Token、或 `admin` 被禁用后账号无角色绑定。
- **修复**：在 `argocd-rbac-cm` 的 `policy.csv` 中为 Token 所属账号/组授予接管所需动作（get/create/update/delete/sync/action，范围可收紧为 `default/*`），并 `g, <账号>, role:unideploy` 绑定；处理后任务页点「重试失败应用」。

### 4.5 GitLab 认证/网络失败（item failed）

- **现象**：「模板仓写入失败」或「未配置应用模板仓」。
- **排查**：系统设置 → **GitOps 模板仓库** → 测试连接；确认模板仓配置存在且 Token 未过期；后端到 GitLab 的网络连通性；Token 权限是否含 `api`。

### 4.6 扫描结果异常

- **现象**：预期可接管的应用显示「已纳管」。
- **排查**：该 Deployment 带 `app.kubernetes.io/instance` 标签或 ArgoCD 已有同名 Application。若标签为历史遗留且无真实 Application 管理，可清理标签后重新扫描（注意评估清理影响）。

## 5. 批量外部回滚暂停、历史清理只读核验与手工退场

> **重要变更（安全收口）**：平台已**暂停批量外部回滚**能力——原整批回滚接口统一返回 `409 Conflict`（`已暂停批量外部回滚；已有清理请在原任务明细中核验`），前端界面亦已移除批量回滚按钮。平台不再由单次按钮触发整批删除外部 ArgoCD Application 或 GitLab 目录，防止并发变更或误操作扩大影响面。

### 5.1 历史清理只读核验流程

针对历史上已派发过外部清理动作、尚待收尾的接管任务明细：

1. 管理员进入 **接管工作台 → 任务详情**，定位对应已派发清理的历史条目；
2. 填写核验依据并触发只读核验；
3. 平台执行严格只读校验（**绝不补发外部删除**）：
   - 按原任务记录的模板仓库、原提交与绑定分支固定 HEAD 核对 `apps/<环境>/<应用>/{Chart.yaml,values.yaml,meta.yaml}` 三件套已不存在；
   - 分别按原 ArgoCD Project 与不限 Project 两次查询 ArgoCD Application；
   - 仅当仓库三件套与两次 ArgoCD 查询均明确返回不存在时，才落库核验通过并完成历史条目收尾；若出现权限不足、读取失败、分支 HEAD 漂移或同名对象仍存在，则拒绝核验并保留原登记状态供人工排查。

### 5.2 单应用手工退场（脱离 ArgoCD 纳管）

若某个已接管应用确需退出 ArgoCD 纳管，由运维按单应用变更单手工执行（**切勿带 `--cascade` 级联删除集群工作负载**）：

```bash
# 1) 优先取消 ArgoCD Application 级联删（确保 finalizer 不会顺带删除现网 Deployment）
#    --cascade=false 会仅删除 Application 对象，集群内运行的 Deployment/Pod 原样保留
argocd app delete <argocd-app-name> --cascade=false

# 2) 核对现网 Deployment 与 Pod 均健在
kubectl -n <namespace> get deploy <app-name> -o wide

# 3) 按需在 GitOps 模板仓库删除对应环境目录 apps/<env>/<app>/ 并提交变更记录
```

退场后集群内原有 Deployment 由现网配置继续平稳运行；如需重新接管，先确认 ArgoCD Application 与旧 Git 目录均已清理完毕，再走常规接管流程。

### 5.3 上线前护栏与退场演练

上线前在测试环境完成以下验证（替代旧版整批回滚演练）：

1. 深度护栏验证：构造含 HPA 与明文敏感 env 的样本 Deployment，确认扫描标红、执行被同步阻断；
2. 正常接管闭环：对合规样本完成「扫描 → 预览 → 执行 → 核对三项终态 → 手动确认同步」；
3. 手工退场验证：按 §5.2 使用 `--cascade=false` 退场，确认 ArgoCD Application 删除且集群 Deployment 零中断。

## 6. 上线检查

见 [TAKEOVER_GO_LIVE_CHECKLIST.md](TAKEOVER_GO_LIVE_CHECKLIST.md)。
