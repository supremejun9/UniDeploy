# UniDeploy 架构文档

> 面向研发与 SRE，描述平台核心架构。当前覆盖：存量应用接管（Phase 5.8）、环境与 ArgoCD 集成、部署链路。整体模块划分见根目录 [README.md](../README.md)「目录结构」。

## 存量应用接管（Phase 5.8）

### 架构图

```
        UniDeploy 后端（backend/internal）                      外部系统
┌──────────────────────────────────────────────────┐
│  handler/takeover_handler.go（7 个 API）          │
│  handler/gitlabrepo_handler.go（5 个 API）        │
│        │                                         │
│  service/takeover_service.go（TakeoverService）   │
│    Scan / Preview / Execute / Retry / Rollback    │
│        │                                         │
│  ┌─────┴──────────────────────────────────────┐  │
│  │ takeover/ 核心包（纯函数 + 接口注入）          │  │
│  │  Scanner      scan.go     列举/过滤/模板匹配 ──┼──┼──▶ K8s API（client-go，只读）
│  │  Reverse      reverse.go  Deployment→values   │  │
│  │  ChartSource  chartsource.go 拉取模板 ────────┼──┼──▶ GitLab（raw API，只读）
│  │  Validate     validate.go  helm template+diff  │  │
│  │  Writer       writer.go    三件套原子提交 ──────┼──┼──▶ GitLab（commits API，写 apps/）
│  │  ArgoSync     argosync.go  Application 生命周期 ┼──┼──▶ ArgoCD API
│  └──────────────────────────────────────────────┘  │
│  model/：TakeoverTask / TakeoverItem / GitLabRepo  │
└──────────────────────┬───────────────────────────┘
                       ▼
                 PostgreSQL
        （takeover_tasks / takeover_items / gitlab_repos）
```

### 单应用接管流水线

`Execute` 创建任务后，`executeItem` 对每个应用顺序执行 5 步；任一步失败按表中语义落终态，不影响同任务其它应用：

```
① 重新扫描定位 ──▶ ② 反推三件套 ──▶ ③ 渲染验证 ──▶ ④ GitLab 原子写入 ──▶ ⑤ ArgoCD 创建 Application
     │                  │                │                 │                      │
     ▼                  ▼                ▼                 ▼                      ▼
 Deployment 消失      GenerateFiles    helm template +    一次 commits API      首次 Sync 验证，
 /已纳管/被管理      （values/Chart/  结构化 diff，       提交 apps/<app>/，    通过后按选项开启
 → skipped           meta.yaml）      major → skipped    冲突需显式 overwrite   auto-sync
```

- **② 反推**：`ReverseDeployment` 提取镜像（registry/repo/tag 三段）、副本数、端口、env、资源限额、探针、pullPolicy；用户 labels/annotations（非 `app.kubernetes.io/*` 等系统键）原样保留，模板可表达的默认值字段不落 values。
- **③ 渲染验证**：从模板仓拉取 `templates/<模板名>/`，本地 `helm template` 渲染后与现网 Deployment 做归一化 JSON diff（忽略 defaults/空值/服务端字段）。分级：`none` 一致 / `minor` 仅 labels、annotations / `major` 存在模板无法表达的字段。
- **④ 原子写入**：三件套（`Chart.yaml`、`values.yaml`、`meta.yaml`）走 GitLab commits API **单次提交**；目标文件已存在且内容不同时返回 `ErrFileConflict`，需请求显式携带 `overwrite` 才覆盖。
- **⑤ ArgoCD**：Application 名 `<app>-<env>`（复用 `deployment_service.ArgoCDApplicationName`，与常规部署共用命名规则），multi-source：`sources[0].path=templates/<模板名>` + `helm.valueFiles=[$values/apps/<app>/values.yaml]`（`sources[1]` 为同仓库 `ref: values` 引用）。创建时 auto-sync **始终关闭**，手动触发首次 Sync 并确认 Synced/Healthy 后才按选项开启 `automated`（`prune=false, selfHeal=false`），杜绝接管瞬间产生意外 patch。Application 打 `managed-by=unideploy`、`takeover=true`、`source-deployment=<app>` 标签。

### 数据流图

```
                    ┌────────────┐
   ① 扫描           │ K8s 集群    │◀── client-go List Deployments（只读）
      ─────────────▶│ (目标环境) │
                    └────────────┘
                          │ Deployment 对象
                          ▼
┌─────────────────────────────────────────┐
│ ② values.yaml + Chart.yaml + meta.yaml  │◀── ③ templates/<模板>/（GitLab raw）
│    （内存中，不落库不写盘）                │        ▲
└──────────────────┬──────────────────────┘        │ helm template 本地渲染
                   │ 预览：diff 报告返回前端（零写入）│
                   │ 执行：验证通过才继续             │
                   ▼                                │
┌─────────────────────────────────────────┐        │
│ ④ GitLab 模板仓                          │────────┘
│    apps/<app>/{Chart,values,meta}.yaml   │◀── commits API 单 commit（写）
└──────────────────┬──────────────────────┘
                   │ Git 拉取（ArgoCD repo-server）
                   ▼
┌─────────────────────────────────────────┐
│ ⑤ ArgoCD Application <app>-<env>        │──▶ 创建(auto-sync 关) → 首次 Sync 验证
│    path=templates/<模板> + $values 引用  │    → Synced/Healthy 后开启 auto-sync
└─────────────────────────────────────────┘    ⇒ 渲染结果 == 现网，无资源变更

任务/条目状态（pending/running/success/failed/skipped/rolled_back）
与 commit SHA、diff 报告持久化于 PostgreSQL，供任务页 3s 轮询与审计。
```

### 与现有部署流程的关系

| 维度 | 常规部署（部署控制台） | 存量接管 |
| --- | --- | --- |
| 入口 | 平台选择应用 + 镜像 Tag | 集群现存 Deployment |
| Application 模板 | `internal/argocd/templates/application.yaml`（单 source，Helm 参数 `image.tag`） | `takeover/argosync.go` 渲染（multi-source，模板仓 + `$values`） |
| 命名规则 | `<app>-<env>`（共用 `ArgoCDApplicationName`） | 相同 |
| values 来源 | ArgoCD Application 内联 Helm 参数 | GitLab `apps/<app>/values.yaml` |
| 集群变更 | 由 ArgoCD Sync 应用新镜像 | 无（全程只读集群） |
| 共享设施 | 环境（kubeconfig/ArgoCD Token，AES 加密）、ArgoCD 客户端、权限模型、审计 | 相同 |

- 接管不改变常规部署链路；已接管应用与常规应用共用同一套环境配置与权限点（`deployments:create` 等）。
- 接管的 Application 与常规 Application 同名空间规则一致，避免双轨制产生两套命名。
- 权限：扫描 `environments:view`；预览/执行/重试/回滚 `deployments:create`；任务查看 `deployments:view`；GitLab 仓库配置 `settings:view/manage`。

### 关键设计约束

1. **预览零写入**：`Preview` 与 `Execute` 共用同一套反推/渲染代码路径，Preview 不触碰 GitLab 写 API 与 ArgoCD，预览失败不产生任何副作用。
2. **原子提交**：三件套必须来自同一次 commits API 提交（`writer.Write` 单请求多 action），杜绝"values 写了 Chart 没写"的半成品。
3. **失败即中止**：渲染 major / GitLab 冲突 / ArgoCD 创建失败均不产生集群变更；ArgoCD 创建失败时 Application 保留（便于排查），回滚可整体清理。
4. **回滚保留 Deployment**：`RollbackTakeoverApplication` 只删 Application + Git 三件套目录（一个删除提交），集群负载原样保留。
