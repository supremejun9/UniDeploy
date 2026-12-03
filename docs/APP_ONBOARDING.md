# 应用接入 Onboarding 指南

> 面向**应用负责人**与平台管理员：把一个应用接入 UniDeploy 前，各方要准备什么、按什么顺序做、做完怎么验收。操作细节（页面按钮级）见 [USER_GUIDE.md](USER_GUIDE.md)；部署平台本身见 [DEPLOYMENT.md](DEPLOYMENT.md)。

## 1. 角色与职责划分

| 角色 | 负责什么 |
|---|---|
| 平台管理员 | 环境/集群登记、GitLab 仓库配置（模板仓 template / 代码克隆凭证 clone）、通知渠道、角色与审批链、生产环境标记（`is_production`） |
| 应用负责人 | 应用登记、GitOps 初始化、流水线与构建凭证绑定、首次构建/部署验证、成员维护 |
| 审批人 | 审批链中配置的用户/角色；环境开启审批后处理待审批单 |

> 权限边界：应用维度走 RBAC（24 权限点）+ 应用成员归属双层，非成员全链路 404。

## 2. 接入前准备清单（应用负责人自查）

| # | 事项 | 说明 |
|---|---|---|
| 1 | **代码仓** | Git 地址与只读凭证（Token）；平台从该仓构建（原生构建）或仅登记信息 |
| 2 | **镜像仓** | 仓库类型（Harbor / DockerHub / SWR）与地址；构建配置按环境存储（0066：镜像仓库 / Dockerfile 每个环境一份）；拉推凭证在「系统设置 → 镜像凭证」由管理员登记 |
| 3 | **构建方式** | 三选一：Jenkins Job（已有 Jenkins）· 原生单节点构建（Dockerfile 路径 + 基础镜像）· DAG 可视化编排（多阶段） |
| 4 | **构建凭证** | 平台级「构建凭证」对象由管理员创建；应用负责人在**应用流水线配置**里绑定（改绑需 `pipelines:configure` 权限）。注意：凭证仍为平台级共享对象（环境级凭证隔离未达成，见 UAT_LAUNCH_PLAN §2.3），**不要绑定生产密钥**；镜像仓库 / Dockerfile 构建配置已按环境隔离（0066） |
| 5 | **目标环境** | 应用要部署到哪些环境；生产环境必须已被管理员显式标记 `is_production`（与名称无关） |
| 6 | **审批需求** | 环境是否开审批；多级链的每步审批人（用户/角色）与模式（any/all）找管理员配 |
| 7 | **部署模板** | 确认 `templates-seed/` 四套种子（java-springboot / go-generic / node-generic / generic）哪套适配；特殊需求找运维定制模板 |

## 3. 接入步骤（建议顺序）

1. **管理员**：登记目标环境（kubeconfig / ArgoCD Token，AES-256-GCM 加密落库）→ 测试连通 → 按需配置审批链与 `is_production`。
2. **应用负责人**：应用管理 → 新建应用（名称、镜像仓类型）→ 添加自己为成员。
3. **应用负责人**：应用详情 → 部署模板 → 编辑 values → 同步 GitLab（GitOps 初始化；已初始化应用才可编辑模板，见 [application-template-values.md](application-template-values.md)）。
4. **应用负责人**：应用详情环境选项卡 → 构建配置（镜像仓 / Dockerfile，按环境维护）→ 流水线选择构建引擎（jenkins / native / dag）→ 绑定构建凭证 → DAG 引擎进画布编排（节点 config 字段见 [DAG_NODE_REFERENCE.md](DAG_NODE_REFERENCE.md)）。
5. **构建验证**：「立即构建」→ 构建记录看日志与产物 `IMAGE_REF`；DAG 运行点「查看 DAG」逐节点核对。
6. **首次部署**：部署控制台选环境 + 镜像 Tag → 部署 → 跟踪到 success（状态刷新：SSE 秒级 + 轮询兜底）。
7. **审批验证**（开了审批的环境）：确认审批通知送达、审批通过后自动执行、拒绝/过期行为符合预期。
8. **回滚验证**：发布记录里对 success 记录执行「回滚到此版本」（需填原因），确认回滚收敛。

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
| 构建报「凭证无效或没有访问权限」 | GitLab Token 是只读 scope（测试连接绿灯只代表可读）；换写权限 Token 或由管理员同步模板 |
| 应用列表显示「未同步」 | 部署配置快照尚未回填；后台 5 分钟内补齐或触发一次保存 |
| 模板编辑不可用 | 应用尚未 GitOps 初始化或处于已回滚接管状态 |
| 部署一直 running 不收敛 | 目标镜像判定要求 live 镜像真切换；查 ArgoCD 是否 Degraded / 镜像拉取失败 |
| DAG 节点 failed「未获取到 WORKSPACE_REF」 | 上游 git_clone 未成功或未连线；检查依赖顺序 |
