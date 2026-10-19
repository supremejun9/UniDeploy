# 统一接管应用与平台应用的部署形态设计

日期：2026-10-13

## 背景与目标

1. 接管应用与平台创建应用在管理体验上做到无差别（展示 + 部署链路全统一）。
2. ArgoCD Application 的 `spec.project` 不再写死 `zh`，按环境名派生：环境名 `dev` → project `dev`，`prod` → project `prod`。

## 现状差异

| 维度 | 平台应用 | 接管应用 |
|---|---|---|
| Application 形态 | 单 source + `helm.parameters(image.tag)` + auto-sync | 双 source（`$values` ref）+ 无参数 + 手动 sync |
| 镜像注入 | Application helm 参数 `image.tag` | GitLab values 文件 patch（`patchValuesImage`） |
| project | 模板写死 `zh` | 登记时读取 live（`zh`） |
| 定制参数 | `apps/<name>/values.yaml`（在线编辑，两态已统一） | 同左 |

两种应用的 chart/values 布局相同：chart 在 `templates/<name>`（或 GitOps 绑定 ChartPath），values 在 `apps/<name>/values.yaml`。`GetValues/SaveValues` 已对两类应用无差别。

`zh` 写死位置：
- `backend/internal/argocd/templates/application.yaml:9`（平台模板）
- `backend/internal/takeover/argosync.go:63`（接管渲染）
- `backend/internal/argocd/client.go:253`（HasApplication 存在性查询 `?project=zh`）
- `backend/internal/service/takeover_manual_sync.go:47`（手动同步校验 `binding.Project != "zh"`）

## 设计

### 1. project 规则（环境名）

- `argocd.ApplicationSpec` 新增 `Project` 字段；模板改为 `project: "{{ .Project }}"`。
- 部署渲染处填 `Project: env.Name`。
- `HasApplication(ctx, name)` → `HasApplication(ctx, name, project)`，调用方传环境名（403/404 判定语义不变，仅 project 来源动态化）。
- `SyncItem` 校验放宽：`binding.Project` 为 `zh`（存量）或环境名均放行，其余拒绝（错误信息提示重新登记）。登记流程（`takeover_registration.go`）维持「读取 live project 存 binding」现状，仅非空校验。
- `validateGitOpsSource` 的 project 比对（读 live、比 binding）不变；部署链路统一后该函数随 `deployGitOpsImage` 一并删除（见第 3 节）。

### 2. 接管 Application 形态统一

`RenderTakeoverApplication` 重构为复用平台模板 `argocd.RenderApplicationMap` + 追加接管标签（`app.kubernetes.io/managed-by: unideploy`、`unideploy.io/takeover`、`unideploy.io/source-deployment`）；`ArgoAppConfig` 新增 `Project`（=环境名），`ArgoAppManager.Has` 同步携带 project 参数。单 source 化直接复用 `applyApplicationGitOpsSpec` 的约定：

- `source.path = ChartPath`（`templates/<name>`）
- `source.helm.valueFiles = ["../../" + ValuesPath]`（单 source 下相对 chart path，与 GitOps 平台应用一致，等价替换 `$values` ref 双 source）
- `destination.server = https://kubernetes.default.svc`、`destination.namespace = binding.Namespace`
- `releaseName = app.Name`、`UseValuesReplicas`（副本以 values 为准，不注入参数）

与平台 GitOps 应用的差异仅两点（安全要求，接管瞬间不得突变工作负载）：

- `syncPolicy.automated` 关闭（首次平台部署时由 `EnsureApplication` upsert 自然开启）
- 不带 `image.tag` helm 参数（避免接管瞬间用模板默认镜像覆盖现有工作负载）

### 3. 部署链路统一

- `Deploy` 删除 `app.Takeover != nil` 走 `deployGitOpsImage` 的分支：接管应用同样走 `client.EnsureApplication(ctx, spec)`。spec 的 path/revision/argoName/namespace 已从 binding 取值（`deployment_service.go:288-300` 保留），`applyApplicationGitOpsSpec` 扩展为对 takeover 应用填充 `RepoURL=binding.RepoURL`、`DestinationServer` 集群内地址、`ValuesFiles`、`ReleaseName`、`UseValuesReplicas`。

**RepoURL 取值语义**（两类应用互不影响）：

- 接管应用：统一后取 `app.Takeover.RepoURL`（模板仓，登记时从 live Application 读取），不再取 `app.GitRepo`（接管应用源码仓可留空）。
- 平台应用维持现状：`app.GitOps != nil` 时取 GitOps 绑定仓（`applyApplicationGitOpsSpec` 现有逻辑）；无绑定的普通平台应用回退 `app.GitRepo`。本次不改平台应用取值链路。

**迁移后首次部署安全校验**（接管形态迁移到平台形态的第一次 `EnsureApplication`，以 live spec 缺少 `image.tag` 参数识别）：

1. 干跑渲染对比：`takeover.RenderChart` 分别渲染 current（chart+values，无参数）与 target（chart+values+`image.tag` 参数）的 Deployment。
2. 差异仅含 metadata / 非工作负载字段 → 正常 upsert（auto-sync 开启）。
3. 差异包含工作负载相关字段（replicas/env/resources 等，用户主动升级的镜像差异放行）→ 拦截并返回 40901 + `detail`（`type: workload_change_requires_confirmation`、`target_image`、逐条 `diff`: path/existing/rendered）；前端确认 Modal 展示差异，用户确认后带 `force: true` 重提交（force 持久化到 `deployment_records.force`，审批执行透传）。

- 首次部署前置校验：接管应用首次 `EnsureApplication` 前校验 values 镜像结构可被 `image.tag` 参数覆盖（`image.repository`/`image.tag` 分离结构；复用 `primaryImageNode` 解析），不兼容时返回明确报错指引修改 chart 模板。
- 删除 `deployGitOpsImage` 及 `SyncDeployment` 中的接管校验分支（457-463 行，统一后 live 即平台形态，`validateGitOpsSource` 的 parameters 拒绝逻辑会误拦）；`validateGitOpsSource`、`patchValuesImage` 一并删除。
- `GitOpsImage` 字段与 `matchesGitOpsImage` 保留：存量在途部署记录的轮询匹配仍依赖；新部署不再写入。
- **存量在途记录清理**：新增 `FailStaleActiveDeployments`（仿照 `FailStaleApprovedDeployments` / `ExpireStaleApproved`），将 pending/running 停留超过 7 天的记录收敛为 failed，随审批超时扫描器同周期调用；终态后 `GitOpsImage` 不再参与轮询匹配，字段成为纯历史数据，避免长期包袱。

### 4. 前端展示统一

`ApplicationDetail.tsx` `GitOpsBindingSection`：

- 字段列表统一（两种应用都展示）：管理方式、环境、命名空间、ArgoCD 项目、ArgoCD 应用、分支、GitOps 仓库、Chart 路径、Values 路径。
- 平台应用的 ArgoCD 项目按环境名派生展示；修正注释「平台应用固定由后端模板写死 zh」。
- 其余 takeover 分支（ApplicationEditor 源码仓库可留空、dockerfile_path 显示等构建面差异）不在本次范围。

## 定制参数说明（不受影响）

各应用的定制参数（resources、env、nodeSelector 等，每个应用各不相同）全部存放在 `apps/<name>/values.yaml`，chart 从 values 读取；在线编辑能力两态已统一。统一方案不改变 values 管理机制。部署注入仅 `image.tag` 一项参数；副本数走 `UseValuesReplicas`（values 为准）。

## 存量迁移与前置条件

1. **ArgoCD 需预建以环境名命名的 AppProject**（`zh` 为预建项目）。project 不存在时创建/更新 Application 会被 ArgoCD 拒绝，失败信息需明确指引（「请在 ArgoCD 创建名为 <env> 的 AppProject 并授权对应集群/命名空间」）。
2. 存量已接管应用（project=zh、双 source 形态）：下次平台部署时 `EnsureApplication` upsert 自动迁移为平台形态（project=环境名、单 source、auto-sync 开、镜像参数注入）。迁移前手动同步走原确认流程（校验已放宽 zh/环境名）。
3. 存量整串镜像结构的定制 chart（values 中 `containers[].image` 为整串）：需将 chart 模板拆为 `repository`/`tag` 分离结构；首次部署校验会拦截并提示。

## 实施顺序（两步）

**第一步（低风险，先行）**：

- project 动态化（`ApplicationSpec.Project` + 模板变量 + 部署渲染 `env.Name`）
- 删除 4 处 `zh` 写死（模板、接管渲染、HasApplication、SyncItem 校验放宽）
- 前端 GitOps 绑定展示统一

**第二步（第一步验证通过后）**——已完成（2026-10-13，含前端确认 Modal 与全量回归）：

- ✅ 单 source 化（验证渲染等价性：同仓库双 source `$values` 与相对路径 valueFiles 渲染结果一致）
- ✅ 部署链路统一（含迁移首次部署安全校验 `EnsureApplicationSafe`、values 镜像结构前置校验；安全校验实现为 40901 + diff 确认 + force 重提交，而非原定的 pending + 手动同步）
- ✅ `deployGitOpsImage`/`validateGitOpsSource`/`patchValuesImage` 删除
- ⬜ 存量在途记录清理（`FailStaleActiveDeployments`）——未实施，可作为后续增强

## 测试

- 后端：模板渲染含 Project（`client_test.go` 断言 `project: zh` 改环境名）；`argosync` 渲染单 source 形态与标签；`SyncItem` 校验 zh/环境名/其他三分支；`Deploy` 统一路径（接管应用走 EnsureApplication、RepoURL 取 binding）；首次部署镜像结构校验；`HasApplication` 新签名。
- 前端：`ApplicationDetail.test.tsx` GitOps 绑定统一字段断言。
- 回归：`deployment_service` / `deployment_gitops` / `takeover_*` 既有用例随签名与行为更新。
