# 应用部署配置与模板 values 编辑

入口：应用管理 → 应用详情 → 顶部环境选项卡 → **部署配置** Tab → 编辑 values → 同步至 **GitOps 模板仓库**。

已在目标环境完成「接入环境」GitOps 绑定的普通应用，以及具有有效接管绑定的应用，均可通过此入口按环境读取与编辑部署模板；已清理/退场的接管绑定不可编辑。

## 两段式「接入环境」与名称空间绑定

- 新建应用或为既有应用接入新环境时，先选择启用的 K8s 环境，再从该环境实时读取的 Active 名称空间中选择（接口 `GET /api/v1/environments/:id/namespaces`，需环境查看权限，目标集群凭据需 `list namespaces` 权限，只返回未处于删除状态的 Active 名称空间，不自动创建）；切换环境清空旧选择，可手动刷新。
- **两段式接入环境 API**：
  1. **预检**：`GET /api/v1/applications/:id/environments/:envId/preflight` —— 校验目标名称空间活性、GitOps 路径与现有模板文件兼容性，并探测目标集群是否存在同名存量工作负载（防止盲写覆盖）；
  2. **显式绑定**：`POST /api/v1/applications/:id/environments` —— 确认预检结果后，创建该环境的 GitOps 绑定记录并按需初始化模板目录。
- **GitOps 模板仓库配置**：在「系统设置 → **GitOps 模板仓库**」中配置唯一模板仓库地址（示例：`https://gitlab.example.com/devops/gitops-configs.git`），并提供有写入权限的凭据及目标分支。不使用应用源码仓库作为模板写入目标。
- **目录与存储架构**：
  - 模板产物按环境隔离落盘于 `apps/<环境名>/<应用名>/values.yaml`（与接管三件套同目录规范，同名应用跨环境互不覆盖），默认复用 `templates/generic`，其中 `app.namespace` 与所选名称空间一致；已有文件仅在应用名、名称空间与部署配置兼容时复用，不覆盖无关配置。
  - 每个「应用 × 环境」的独立绑定（`namespace`、`repo_url`、`revision`、`chart_path`、`values_path`）持久化于 **`application_gitops_bindings`** 多环境绑定表（迁移 `0068` 引入、`0079` 复跑幂等回填校验）。`applications.gitops` 列保留为主绑定回退读源（兼容历史单环境数据），后续 ArgoCD 部署、部署记录、Pod 查询、日志归属校验均按目标环境显式解析绑定表。

## 编辑已有模板

- 按 `?environment_id=<env_id>` 从 `application_gitops_bindings`（或主绑定回退）解析目标环境的 GitOps 仓库、分支与 values 路径，凭据取自系统设置中匹配的 **GitOps 模板仓库**。
- 保留用户输入的 YAML 原文和注释，不重新生成 values。
- 提交确认展示修改前后内容及目标分支，可填写提交说明。
- 校验单文档 YAML、重复键、1 MiB 大小、应用名称/命名空间，以及当前仓库快照的 Helm 渲染。此检查不替代 Kubernetes API 校验或上线审核。
- 文件版本来自 GitLab `last_commit_id`；先比较版本，再随更新请求提交，由 GitLab 防止并发覆盖。写入不自动重试，网络失败应先重新加载确认结果。
- 仓库、路径和分支完全由服务端绑定解析，不接受客户端指定目标文件。
- 读取需要应用查看权限及应用归属；提交需要应用编辑、部署创建权限，并且为应用负责人或管理员。环境要求审批时只读，不能通过此入口绕过审批。
- GitLab 提交只更新 values，不直接调用 ArgoCD Sync（开启 ArgoCD 自动同步的应用可能因提交而部署；常规发布走部署控制台的 S5 纯 GitOps 链路）。
- 提交失败保留编辑内容；刷新/关闭浏览器时提示未提交内容。离开应用前应提交或自行保存草稿，本功能不提供持久化草稿。

## 接口说明

- **读取 values**：`GET /api/v1/applications/:id/template-values?environment_id=<env_id>`（未传 `environment_id` 时回退主绑定，多环境应用建议始终显式传参）
- **提交 values**：`PUT /api/v1/applications/:id/template-values?environment_id=<env_id>`，请求体包含 `content`、`last_commit_id`、`message`，返回 `commit_id`。
