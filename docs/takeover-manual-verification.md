# 存量应用接管 · 手动验证文档

> 适用对象：运维 / 交付工程师。按本文档可在真实环境完整走一遍
> 「扫描 → 预览 → 接管 → 任务跟踪 → 回滚」流程，并验证接管的三条核心保障：
>
> 1. 接管过程**不修改现有 Deployment**；
> 2. 接管失败**不留半成品**（三件套原子提交、ArgoCD Application 保留供排查）；
> 3. 回滚**只删 Application 与 Git 文件**，集群 Deployment 保留。

## 0. 前置条件

| 组件 | 要求 |
| --- | --- |
| UniDeploy 后端 | 已部署并迁移到 `0026_takeover.sql`（takeover_tasks / takeover_items 表已创建） |
| UniDeploy 前端 | 已部署（侧边栏出现「接管存量应用」） |
| Kubernetes | 目标集群 kubeconfig 可用，集群中存在存量 Deployment |
| GitLab | 一个空仓库（建议 `devops/deploy-templates`），持有 `api` 权限的 Project Access Token |
| ArgoCD | API 可达，持有 Token；目标集群已注册到 ArgoCD |
| 权限 | 操作人具备 `deployments:create`（扫描需 `environments:view`，查看任务需 `deployments:view`） |

## 1. 准备测试环境

1. 登录 UniDeploy，进入 **环境管理** → 新建环境：
   - 名称：如 `kr-local`（ArgoCD Application 将命名为 `<应用名>-<环境名>`）；
   - 粘贴 kubeconfig、填写 ArgoCD 地址与 Token、镜像仓库地址；
   - 点击 **测试连接**，K8s 与 ArgoCD 均应返回健康。
2. 准备 3 类存量 Deployment 用于验证（命名空间任意，如 `kr-local`）：

```bash
# 形态 A：标准 Java 应用（预期匹配 java-springboot 模板，渲染一致，可接管成功）
kubectl -n kr-local create deployment office-bpm \
  --image=harbor.example.com:8443/dist/office-bpm-jdk11:RC_260916_01
kubectl -n kr-local scale deployment office-bpm --replicas=2

# 形态 B：已被 ArgoCD 纳管（预期扫描标记「已纳管」，不可勾选）
kubectl -n kr-local create deployment already-managed-app \
  --image=harbor.example.com:8443/dist/already-managed:1.0
kubectl -n kr-local label deployment already-managed-app \
  app.kubernetes.io/instance=already-managed-app

# 形态 C：被其它资源管理（预期扫描标记「被管理」，不可勾选）
kubectl -n kr-local create deployment owned-app \
  --image=harbor.example.com:8443/dist/owned:1.0
kubectl -n kr-local patch deployment owned-app --type=json \
  -p='[{"op":"add","path":"/metadata/ownerReferences","value":[{"apiVersion":"apps/v1","kind":"StatefulSet","name":"fake-sts","uid":"0000"}]}]'

# 形态 D：selector 含不可变附加标签（Rancher 等工具常见形态，预期渲染一致、可接管成功；
# 反推产物 values 应含 selectorLabels: {version: secondary}，接管后首次 sync 不因
# spec.selector immutable 失败——需模板仓已同步 selectorLabels 支持且后端为新版）
kubectl -n kr-local create deployment selector-labels-app \
  --image=harbor.example.com:8443/dist/app:1.0
kubectl -n kr-local patch deployment selector-labels-app --type=json \
  -p='[{"op":"add","path":"/spec/selector/matchLabels/version","value":"secondary"},{"op":"add","path":"/spec/template/metadata/labels/version","value":"secondary"}]'
```

> 形态 A 的镜像名带 `jdk` 字样才会匹配 `java-springboot`；若镜像无特征将匹配
> `generic` 模板（置信度 0.5），同样可以接管，只是模板不同。
> 形态 D 是接管链路的关键回归项：selector 为 immutable 字段，缺附加标签时
> 预览即报重大差异（`spec.selector.matchLabels.version`），旧版还会带病接管后
> 在首次 ArgoCD sync 才失败。

## 2. 配置 GitLab 模板仓（界面）

进入 **系统设置 → GitLab 仓库** → 新建：

- 名称：`deploy-templates`
- 地址：`https://gitlab.example.com/devops/deploy-templates.git`
- Token：Project Access Token（需 `api` 权限）
- 默认分支：`main`
- 用途：**模板仓（template）** ← 关键，接管只读取 purpose=template 的仓库

保存后点击 **测试连接**，应返回成功。

## 3. 上传通用模板

在本仓库根目录执行（单次原子提交，写入 `templates/<模板名>/`）：

```bash
GITLAB_URL=https://gitlab.example.com \
GITLAB_PROJECT=devops/deploy-templates \
GITLAB_TOKEN=glpat-xxx \
GITLAB_BRANCH=main \
./scripts/upload-templates.sh
```

上传后 GitLab 仓库应有 `templates/java-springboot`、`templates/go-generic`、
`templates/node-generic`、`templates/generic` 四套 chart（各含 Chart.yaml、values.yaml、
templates/ 下 deployment/service/ingress/_helpers）。

## 4. 扫描 → 预览 → 接管

1. 侧边栏进入 **接管存量应用**；
2. 选择环境 `kr-local` → 点击 **扫描**（大集群可能需要数十秒）；
3. 核对扫描结果：
   - `office-bpm`：状态 **可接管**，匹配模板 `java-springboot`，置信度 90%；
   - `already-managed-app`：**已纳管**，复选框置灰；
   - `owned-app`：**被管理**，复选框置灰；
4. 勾选 `office-bpm` → 点击 **预览反推结果**；
5. 预览页核对：
   - `render_consistent=true` 时显示绿色 **渲染一致**；
   - 三件套 Tab（values.yaml / Chart.yaml / meta.yaml）内容完整，values 含现网镜像与副本数；
   - 若出现黄色 **有轻微差异**（仅 labels/annotations）或红色 **有重大差异**，展开差异区核对字段路径与两侧取值；
6. 回到接管页（或直接在预览页）点击 **批量接管 / 接管**，确认框中：
   - 确认创建 Application 后不会自动同步；
   - 模板文件冲突时如需覆盖，显式勾选 **模板文件已存在时允许覆盖**；
   - 点击 **开始接管**。

## 5. 观察任务进度

接管后自动跳转任务页：

- 进行中：进度条推进，应用状态为蓝色 **进行中** / 灰色 **等待中**（3 秒轮询自动刷新）；
- 成功：**已接管，未同步**，ArgoCD 列出现可点击的 Application 链接；核对差异后点击 **同步** 并确认，观察状态转为 **同步中**、**已同步**；
- 跳过：黄色 **已跳过** 并附原因（已纳管 / 被管理 / 渲染不一致（major））；
- 失败：红色 **失败** 并附错误原因；终态后轮询停止；
- 失败项可点 **重试失败应用**（重新执行完整流水线）；整批可点 **回滚**。

## 6. 结果验证

```bash
# 1) 集群 Deployment 未被修改（副本数/镜像/标签与接管前一致）
kubectl -n kr-local get deployment office-bpm -o jsonpath='{.spec.replicas}'
kubectl -n kr-local get deployment office-bpm -o jsonpath='{.spec.template.spec.containers[0].image}'

# 2) GitLab 上存在 apps/kr-local/office-bpm/ 三件套（Chart.yaml、values.yaml、meta.yaml，
#    同一次 commits API 提交产生，原子无半成品；目录按环境隔离 apps/<环境>/<应用>/）
#    GitLab UI: 仓库 → apps/kr-local/office-bpm → 查看三个文件与提交历史（应为同一个 commit）

# 3) ArgoCD Application 存在，但 auto-sync 关闭
argocd app get office-bpm-kr-local
# spec.source.path == templates/java-springboot
# spec.source.helm.valueFiles == ["../../apps/kr-local/office-bpm/values.yaml"]
# spec.syncPolicy.automated 不存在
# 在任务详情确认前，不应出现由本次接管触发的 Sync 操作

# 4) 核对 ArgoCD 差异，确认同步后检查任务状态“已接管，已同步”
```

## 7. 失败场景验证（可选）

| 场景 | 制造方法 | 预期表现 |
| --- | --- | --- |
| 渲染重大不一致 | 给 Deployment 容器加模板无法表达的字段（如 `kubectl patch ... --type=json -p='[{"op":"add","path":"/spec/template/spec/containers/0/stdin","value":true}]'`）后接管 | item **已跳过**，原因含「渲染不一致（major）」；GitLab 无该应用目录、ArgoCD 无 Application（不留半成品） |
| GitLab 文件冲突 | 手动在 GitLab 预置 `apps/<环境>/<应用>/values.yaml`（内容不同）后接管 | item **已跳过**，原因提示需 overwrite；无新提交 |
| ArgoCD 手动同步失败 | 接管后在测试环境制造同步失败，再点击任务详情的“同步”并确认 | item 保持 **已接管**，同步状态显示 **失败**、原因可见；恢复后可点“重试同步” |
| GitLab 认证失败 | 将模板仓 Token 改为无效后接管 | item **失败**，错误信息明确；无提交、未走到 ArgoCD |

## 8. 回滚验证

任务终态后点击 **回滚**（确认框会说明影响范围），验证：

```bash
# 1) ArgoCD Application 已删除
argocd app get office-bpm-kr-local   # 应报 NotFound

# 2) GitLab apps/kr-local/office-bpm/ 三件套已删除（一个删除提交）
# 3) 集群 Deployment 原样保留
kubectl -n kr-local get deployment office-bpm   # 仍在，规格未变
```

任务页中对应项显示灰色 **已回滚**；skipped 项不受影响。

## 9. 常见问题

| 现象 | 处理 |
| --- | --- |
| 扫描报「未配置应用模板仓」 | 先在系统设置配置 purpose=template 的 GitLab 仓库 |
| 预览报「模板 <名> 不存在 / 拉取失败」 | 检查模板仓 `templates/<模板名>/` 是否已上传、分支是否正确 |
| item 提示「需显式 overwrite」 | 确认模板仓中该应用三件套来源后，勾选覆盖重新接管 |
| ArgoCD Application 已存在错误 | 该应用已被 ArgoCD 管理：先人工确认归属，删除冲突 Application 或放弃接管 |
| 预览 diff 出现 `spec.selector.matchLabels.*` | 模板仓 chart 或后端未升级到 selectorLabels 支持版本（模板仓需含 `selectorLabels` 渲染，先同步模板仓再部署后端，缺一不可） |
| 预览 diff 出现 `spec.selector.matchLabels.app`（模板侧多渲染）或缺 pod 模板 `metadata.name`/注解/`minReadySeconds` 等 | 模板仓或后端未升级到 Rancher 形态支持版本（模板仓 ≥ `ccde779`、后端 ≥ `74853911`，含 `selectorOmitApp`/`podTemplateName`/`extraPodAnnotations`/滚动参数渲染；先同步模板仓再部署后端），升级后重新反推 |
| 预览一致但接管后 ArgoCD 持续显示 `checksum/*` 注解差异 | 正常：内容哈希注解随 ConfigMap 变化，新登记的 Application 已自动带 `ignoreDifferences` 免管（后端 ≥ `80349fc6`）；存量 Application 需手动 patch spec.ignoreDifferences |
| 接管后首次 sync 报 `Deployment.apps ... spec.selector: Invalid value / field is immutable` | 接管时 selector 附加标签未被渲染：同上一行升级模板仓+后端后，回滚该应用重新接管 |
| 手动同步后 Degraded | 在 ArgoCD 页面排查资源健康；“已同步”表示 Sync 操作成功且资源与 Git 一致，不等同于 Healthy |
