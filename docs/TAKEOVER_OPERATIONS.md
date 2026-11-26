# 存量应用接管 · 运维手册

> 面向 SRE / 运维团队。覆盖接管功能的前置准备、日常监控、故障排查与回滚操作。
> 原理与架构见 [ARCHITECTURE.md](ARCHITECTURE.md)，开发/测试环境完整走查见 [takeover-manual-verification.md](takeover-manual-verification.md)。

## 1. 接管前的准备

### 1.1 GitLab 模板仓

| 项 | 要求 |
| --- | --- |
| 仓库 | 建议独立空仓 `devops/deploy-templates`（或复用现网交付仓，独立目录） |
| Token | Project Access Token，scope `api`，角色 Maintainer；有效期纳入轮换计划 |
| 分支 | 默认分支（配置时填写，通常 `main`），接管写入与 ArgoCD 读取均使用该分支 |
| 保护分支 | 若分支受保护，需允许 Token 所属身份 push；否则接管写入 401/403 |

配置入口：UniDeploy → 系统设置 → GitLab 仓库 → 用途选 **模板仓（template）**。保存后必须点 **测试连接**（校验项目可达、分支存在、Token 权限）。Token AES-256-GCM 加密落库，不回显；轮换时在界面更新即可。

接管产物按环境隔离落盘：`apps/<环境名>/<应用名>/{Chart.yaml,values.yaml,meta.yaml}`，同一应用接管到 dev 与 uat 互不覆盖。存量无环境目录的 `apps/<应用名>/` 产物仍可登记与在线编辑（兼容读取），但新接管与回滚只操作环境目录；升级前建议先回滚旧接管任务，或升级后在 GitLab 手工迁移旧目录。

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
| 预览 / 执行 / 重试 / 回滚 | `deployments:create` | ops |
| 任务查看 | `deployments:view` | ops、developer（本应用成员视角不适用于接管任务列表） |
| GitLab 仓库配置 | `settings:manage` | admin |

通过「系统设置 → 角色管理」按权限矩阵勾选；生产环境接管建议使用自定义角色而非 admin 直操。

### 1.4 存量应用梳理

1. 按环境列出待接管 Deployment 清单（`kubectl get deploy -A`），标注：
   - 是否已被 ArgoCD / 其它 controller 管理（有 Application 或 ownerReferences 的**不可接管**）；
   - 应用类型（匹配 4 套模板中的哪套）；
2. 制定**分批接管计划**：先测试环境 → 非核心生产应用 → 核心应用；每批建议 ≤ 10 个；
3. 每批接管前记录现网规格快照（`kubectl get deploy <n> -o yaml > backup.yaml`）作为兜底依据。

## 2. 接管流程的监控

### 2.1 任务列表

「接管存量应用 → 任务」页（或 `GET /api/v1/takeover/tasks`）查看历次任务：

- 任务状态与逐应用条目（pending / running / success / failed / skipped / rolled_back）；
- 每个条目附带：模板名、渲染一致性（none/minor/major + diff）、GitLab commit SHA、ArgoCD Application 名、错误原因；
- 任务页 3s 轮询，任务到达终态后停止。

**破坏性变更**（无版本化，外部直调脚本需同步修改）：

- 分页参数：`limit/offset` → `page/page_size`（`page` 从 1 起，`page_size` 默认 20、上限 100）；
- 响应体：`{"tasks": [...]}` → `{"items": [...], "total", "page", "page_size"}`，取列表由 `data.tasks` 改读 `data.items`，总数改读 `data.total`。

### 2.2 告警建议

现有 Prometheus 规则无接管专项指标，上线初期建议人工巡检 + 以下临时手段：

- 接管任务执行后核对三项终态：集群 Deployment 未变、GitLab 有原子提交、ArgoCD Synced；
- 可基于 `takeover_tasks` 表自行配置失败率告警（`failed / (success + failed)`，阈值建议 10%/批触发人工介入）。

### 2.3 接管失败的处理原则

- **failed**：处理根因后点「重试失败应用」（重置 failed→pending 重跑完整流水线）；
- **skipped**：平台有意跳过（安全护栏），**不要盲目重试**（重试也不会执行 skipped 项），先按原因处理；
- 单个应用的接管互不影响，失败不影响同批已成功项。

## 3. 常见问题排查

### 3.1 渲染不一致（major，item skipped）

- **现象**：条目显示「渲染不一致（major），拒绝接管；详情见 diff」，diff 字段列出模板无法表达的路径（如 `spec.template.spec.containers[0].stdin`、`hostNetwork`、`hostPath` 挂载等）。
- **排查**：展开 diff 核对字段路径与两侧取值，判断：
  1. 字段是否业务必需？必需 → 该应用不适合通用模板接管，走定制模板（fork 一套模板加入该字段后重试）或维持现状；
  2. 字段是否为废弃/无效配置？可先清理 Deployment 上的冗余字段再接管（注意清理本身是一次滚动更新，需变更窗口）。
- **`spec.selector.matchLabels.*` 差异**：selector 是 immutable 字段，Rancher 等工具创建的 Deployment 常在 selector 上带附加标签（如 `version: secondary`）。新版反推会写入 values 的 `selectorLabels` 并由模板原样渲染（gitops-configs 模板仓 commit `ec5b87e` 起）。若仍出现该差异，说明模板仓 chart 或后端未升级到支持 `selectorLabels` 的版本——两者必须同时就位（先同步模板仓，再部署后端），否则接管后首次 sync 也会因 selector immutable 失败。
- **Rancher workload selector 形态（selector 不含 `app` 键）**：Rancher 的 selector 只有 `workload.user.cattle.io/workloadselector` 一键。新版反推（`74853911`）置位 values 的 `selectorOmitApp`，模板跳过固定 `app` 渲染，selector 与现网逐键一致；旧版在此形态下渲染多余的 `app` 键，首 sync 必被 immutable 拒绝，须升级后重反推。同批覆盖的还有：pod 模板 `metadata.name`（`podTemplateName`）、pod 模板 webhook 注解（`extraPodAnnotations`，如 `yangtse.io/*`、`instrumentation.opentelemetry.io/*`）、滚动发布参数（`minReadySeconds`/`progressDeadlineSeconds` 显式渲染回，防接管首发布重置节奏）、`affinity: {}` 空对象比对归一化（模板仓 `ccde779`）。
- **`checksum/*` 注解差异**：原 chart 的内容哈希注解（如 `checksum/nginx-config`）随 ConfigMap 变化，反推快照渲染当下一致，但后续 ConfigMap 变更必漂移。新版（`80349fc6`）接管创建 ArgoCD Application 时自动对现网已有的 `checksum/*` 键生成 `ignoreDifferences` 免管（逐键 jsonPointer）；仅新登记生效，存量 Application 需手动 patch。

### 3.2 GitLab 冲突（item skipped：需显式 overwrite）

- **现象**：「模板文件已存在且内容不同，需显式 overwrite 才能覆盖」。
- **排查**：在 GitLab 查看 `apps/<环境>/<应用>/` 现有内容来源：
  1. 历史接管残留 → 确认无 ArgoCD Application 引用后，勾选「模板文件已存在时允许覆盖」重新接管；
  2. 人工维护的配置 → **不要覆盖**，人工合并差异后再接管，或放弃该应用接管。

### 3.3 ArgoCD Sync 超时 / Degraded（item failed）

- **现象**：「ArgoCD 接管失败: ... Degraded ...」；Application 保留供排查。
- **排查顺序**：
  1. ArgoCD UI 查看该 Application 的 Sync/Health 详情与事件；
  2. 常见根因：模板仓分支不可达（ArgoCD 未配置该仓库凭据/网络不通）、values 引用路径错误、`CreateNamespace` 失败（RBAC）；
  3. 处理后点「重试失败应用」；如 Application 已存在但状态异常，先在 ArgoCD 侧修复或删除该 Application 再重试（重试会重新走 GitLab 写入，内容相同则无新提交）。

### 3.4 ArgoCD 权限拒绝（item failed：HTTP 403 permission denied）

- **现象**：「ArgoCD 接管失败: 查询 Application 失败: HTTP 403: permission denied」。
- **原因**：环境配置的 ArgoCD Token 被 ArgoCD 自身 RBAC 拒绝（与 UniDeploy 权限无关，常规部署同样会受影响）。常见于：`argocd-rbac-cm` 未给该账号 `applications` 权限、Token 为 project 级限定 Token、或 `admin` 被禁用后账号无角色绑定。
- **修复**：在 `argocd-rbac-cm` 的 `policy.csv` 中为 Token 所属账号/组授予接管所需动作（get/create/update/delete/sync/action，范围可收紧为 `default/*`），并 `g, <账号>, role:unideploy` 绑定；处理后任务页点「重试失败应用」。

### 3.5 GitLab 认证/网络失败（item failed）

- **现象**：「模板仓写入失败」或「未配置应用模板仓」。
- **排查**：系统设置 → GitLab 仓库 → 测试连接；确认 purpose=template 的仓库存在且 Token 未过期；后端到 GitLab 的网络连通性；Token 权限是否含 `api`。

### 3.6 扫描结果异常

- **现象**：预期可接管的应用显示「已纳管」。
- **排查**：该 Deployment 带 `app.kubernetes.io/instance` 标签或 ArgoCD 已有同名 Application。若标签为历史遗留且无真实 Application 管理，可清理标签后重新扫描（注意评估清理影响）。

## 4. 回滚操作

### 4.1 整批回滚（界面）

任务页 → 「回滚」→ 确认。影响范围（确认框已说明）：

- 删除该任务所有 **success** 条目对应的 ArgoCD Application；
- 删除 GitLab `apps/<环境>/<应用>/` 三件套（每个应用一个删除提交）；
- **集群 Deployment 原样保留**，业务不中断；
- skipped / failed 条目不受影响，条目状态置为 rolled_back。

### 4.2 单应用回滚

界面暂无单项回滚入口，两种方式：

```bash
# 方式一：ArgoCD CLI 删除 Application（Git 文件保留，可再次接管覆盖）
argocd app delete <app>-<env>

# 方式二：GitLab 直接删除 apps/<env>/<app>/ 目录后，ArgoCD Application 需手工删除
```

删除 Application 后集群 Deployment 由原配置继续运行；如需重新接管，直接重走接管流程（Git 文件不存在则无冲突）。

### 4.3 回滚演练

上线前在测试环境完成一次完整演练（步骤见 [takeover-manual-verification.md](takeover-manual-verification.md) 第 8 节）：接管 → 验证三项终态 → 回滚 → 验证 Application 删除、Git 目录删除、Deployment 保留。

## 5. 上线检查

见 [TAKEOVER_GO_LIVE_CHECKLIST.md](TAKEOVER_GO_LIVE_CHECKLIST.md)。
