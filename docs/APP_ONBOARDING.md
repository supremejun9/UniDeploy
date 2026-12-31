# 应用接入 Onboarding 指南

> 面向**应用负责人**与平台管理员：把一个应用接入 UniDeploy 前，各方要准备什么、按什么顺序做、做完怎么验收。操作细节（页面按钮级）见 [USER_GUIDE.md](USER_GUIDE.md)；部署平台本身见 [DEPLOYMENT.md](DEPLOYMENT.md)。

## 1. 角色与职责划分

| 角色 | 负责什么 |
|---|---|
| 平台管理员 | 环境/集群登记（含 ArgoCD 目标集群地址、`AppProject`、可选环境封网/角色控版/非生产定时休眠/构建集群借用 `build_env_id`）、**GitOps 配置仓库**、**构建凭证（含代码克隆 Git Token）**、镜像凭证（含到期时间与一键重推集群 PullSecret）、项目组（`project_groups`）批量授权、基础镜像与构建模板、通知渠道、生产环境标记（`is_production`） |
| 应用负责人 | 应用登记（可归属项目组继承成员）、两段式「接入环境」预检与 Kustomize 初始化（或存量负载 0 重启收编）、运行配置/`configMapGenerator` 配置文件/加密业务 Secret 维护、按环境配置流水线（支持分支、`tag_push` 与 Monorepo `watch_paths` 过滤）、首次构建/部署/跨仓晋升验证 |
| 审批人 | 审批链或 DAG 审批节点中配置的用户/角色（支持多角色并集匹配）；在统一「待审批」中心处理审批单 |

> 权限边界：应用维度走 RBAC（24 权限点）+ 应用成员归属双层，非成员全链路 404。

## 2. 接入前准备清单（应用负责人自查）

| # | 事项 | 说明 |
|---|---|---|
| 1 | **代码仓与克隆凭证** | Git 地址与只读 Token；代码克隆凭证已收敛至「系统设置 → **构建凭证 → Git Token**」，由管理员登记后供流水线按 host/绑定消费 |
| 2 | **镜像仓与 Dockerfile 三选一** | 仓库类型（Harbor / DockerHub / SWR）与地址；构建配置按环境独立存储（0066），支持 **仓库内 Dockerfile（`repo`）/ 平台模板（`template`，版本钉住 0074）/ 平台托管自定义内容（`inline`，自动解析 `ARG` 参数）** 三选一，完整操作与多语言样例见 [BUILD_DOCKERFILE_GUIDE.md](BUILD_DOCKERFILE_GUIDE.md)；拉推凭证在「系统设置 → 镜像凭证」由管理员登记 |
| 3 | **构建方式与 DevSecOps 安全扫描** | 二选一：**DAG 可视化编排（推荐，内置 11 大节点含墨菲/CodeQL/SonarQube/MonkeyCode 原生安全扫描，完全脱离 Jenkins）** 或 **Jenkins Job**（历史存量兼容）。内置模板库支持一键套用「K8s Java 标准发布 + 安全扫描」与「K8s 前端标准发布 + 安全扫描」 |
| 4 | **构建凭证** | 平台级「构建凭证」对象由管理员创建；应用负责人在对应环境的**流水线配置**或 DAG `buildkit` 节点中绑定（改绑需 `pipelines:configure` 权限）。注意：凭证仍为平台级共享对象（环境级凭证隔离未达成，见 UAT_LAUNCH_PLAN §2.3），**不要绑定生产密钥**；镜像仓库 / Dockerfile 构建配置与流水线本身已按环境隔离（0066 / 0077） |
| 5 | **目标环境** | 应用要部署到哪些环境；生产环境必须已被管理员显式标记 `is_production`（与名称无关） |
| 6 | **审批需求** | 环境是否开审批；多级链的每步审批人（用户或角色，支持多角色并集匹配）与模式（any/all）找管理员配；DAG 审批节点同样接入「待审批」统一中心（S4） |
| 7 | **初始规格与访问入口** | v2.0 已废除公共 Helm 模板：新建应用或接入无存量环境时直接填写监听端口（可选同步创建 `Service`）与资源规格预设（轻量/标准/大内存），自动生成原生 `deployment.yaml` + `kustomization.yaml` 落入 `envs/<env>/<app>/` |

## 3. 接入步骤（建议顺序）

1. **管理员**：登记目标环境（kubeconfig / ArgoCD Token AES-256-GCM 加密落库，目标集群按 `deploy/k8s/target-cluster-rbac.yaml` 授权）→ 测试连通（自动校验 K8s、ArgoCD 与 `AppProject`）→ 配置「系统设置 → GitOps 配置仓库」与「构建凭证 → Git Token」→ 按需创建项目组、配置审批链与 `is_production`。
2. **应用负责人**：应用管理 → 新建应用（名称、可选归属项目组、镜像仓类型、监听端口与初始配额档位）→ 在 **应用设置 → 成员管理**（或项目组抽屉）通过关键字**自助搜索用户**添加成员与负责人（不再手输 UUID；仅唯一负责人禁止删除）。
3. **应用负责人（双场景接入环境）**：在应用详情点击 **接入环境** → 选择目标环境与命名空间（支持新建合法 Namespace）→ 触发预检，支持「无存量全新初始化（可从已有环境如 `uat` 一键克隆基线）」与「有存量同名/异名工作负载 0 重启原地收编」；绑定后可在 **配置与密钥** Tab 统一维护 `配置文件 (ConfigMap)`、`加密密钥 (Secret)` 与 `部署清单 (YAML)`。
4. **应用负责人 / 管理员（按环境配置或批量下发流水线）**：切换应用详情顶部目标环境选项卡 → **应用设置 → 构建配置**（维护该环境的镜像仓 / Dockerfile 或钉住版本的构建模板）→ **流水线** Tab（按「应用 × 环境」独立配置，选择 DAG 或 Jenkins 引擎、按需开启 Git Push 分支过滤 / Git Tag 标签推送触发 / Monorepo `watch_paths` 变更路径过滤，并绑定构建凭证）；大批量存量接管后，管理员可直接在 **系统设置 → 流水线模板 → 下发** 按环境一键批量下发标准发布模板（自动跳过手工自定义应用并保留私有构建参数）；DAG 节点 config 字段见 [DAG_NODE_REFERENCE.md](DAG_NODE_REFERENCE.md)。
5. **构建验证**：点击 **触发运行** → 构建记录看日志与产物 `IMAGE_REF`；DAG 运行点「查看 DAG」逐节点核对。
6. **首次部署（v2.0 原生 Kustomize GitOps）**：选择环境 + 镜像 Tag（支持平台制品与 Harbor/SWR 远端实时 Tag，可选开启「先发 1 台金丝雀验证」）→ 平台先做目标仓库 `HEAD Manifest` 预检并将目标容器镜像写入 `envs/<env>/<app>/kustomization.yaml`（经 `krusty` 试渲染校验），再由 ArgoCD 同步收敛到 success（同步完成后自动进入 5 分钟异步稳定观察窗）。
7. **审批验证**（开了审批的环境或含 DAG 审批节点）：确认通知送达、顶部「待审批」中心与侧栏角标经 SSE 实时更新、多角色并集匹配生效、批准后自动执行、拒绝/过期行为符合预期。
8. **回滚与跨环境晋升验证**：发布记录里对 success 记录执行回滚（支持「仅回滚镜像」与「整目录配置完整还原」双模式及 `krusty` Diff 预览，需填原因），确认回滚收敛；在 `uat` 成功记录点击「晋升」，验证跨环境缺失 `env` Key 预警与 `crane` 跨仓镜像同步（如 Harbor → 华为云 SWR）。

## 4. 接入验收清单（接入完成的标准）

- [ ] 应用成员与权限正确（非成员不可见）
- [ ] 构建成功且 `IMAGE_REF` 与实际推送镜像一致
- [ ] 部署 success，ArgoCD Application Synced/Healthy，资源树/日志可查
- [ ] 生产环境部署被门禁正确拦截/放行（显式 `is_production`）
- [ ] 审批链行为符合配置（any/all、超时过期）
- [ ] 回滚成功且发布记录展示 `rollback_from` 关联
- [ ] （可选）订阅方收到 `deployment.succeeded` Webhook 且验签通过（[WEBHOOK_EVENTS.md](WEBHOOK_EVENTS.md)）

## 5. UAT 阶段特别约束

- 凭证使用 UAT 专用值，不接真实生产密钥（第 12 项部分达成：凭证平台级共享）。
- 生产标记仅用于验证门禁语义，UAT 环境不承载真实生产流量。
- NetworkPolicy / HPA 在 UAT 集群可能未生效/未配置，接入应用时按 [UAT_LAUNCH_PLAN.md](UAT_LAUNCH_PLAN.md) §3 的限制执行。

## 6. 常见坑

| 现象 | 原因/处理 |
|---|---|
| 构建报「凭证无效或没有访问权限」 | 核对「系统设置 → 构建凭证 → Git Token」是否配置正确且覆盖代码仓 host；若写入 GitOps 配置仓失败则检查「GitOps 配置仓库」Token 是否具备写权限 |
| 应用列表显示「未同步」 | 部署配置快照尚未回填；后台 5 分钟内补齐或触发一次保存 |
| 「部署配置」编辑不可用 | 当前环境尚未通过「接入环境」完成 GitOps 绑定，或应用处于已清理接管状态 |
| 部署一直 running 不收敛 | 目标镜像判定要求 Git 提交生效且 live 镜像真切换；查 ArgoCD 是否 Degraded / 镜像拉取失败 |
| DAG 节点 failed「未获取到 WORKSPACE_REF」 | 上游 git_clone 未成功或未连线；检查依赖顺序 |
