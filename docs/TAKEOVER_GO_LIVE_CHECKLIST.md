# 存量应用接管 · 上线检查清单（Go-Live Checklist）

> 每项含验证方式，由值班运维逐项勾选并署名。全部通过后方可对生产环境执行接管。

## 1. 基础配置

- [ ] **GitOps 模板仓库已配置（通过界面）**
  验证：系统设置 → **GitOps 模板仓库** → 已配置模板仓库并点「测试连接」返回成功（项目可达 + 分支存在 + Token 写权限）。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **通用模板已同步至最新版本**
  验证：GitLab 模板仓库可见 `templates/java-springboot`、`templates/go-generic`、`templates/node-generic`、`templates/generic` 四套 chart（各含 Chart.yaml / values.yaml / templates/）；抽查 `deployment.yaml` 与 `service.yaml` 必须包含最新版接管渲染支持：
  - `selectorLabels`（`{{- with .Values.selectorLabels }}`）与 `selectorOmitApp`（Rancher workload selector 形态，且 `service.yaml` selector 同步适配）；
  - `podTemplateName`、`extraPodAnnotations`、`minReadySeconds`、`progressDeadlineSeconds`；
  - `imagePullSecrets` 消费块与 `_helpers.tpl`。
  旧 chart 接管带 selector 附加标签或 Rancher 形态的应用会在首次 sync 因 selector immutable 失败。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **平台权限与目标集群最小 RBAC 已配置**
  验证：
  - 平台侧：以 ops 账号实测在 **接管工作台**（`/takeover`）执行扫描（`environments:view`）与接管（`deployments:create`）可用；以 developer 账号实测 execute 被拒（403）；生产环境接管受显式生产发布权限保护；
  - 集群侧：目标集群 kubeconfig 已按 `deploy/k8s/target-cluster-rbac.yaml` 授予最小权限，**特别核验 `autoscaling` API 组 `horizontalpodautoscalers` 的 `list` 权限**（`kubectl auth can-i list horizontalpodautoscalers.autoscaling -A` 返回 `yes`），否则执行阶段触发 HPA fail-closed 拦截。
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 2. 测试环境验证

- [ ] **深度护栏验证 + 手动接管与手工退场闭环已完整走一遍**
  验证：在测试环境按 [TAKEOVER_OPERATIONS.md](TAKEOVER_OPERATIONS.md) 与 [takeover-manual-verification.md](takeover-manual-verification.md) 完成：
  - 深度护栏验证：含 HPA 或明文敏感 env（含 URI/JVM 参数）的样本在扫描阶段标示并在执行阶段被明确阻断；无 `autoscaling` list 权限时验证 HPA fail-closed 拦截生效；
  - 常规接管闭环：「扫描 → 预览 → 执行 → 任务跟踪 → 核对 ArgoCD 差异 → 手动同步」，确认集群 Deployment 规格一致、GitLab 三件套单次原子提交；
  - 退场与核验：确认批量外部回滚接口返回 `409`（已暂停），对测试样本执行单应用手工退场（`argocd app delete <app> --cascade=false` + 清理 Git 目录），验证集群 Deployment 零中断；若存在历史清理明细，确认原任务只读核验流程可用。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **数据库迁移已执行至最新（含 `0078` / `0079`）**
  验证：生产库存在 `takeover_tasks` / `takeover_items` / `gitlab_repos` / `application_gitops_bindings` 表；`SELECT max(version) FROM schema_migrations;` 达到 `0079`（共 78 个文件，0050 为历史永久缺号），确认 `0078`（`takeover_items` 归属列转原生 UUID）与 `0079`（GitOps 绑定回填校验）均已落账。
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 3. 生产准备

- [ ] **存量应用清单已梳理（分批接管计划）**
  验证：`kubectl get deploy -A` 输出已标注每应用归属（可接管 / 已被 ArgoCD 管理 / 被其它 controller 管理 / 含 HPA 或明文敏感 env 需前置整改）与批次；每批 ≤ 10 个，首批选非核心应用。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **手工退场与应急预案已演练**
  验证：测试环境完成「接管 → 手工 `--cascade=false` 退场 → 集群 Deployment 原样保留」演练（运维手册第 5 节）；生产值班群已同步退场命令与历史清理只读核验口径。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **监控告警已配置（接管失败率）**
  验证：值班巡检项含接管任务终态核对；基于 `takeover_tasks` 的失败率告警（阈值建议单批 failed 占比 ≥ 10%）已在监控平台登记或纳入人工巡检清单。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **Token 有效期与轮换计划已登记**
  验证：GitLab Project Access Token 有效期、负责人、轮换周期已录入值班台账。
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 4. 交付

- [ ] **文档已交付给运维团队**
  验证：以下文档链接已在团队知识库可访问，且运维负责人已确认阅读：
  - [运维手册](TAKEOVER_OPERATIONS.md)（准备/监控/排查/回滚）
  - [用户手册·接管章节](USER_GUIDE.md)（含 SOP）
  - [架构文档](ARCHITECTURE.md)（原理）
  - [手动验证文档](takeover-manual-verification.md)（回归用）
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 5. 已知运营约束（不阻塞上线）

| 项 | 影响 | 处置与跟进 |
| --- | --- | --- |
| 真实生产 GitLab/ArgoCD 环境的手工验证需随首次上线执行 | 依赖本清单第 2 项 | 首次对生产环境执行接管前完成 |
| 批量外部回滚已暂停（接口返回 409） | 避免误删扩大影响面；单应用退场走 `argocd app delete --cascade=false` 手工操作，历史清理走原任务只读核验 | 长期安全策略，详见运维手册第 5 节 |
| 仅提供任务级「重试失败应用」（无单项重试按钮） | 单应用重试需触发任务级重试（仅重跑 `failed` 条目，不影响 `success`/`skipped`） | 视后续需求评估 |

签署（全部通过后）：负责人 ＿＿＿＿ / SRE 审阅 ＿＿＿＿ / 日期 ＿＿＿＿
