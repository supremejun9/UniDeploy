# 存量应用导入（接管）· 上线检查清单（Go-Live Checklist）

> 每项含验证方式，由值班运维逐项勾选并署名。全部通过后方可对生产环境执行存量应用导入。

## 1. 基础配置

- [ ] **GitOps 配置仓库已配置并连通（无需任何公共 Helm 模板）**
  验证：系统设置 → **GitOps 配置仓库** → 已配置 GitLab 仓库（生产环境建议独立配置仓 `gitops-prod` 或独立受控分支）并点击「测试连接」返回成功（项目可达 + 分支存在 + Token 写权限，且已录入 `expires_at` 到期预警时间）。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **目标环境与 ArgoCD 映射已校验**
  验证：环境管理 → 目标环境的 `argocd_destination_server` 与 `argocd_project`（默认 `default`）已填写，点击「测试连接」确认 K8s API 与 ArgoCD Project/Destination 授权双绿；共享 ArgoCD 多环境场景已确认环境名唯一。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **平台权限与目标集群最小 RBAC 已就位**
  验证：
  - 平台侧：以 `ops` 账号在 **接管工作台**（`/takeover`）实测扫描（`environments:view`）与导入（`deployments:create`）可用；以无发布权限账号实测导入被拒（`403`）；生产环境导入受显式 `is_production` 生产发布权限保护；
  - 集群侧：目标集群已应用最新 `deploy/k8s/target-cluster-rbac.yaml`，执行 `kubectl auth can-i list horizontalpodautoscalers.autoscaling -A`、`kubectl auth can-i get statefulsets.apps -A`、`kubectl auth can-i get cronjobs.batch -A` 均返回 `yes`，且 `kubectl auth can-i get secrets -A` 返回 `no`（零读 Secret 权限）。
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 2. 测试/预发环境验证

- [ ] **深度护栏、HPA 兼容与 0 重启导入闭环已完整演练**
  验证：在测试环境按 [TAKEOVER_OPERATIONS.md](TAKEOVER_OPERATIONS.md) 第 3 节完成 4 类样本验证：
  - 明文敏感 env（含带口令连接 URI / JVM 参数）样本被阻断级护栏准确拦截；
  - 带 HPA 的负载自动以 `hpa_managed=true` 导入（`kustomization.yaml` 无静态 `replicas`，ArgoCD 自动注入 `/spec/replicas` `ignoreDifferences`）；
  - `Deployment` / `StatefulSet` / `CronJob`（及自定义不可变 `selector.matchLabels`）经 `krusty` 首同步零差异校验，写入 `envs/<env>/<app>/` 并同步后，**现网业务 Pod UID 与 `RESTARTS` 计数 100% 零变化（0 重启）**；
  - 非级联安全退场：删除/解绑应用（或按手工三步拆弹法摘除 Application）后，现网业务 Pod 原样保留零中断。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **数据库迁移已执行至 v2.0 最新基线（`0088`）**
  验证：`SELECT max(version), count(*) FROM schema_migrations;` 返回最大版本 `0088`、总行数 `87`（`0050` 为历史永久缺号）；确认 `0085`～`0088`（`application_gitops_bindings` Kustomize/HPA/异名负载唯一索引、`project_groups`、`application_secrets`、`release_trains` 等）均已落账。
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 3. 生产准备

- [ ] **存量工作负载分批导入计划已梳理**
  验证：`kubectl get deploy,sts,cronjob -A` 输出已标注每项状态（可导入 / 已纳管 / 含 HPA 自动免管 / 含明文敏感 env 需前置整改）及伴生 `Service`/`Ingress`；每批 ≤ 10 个，首批选非核心服务，并已保存导入前 Pod 运行基线快照。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **非级联退场与应急预案已同步值班群**
  验证：生产值班群已同步 [TAKEOVER_OPERATIONS.md](TAKEOVER_OPERATIONS.md) §5 非级联拆弹退场命令（严禁对带 finalizer 的历史 Application 直接裸删，必须先置空 `syncPolicy` 与 `finalizers` 再 `--cascade=orphan`）。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **凭证到期预警与轮换计划已登记**
  验证：GitLab PAT、镜像仓凭证与目标集群 Kubeconfig 均已登记有效期与负责人，通知渠道测试发送通过。
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 4. 交付文档确认

- [ ] **最新 v2.0 文档已交付运维团队审阅**
  - [存量应用导入运维与端到端验证手册](TAKEOVER_OPERATIONS.md)
  - [用户手册·存量导入章节](USER_GUIDE.md)
  - [架构文档](ARCHITECTURE.md) 与 [v2.0 升级与无损重纳管方案](V2_ARCHITECTURE_UPGRADE_PLAN.md)
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 5. 已知运营约束（不阻塞上线）

| 项 | 影响 | 处置与跟进 |
| --- | --- | --- |
| 批量外部回滚永久停用（接口返回 `409`） | 防止单次误操作批量删除外部资源；退场走平台单应用/单环境非级联解绑或 CLI `--cascade=orphan` | 长期安全基线，见 [TAKEOVER_OPERATIONS.md](TAKEOVER_OPERATIONS.md) §5 |
| 任务级「重试失败应用」按整批 `failed` 项重跑 | 仅重跑 `failed` 条目，不影响同批 `success` 与 `skipped` 条目 | 符合幂等设计 |

签署（全部通过后）：负责人 ＿＿＿＿ / SRE 审阅 ＿＿＿＿ / 日期 ＿＿＿＿
