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
| `image` | string | ❌ | `ALPINE_IMAGE` | 执行镜像；留空使用平台配置（默认 `zh-harbor.dev.bitv-ex.com/unideploy/alpine:3.20`，原默认 `alpine:3.20`） |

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
| `source` | string | ❌ | `git` | `git`＝原生克隆流水线仓；`upstream`＝消费上游 `WORKSPACE_REF` 压缩包（[buildkit.go:65-79](../backend/internal/pipeline/executors/buildkit.go#L65)）。画布节点库新建的节点默认 `upstream`（b45cac2f）；存量节点空值仍按 `git` 执行，编辑时请注意下拉回退值 |
| `image_tag` | string | ❌ | 触发参数/应用配置推导 | 显式注入 `TAG` 参数决定产物 tag（[buildkit.go:109-114](../backend/internal/pipeline/executors/buildkit.go#L109)） |
| `base_image` | string | ❌ | Dockerfile 自带 `FROM` | 编译镜像（编译底座，系统设置 → 基础镜像库中选）；注入 build-arg `BUILD_BASE_IMAGE`，要求 Dockerfile 编译阶段首行为 `FROM ${BUILD_BASE_IMAGE}`；节点值覆盖流水线级 `NativeConfig["base_image"]`（[buildkit.go:84-106](../backend/internal/pipeline/executors/buildkit.go#L84)） |
| `runtime_base_image` | string | ❌ | Dockerfile 自带 `FROM` | 运行镜像（运行底座，数据源同上）；注入 build-arg `RUNTIME_BASE_IMAGE`，要求 Dockerfile 运行阶段首行为 `FROM ${RUNTIME_BASE_IMAGE}`；节点值覆盖流水线级 `NativeConfig["runtime_base_image"]`。多阶段构建中与 `base_image` 分别控制编译/运行两个阶段，最终推送到 Harbor 的是运行阶段镜像 |

- 凭证（Git/镜像仓）取自应用流水线配置（Build credentials），不进节点 config。
- **输入**：`upstream` 模式必须收到 `WORKSPACE_REF`，缺失/非法立即失败。
- **产出**：`IMAGE_REF`（实际推送镜像，与 Job 同参推导）。

## 4. argocd_deploy

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `app_name` | string | ✅ | — | 目标应用名（[argocd.go:76](../backend/internal/pipeline/executors/argocd.go#L76)） |
| `env_name` | string | ✅ | — | 目标环境名（[argocd.go:80](../backend/internal/pipeline/executors/argocd.go#L80)） |
| `wait_timeout_hours` | string | ❌ | `24` | 非负整数小时；`0` 仅免审批环境可用（受理即结束节点，仍在审批则节点失败） |
| `force` | string | ❌ | `false` | `true`/`false`；`true` 表示编排者已确认接管迁移首部署的工作负载差异（等价人工部署 40901 确认后重提交），其他取值节点报配置错误 |

- 部署记录幂等：凭幂等键 `dag:<node_run_id>:<attempt>` 查回原记录；恢复重放复用 `ResumeRef`，**不产生第二条发布**。
- 画布上下文锁定（b45cac2f）：从应用详情环境页签进入编排画布（URL 带 `app_name`/`env_id`）时，`app_name`/`env_name` 强制为当前应用与进入环境且不可编辑（从 uat 进入只能发 uat）；从运行记录等无环境上下文的入口进入时保持可编辑。
- 仓库一致性守卫：上游 `IMAGE_REF` 的仓库段与部署配置 values 主容器镜像仓库不一致时**拒绝受理**（只改 `image.tag` 会沿用旧仓库部署到非本次构建的镜像）；请先在部署配置对齐 `image.repository` 再重跑。
- **产出**：`DEPLOYMENT_ID`（部署记录 ID，下游/审计引用）。

## 5. ssh_deploy

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `host` | string | ✅ | — | 域名/IPv4 |
| `port` | int | ❌ | 22 | 1–65535 |
| `username` | string | ✅ | — | |
| `auth_type` | string | ✅ | — | `password` / `private_key`（二选一必填对应凭证） |
| `password` / `private_key` | string | 条件 | — | 凭证经 Secret 挂载，不落日志 |
| `image` | string | ✅ | — | 执行镜像 |
| `container_name` | string | ✅ | — | 远端 docker 容器名（滚动替换语义） |

- host key：默认 TOFU；`known_hosts` 预登记后自动切换严格校验（`StrictHostKeyChecking=yes`）。
- 取消中断远端 docker 替换属预期语义，目标机状态以节点重跑为准。

## 6. notify

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `webhook_url` | string | ✅ | — | 钉钉/飞书/企微机器人或自定义回调地址 |
| `message` | string | ✅ | — | 支持 `${VAR}` 插值；超 4000 字符截断（[notify.go:13](../backend/internal/pipeline/executors/notify.go#L13)） |
| `format` | string | ❌ | `wecom` | `wecom` / `dingtalk` / `feishu` |

## 7. approval

| config 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `approvers` | string | ✅ | — | 审批人列表（逗号分隔） |
| `timeout_hours` | int | ❌ | 48 | 正整数小时；过期自动置 expired，节点 failed（[approval.go:16-17](../backend/internal/pipeline/executors/approval.go#L16)） |

- 建单后阻塞轮询（5s 节奏）；批准→success、拒绝/超时→failed。
- **产出**：`APPROVED_BY`、`APPROVAL_COMMENT`（下游 `${VAR}` 可引用）。
- 重启重放：按终态快返或续等，不重复建单；失败重试**清空上一轮决策**重新开放审批并重发通知（[approval.go:105-116](../backend/internal/pipeline/executors/approval.go#L105)）。
- 终态运行上的审批单不可再批（409）；悬挂单由 leader 清理器批量过期。
