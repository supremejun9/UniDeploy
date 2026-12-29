# DAG 节点 config 字段参考

> 面向流水线画布深度用户与后端集成。7 种节点的 `config` 字段、上游变量、产出变量与特殊语义。证据：`backend/internal/pipeline/executors/`（各执行器源码）。操作层面见 [USER_GUIDE.md](USER_GUIDE.md)「可视化流水线编排」；架构语义见 [ARCHITECTURE.md](ARCHITECTURE.md) §6。

## 通用规则（所有节点）

- **变量插值**：config 字符串字段统一走 `ExpandVars`（`${NAME}`，`[A-Za-z_][A-Za-z0-9_]*`）展开；引用未定义变量**立即失败**并列出缺失名（[vars.go](../backend/internal/pipeline/executors/vars.go)）。
- **变量优先级**（低→高，后者覆盖）：图级 `pipelines.variables` < 触发参数（TAG/BRANCH 等）< 直接上游 `outputs`；并行上游产出同名键值不同时，下游派发前显式失败（[PIPELINE_DAG_DESIGN.md](PIPELINE_DAG_DESIGN.md) §8）。
- **超时**：节点 `timeout_seconds` 未配置时引擎默认 30 分钟；失败不自动重试（重试需用户触发，重试会重开审批）。
- **恢复/重试**：重启重放沿用已建外部资源（凭 `external_ref` 幂等）；失败重试清 `external_ref` 开新轮次。

## 1. shell

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `script` | string | ✅ | — | 任意 `/bin/sh` 脚本；经 Secret 注入不进命令行审计面 |
| `image` | string | ❌ | `ALPINE_IMAGE` | 执行镜像；留空使用平台配置（`unideploy.yaml` 默认 `unideploy/alpine-ssh:v1`，代码回退 `alpine:3.20`） |

- 输入：任意 `${VAR}`。产出：脚本内 `echo` 不产出变量——需要传值时改用上游执行器的 outputs（shell 节点无 ReportOutput）。
- 执行体：K8s Job（30min 硬超时、TTL 自清理、资源限额）；取消即删 Job。

## 2. git_clone

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `git_ref` | string | ❌ | 触发参数 `TAG` 优先，回退 `BRANCH` | 仅允许字母、数字与 `. _ / -`（[git_clone.go:158-177](../backend/internal/pipeline/executors/git_clone.go#L158)） |
| `depth` | int | ❌ | 1 | 浅克隆深度，1–1000 |
| `submodules` | bool | ❌ | false | 是否拉子模块 |

- 仓库地址 `GIT_URL`（含 token）由流水线 Git 配置注入 Secret，不进 config（[git_clone.go:266-276](../backend/internal/pipeline/executors/git_clone.go#L266)）。
- **产出**：`WORKSPACE_REF`（`runs/<runID>/ws.tar.gz` 对象键，下游 buildkit `source=upstream` 消费）、`GIT_COMMIT`（日志提示）、`GIT_REF`。

## 3. buildkit

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `source` | string | ❌ | `git` | `git`＝原生克隆流水线仓；`upstream`＝消费上游 `WORKSPACE_REF` 压缩包（[buildkit.go:64-84](../backend/internal/pipeline/executors/buildkit.go#L64)）。画布节点库新建的节点默认 `upstream`；存量节点空值仍按 `git` 执行，编辑时请注意下拉回退值 |
| `image_tag` | string | ❌ | 触发参数/应用配置推导 | 显式注入 `TAG` 参数决定产物 tag（[buildkit.go:180](../backend/internal/pipeline/executors/buildkit.go#L180)） |
| `base_image` | string | ❌ | Dockerfile 自带 `FROM` | 编译镜像（编译底座，系统设置 → 基础镜像库中选）；注入 build-arg `BUILD_BASE_IMAGE`，要求 Dockerfile 编译阶段首行为 `FROM ${BUILD_BASE_IMAGE}`；节点值覆盖流水线级 `NativeConfig["base_image"]`（[buildkit.go:125-135](../backend/internal/pipeline/executors/buildkit.go#L125)） |
| `runtime_base_image` | string | ❌ | Dockerfile 自带 `FROM` | 运行镜像（运行底座，数据源同上）；注入 build-arg `RUNTIME_BASE_IMAGE`，要求 Dockerfile 运行阶段首行为 `FROM ${RUNTIME_BASE_IMAGE}`；节点值覆盖流水线级 `NativeConfig["runtime_base_image"]`。多阶段构建中与 `base_image` 分别控制编译/运行两个阶段，最终推送到 Harbor 的是运行阶段镜像 |
| `context_dir` | string | ❌ | 仓库根目录 | 构建上下文子目录（如 `services/api`），覆盖构建配置的上下文目录（[buildkit.go:125-135](../backend/internal/pipeline/executors/buildkit.go#L125)） |
| `build_credential_ids` | string[] | ❌ | 沿用流水线级凭证 | 私有依赖构建凭证 ID 列表（如私有 Maven/npm/Git 凭证），节点显式配置时按配置注入（[buildkit.go:138-140](../backend/internal/pipeline/executors/buildkit.go#L138)） |
| `resource_profile` | string | ❌ | `BUILD_RESOURCE_PROFILE`（默认 `medium`） | 构建容器资源规格档位：`small`（500m/1Gi → 1C/2Gi）、`medium`（1C/2Gi → 2C/4Gi）、`large`（2C/4Gi → 2C/8Gi）（[job.go:103-138](../backend/internal/native/job.go#L103)） |
| `disable_cache` | bool | ❌ | `false`（跟随 `BUILD_CACHE_ENABLED`） | 设为 `true` 时单次禁用 BuildKit 自适应远端镜像层缓存（自建 Harbor 默认 `type=registry` `:buildcache`，华为云 SWR 自动切换 `type=inline`），用于强制全量冷构建（[job.go:173-175](../backend/internal/native/job.go#L173)） |

- **构建模板版本快照（0074）**：当对应环境的构建配置选用平台构建模板时，构建按应用/环境配置钉住的「模板 ID + 版本号」读取 `build_template_versions` 历史快照，确保平台侧更新模板不会静默改变既有流水线的构建行为。
- 镜像仓库推送凭证与代码克隆凭证（系统设置 → 构建凭证 → Git Token）由平台按应用/环境构建配置注入，不写入节点 config 明文。
- **输入**：`upstream` 模式必须收到 `WORKSPACE_REF`，缺失/非法立即失败。
- **产出**：`IMAGE_REF`（实际推送镜像，与 Job 同参推导）。

## 4. argocd_deploy

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `app_name` | string | ✅ | — | 目标应用名（[argocd.go:76](../backend/internal/pipeline/executors/argocd.go#L76)） |
| `env_name` | string | ✅ | — | 目标环境名（[argocd.go:80](../backend/internal/pipeline/executors/argocd.go#L80)） |
| `wait_timeout_hours` | string | ❌ | `24` | 非负整数小时；`0` 仅免审批环境可用（受理即结束节点，仍在审批则节点失败） |
| `force` | string | ❌ | `false` | `true`/`false`；`true` 表示编排者已确认接管迁移首部署的工作负载差异（等价人工部署 40901 确认后重提交），其他取值节点报配置错误 |

- **v2.0 原生 Kustomize GitOps 语义**：`argocd_deploy` 触发的部署统一走 v2.0 原生 Kustomize GitOps 链路——先对目标镜像仓库执行轻量 `HEAD Manifest` 存在性预检，在 `envs/<env>/<app>/kustomization.yaml` 的容器级 Strategic Merge Patch 精准更新 `target_container` 镜像并经 `krusty` 纯内存试渲染校验后原子提交 GitLab，最后等待 ArgoCD 同步至目标 live 镜像收敛（成功后自动开启 5 分钟异步稳定观察窗）。
- **运行时跨应用与跨环境防篡改护栏**（[argocd.go:114-130](../backend/internal/pipeline/executors/argocd.go#L114)）：执行器不仅依赖前端画布锁定，更在运行时强制校验：
  - `app.ID` 必须等于当前流水线所属的 `tc.ApplicationID`，防止编排权限持有者通过篡改 `app_name` 跨应用发布；
  - 当流水线绑定了目标环境（多环境隔离 0077，运行上下文携带 `tc.EnvironmentID`）时，`env.ID` 必须严格等于 `tc.EnvironmentID`，防止跨环境串发（例如 dev 流水线越权发 prod）。
- 部署记录幂等：凭幂等键 `dag:<node_run_id>:<attempt>` 查回原记录；恢复重放复用 `ResumeRef`，**不产生第二条发布**。
- 画布上下文锁定：从应用详情环境页签进入编排画布（URL 带 `app_name`/`env_id`）时，`app_name`/`env_name` 强制为当前应用与进入环境且不可编辑（从 uat 进入只能发 uat）。
- 仓库一致性守卫：上游 `IMAGE_REF` 的仓库段与应用在目标环境的镜像配置不一致时**拒绝受理**，防止部署错仓库产物；请先在对应环境的构建/部署配置对齐目标镜像仓库再重跑。
- **产出**：`DEPLOYMENT_ID`（部署记录 ID，下游/审计引用）。

## 5. ssh_deploy

> **特性开关（默认开启）**：`ssh_deploy` 受后端环境变量 `SSH_DEPLOY_ENABLED`（`unideploy.yaml` / `config.go` 默认 `true`）控制。当管理员显式设为 `false` 时，界面节点库隐藏该节点且后端保存编排时**拒绝新建 `ssh_deploy` 节点（返回 `403`）**，历史已存在的 `ssh_deploy` 节点仍保留只读回看。

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `host` | string | ✅ | — | 域名/IPv4 |
| `port` | int | ❌ | 22 | 1–65535 |
| `username` | string | ✅ | — | |
| `auth_type` | string | ✅ | — | `password` / `private_key`（二选一必填对应凭证） |
| `password` / `private_key` | string | 条件 | — | 凭证 AES-GCM 加密落库、接口脱敏不回显，执行时经 Secret 挂载不落日志 |
| `image` | string | ✅ | — | 执行镜像（默认任务底座取 `ALPINE_IMAGE`，预装 ssh 工具） |
| `container_name` | string | ✅ | — | 远端 docker 容器名（滚动替换语义） |

- host key：默认 TOFU；`known_hosts` 预登记后自动切换严格校验（`StrictHostKeyChecking=yes`）。
- 取消中断远端 docker 替换属预期语义，目标机状态以节点重跑为准。

## 6. notify

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `webhook_url` | string | ✅ | — | 钉钉/飞书/企微机器人或自定义回调地址；**保存后与 SSH 凭证同口径加密落库并脱敏返回**，编辑其他字段时留空/保持脱敏占位会沿用原值 |
| `message` | string | ✅ | — | 支持 `${VAR}` 插值；超 4000 字符截断（[notify.go:13](../backend/internal/pipeline/executors/notify.go#L13)） |
| `format` | string | ❌ | `wecom` | `wecom` / `dingtalk` / `feishu` |

- **SSRF 与内网白名单放行**：出站目标统一走 `netguard` 校验（默认拒绝内网/回环/云元数据/CGNAT）；确需向内网机器人或回调网关发送通知时，由管理员在后端环境变量配置 `OUTBOUND_WEBHOOK_ALLOWLIST`（逗号分隔 CIDR/IP/精确主机名）按最小范围放行。

## 7. approval

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `approvers` | string | ✅ | — | 审批人列表（逗号分隔），支持具体用户名（画布提供下拉搜索联想）或角色（`role:<角色名>`） |
| `timeout_hours` | int | ❌ | 48 | 正整数小时；过期自动置 expired，节点 failed（[approval.go:16-17](../backend/internal/pipeline/executors/approval.go#L16)） |

- **S4 统一审批中心与多角色并集匹配**：DAG 审批节点建单后自动接入顶部「待审批」中心、侧栏未处理角标与 SSE 实时推送；审批资格按用户的**主角色与全部关联角色并集**匹配（任意命中即有权审批与回看）。
- 建单后阻塞轮询（5s 节奏）；批准→success、拒绝/超时→failed。
- **产出**：`APPROVED_BY`、`APPROVAL_COMMENT`（下游 `${VAR}` 可引用）。
- 重启重放：按终态快返或续等，不重复建单；失败重试**清空上一轮决策**重新开放审批并重发通知（[approval.go:105-116](../backend/internal/pipeline/executors/approval.go#L105)）。
- 终态运行上的审批单不可再批（409）；悬挂单由 leader 清理器批量过期。
