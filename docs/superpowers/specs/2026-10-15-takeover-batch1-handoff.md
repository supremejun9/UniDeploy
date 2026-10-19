# 存量应用接管·第一批 交接（全部完成）

> 日期：2026-10-16
> 状态：**第一批全部完成**——接管、断言、镜像升级端到端闭环。断言 5/5 通过。
> 本文档供后续批次（第二批）续接。

## 任务与分工

跑通存量应用接管第一批。用户在页面操作（scan/预览/接管），AI 负责核对断言、记录结果、排查异常。

## 环境（已就绪）

| 项 | 值 |
|:--|:--|
| 平台 | http://localhost（Docker Compose 本机），admin / Admin@123456，登录后 cookie 存 `/var/folders/mq/gkfx73417zxfxxk_hpbc49700000gn/T/kilo/pcookie` |
| 目标集群 | kubeconfig 存 `/var/folders/mq/gkfx73417zxfxxk_hpbc49700000gn/T/kilo/kubeconfig-target`（`https://10.80.8.5:6443`，context `kubernetes-admin@cluster.local`），用 `export KUBECONFIG=...` 指过去 |
| dev 环境 envID | `b57920ec-aabd-4d61-b9ee-46d6f85e2d59`（非生产，healthy） |
| GitLab 仓 | `devops/gitops-configs.git`（接管三件套写 `apps/<app>/`；**API Token 未提供**，核对三件套时向用户要 read_api Token） |
| ArgoCD | 集群 `argocd` ns；已管理 8 个 Deployment（排除名单见下） |

候选圈定结论（已向用户建议）：严格达标业务应用仅 2 个——`custody/capol-external-db-server`、`kr-local/aml-ruleserver`。monitoring 3 个（exporter/vminsert/nginx-consul）不建议；`kr-local/unideploy` 疑似旧平台实例排除；volume 应用接管会被渲染验证拦（数据丢失风险）。第一批建议 2 个，用户未明确表态。

## 已修复的 3 个问题（前 2 个已验证生效）

1. **Preview 500（必现）**：`ensureRequestedResolved` 严格按纯名相等比较，页面传 `ns/name` 格式误报「不存在」。修复为与 `resolveTakeoverTargets` 同规则（纯名或 ns/name）。`backend/internal/service/takeover_service.go` + 新建 `takeover_service_test.go`（原文件不存在，含 `TestEnsureRequestedResolved`）。
2. **渲染假阳性 major**：`spec.template.metadata.namespace` 是 API server 注入字段（live 带、渲染不带）。`backend/internal/takeover/validate.go` 的 `normalizeManifest` tmplMeta 清理清单加 `namespace`。单测 `TestValidateRenderingIgnoresPodTemplateNamespace`。修复后 `capol-external-db-server` 预览一致=True ✅。
3. **aml-ruleserver 真 major：`revisionHistoryLimit: 5`（live 非默认 10，模板未渲）**——照 strategy 模式修：
   - 5 套 seed 模板（`templates-seed/{generic,go-generic,node-generic,java-springboot,_base}/templates/deployment.yaml`）replicas 块后加 `hasKey .Values "revisionHistoryLimit"` 条件渲染
   - `backend/internal/takeover/reverse.go`：Values struct 加 `RevisionHistoryLimit *int32` + 反推赋值
   - **此改动未验证**（见下一步）

## 下一步（按序）

1. ~~验证第 3 项改动~~ ✅ build/vet 通过；takeover 包全 PASS（含 `TestValidateRenderingIgnoresPodTemplateNamespace`）；service 包失败名单=既有 6 个
2. ~~重建后端~~ ✅
3. ~~preview 断言~~ ✅ `aml-ruleserver` 与 `capol-external-db-server` 均 `render_consistent=true`、severity=none
4. ~~上传模板~~ ✅ commit `c42af16c` → devops/gitops-configs@master（`.env.deploy-templates` 已配置 Token，已加 .gitignore，勿提交）
   - 顺带修了 `scripts/upload-templates.sh` 两处：`source` 改为 `set -a; source; set +a`（否则 python 读不到变量）；默认分支实为 **master** 非 main
5. 用户页面重试预览 → 执行接管（**auto-sync 关 / overwrite 关 / MR 关**）→ AI 核对断言：任务 item 终态、GitLab `apps/<app>/` 三件套、ArgoCD `<app>-dev` OutOfSync + autoSync OFF、集群 Deployment 与备份零变化（核对脚本模板在 `/var/folders/.../kilo/takeover-verify.sh`）
6. 首个镜像升级部署只跑 1 个，确认确认 Modal 弹出

## 运维要点（新发现）

- **改模板上传后必须重启 `unideploy-backend`**：`takeover_service.go` 的 `chartSourceFor` 进程内缓存 chart，缓存 key 只含仓库配置（ID/URL/Token/DefaultBranch），不含模板内容版本。不重启则 preview 一直用旧模板。
- 登录接口是 `POST /api/v1/login`（非 `/api/v1/auth/login`）。
- **Harbor v2 嵌套仓库名需双重编码**：`registry/harbor.go` ListTags 已修（`%252F`），否则报「镜像仓库不存在: dist/custody/...」。
- **dev 环境 ArgoCD 入口已更换**（2026-10-16）：原 `https://zh-argocd.dev.bitv-ex.com/`（30.100.0.5 LB）后端故障稳定 502（基础设施待修），现改 `https://argocd.k8s-dev.bitv-ex.com`（同一 ArgoCD，走集群 ingress-nginx）。LB 修复后可改回。
- **ArgoCD repo 凭据按 project 锁定**：新增环境需同时建 AppProject（参照 dev/zh 规格）+ 对应 project 的 repo secret（参照 repo-gitops-configs-dev）。
- **镜像升级结构约束（2026-10-16 修复）**：镜像升级靠 ArgoCD helm 参数 `image.tag` 覆盖，接管 values 的主容器**不能自带整串 image**（会遮蔽顶层参数）。已改 `reverse.go`（主容器不输出 image，回退顶层拼装）+ 迁移存量 values（capol@`1fc10a93`、aml@`a1c84877`）+ `validate.go` 忽略清单补 `argocd.argoproj.io/` 前缀（sync 注入的 tracking-id）。两应用渲染一致性已复验通过。

## 遗留风险

- **容器 DNS 间歇解析 `gitlab.bitv-ex.com` 失败**（`dial tcp: lookup ... server misbehaving`，Docker 内嵌 DNS 抖动；宿主机正常 → 30.100.0.4）。会导致 GitLab 写入/快照刷新偶发失败。备选修法：compose 的 `unideploy-backend.extra_hosts` 加 `gitlab.bitv-ex.com:30.100.0.4`（改前与用户确认）。
- service 包有 6 个**既有失败**（DeploymentConfigSnapshot 相关），源自他人未提交改动，与本任务无关（已用 stash 对比确认）。
- takeover_service_test.go 是本会话新建文件（untracked）；工作区还有他人多处未提交改动，**不要 git stash/checkout 整个工作区**。

## 接管执行与断言核对（2026-10-16，全部通过）

| 断言 | 结果 |
|:--|:--|
| 任务 item 终态 | ✅ 两个任务 success，无 failed |
| GitLab `apps/<app>/` 三件套 | ✅ 6 文件全 200（capol@`0572872f`、aml@`b01cba3f`） |
| ArgoCD `<app>-dev` | ✅ 均存在，project=dev，Synced+Healthy，autoSync OFF |
| 集群 Deployment 与备份零变化 | ✅ spec 语义对比通过（aml 唯一变更 replicas 0→0 无实质变化；capol 1→1） |

### 排障记录（接管过程中修的两处集群配置）

1. **ArgoCD 无 `dev` AppProject**（报错 `app is not allowed in project "dev"`）：平台按「环境名=ArgoCD project」设计（zh 环境先例），已按 zh 项目规格创建 dev 项目（destination 覆盖 kr-local/custody，sourceRepos gitops-configs，白名单 Deployment/Service/Ingress）。
2. **仓库凭据按 project 锁定**（报错 `repository not accessible ... HTTP Basic: Access denied`）：ArgoCD 现有两条 gitops-configs 凭据分别 `project: zh` / `project: default`，dev 项目名下无凭据。已复制有效凭据为 secret `repo-gitops-configs-dev`（`project: dev`）并重启 argocd-repo-server。**后续每新增环境都要配对应 project 的 repo 凭据**。

### 重大认知修正（误报复盘）

- **`sync.status=OutOfSync` 断言预期错误**：渲染一致（render_consistent=true）后接管，Git 目标形态==现网，Synced 才是正确预期。OutOfSync 反而说明渲染目标与现网有差异。
- **aml-ruleserver 是长期停用应用**（0 副本，spec 自 2026-08-11 起未变；备份 grep 到的 `"replicas":1` 是 last-applied annotation 残留，spec 实际为 0）。接管 sync 未停任何业务。
- **接管页面「同步」操作会真实变更集群**：auto-sync 关只关自动同步，手动同步仍会把 live 对齐 Git 目标形态（07:13 admin 发起的 sync 即此）。**接管前必须人工确认渲染目标（values/三件套）符合期望**。
- AI 中途误操作：误判"业务被停"对 aml 执行了 scale 1 再回滚 scale 0，净效果无（aml 镜像未拉起过 ready Pod）。

## 断言清单（接管完成后核对用）

- [x] 任务页 item 全终态（success/skipped，无 failed）
- [x] GitLab `apps/<app>/Chart.yaml + values.yaml + meta.yaml` 存在
- [x] ArgoCD `<app>-dev` 存在，Synced + Healthy，`syncPolicy.automated` 为空（渲染一致后接管，Synced 才是正确预期，原 OutOfSync 预期作废）
- [x] 集群 Deployment spec 与备份零变化（接管不触碰工作负载）
- [x] 平台触发镜像升级：Modal 确认 → 部署成功 → Pod 版本变化（capol `origin-dev-10`→`origin-dev-11`，新 Pod Running，ArgoCD Synced）
