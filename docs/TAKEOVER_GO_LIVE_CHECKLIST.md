# 存量应用接管 · 上线检查清单（Go-Live Checklist）

> 每项含验证方式，由值班运维逐项勾选并署名。全部通过后方可对生产环境执行接管。

## 1. 基础配置

- [ ] **GitLab 仓库已配置（通过界面）**
  验证：系统设置 → GitLab 仓库 → 存在 purpose=**模板仓（template）** 的记录 → 点「测试连接」返回成功（项目可达 + 分支存在 + Token 权限）。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **通用模板已上传到 GitLab**
  验证：GitLab 仓库可见 `templates/java-springboot`、`templates/go-generic`、`templates/node-generic`、`templates/generic` 四套 chart（各含 Chart.yaml / values.yaml / templates/）；或抽查 `GET` raw 文件返回 200。模板须为 **selectorLabels 支持版**（deployment.yaml 的 selector 含 `{{- with .Values.selectorLabels }}`，commit `ec5b87e` 起）——旧 chart 接管带 selector 附加标签的应用会在首次 sync 因 immutable 失败。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **权限已配置**
  验证：以 ops 账号实测扫描（`environments:view`）与接管（`deployments:create`）可用；以 developer 账号实测 execute 被拒（403）。
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 2. 测试环境验证

- [ ] **手动验证文档已完整走一遍**
  验证：按 [takeover-manual-verification.md](takeover-manual-verification.md) 完成「扫描 → 预览 → 接管 → 任务跟踪 → 失败场景 → 回滚」全流程，三项核心保障逐条确认：
  - 集群 Deployment 规格与接管前一致（`kubectl get deploy -o jsonpath` 对比）；
  - GitLab 三件套为单次原子提交（同一 commit）；
  - 回滚后 Application 与 Git 目录删除、Deployment 保留。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **迁移已执行**
  验证：生产库存在 `takeover_tasks` / `takeover_items` / `gitlab_repos` 表（`\dt` 或迁移日志含 0026_takeover）。
  负责人：＿＿＿＿ 日期：＿＿＿＿

## 3. 生产准备

- [ ] **存量应用清单已梳理（分批接管计划）**
  验证：`kubectl get deploy -A` 输出已标注每应用归属（可接管 / 已被 ArgoCD 管理 / 被其它 controller 管理）与批次；每批 ≤ 10 个，首批选非核心应用。
  负责人：＿＿＿＿ 日期：＿＿＿＿

- [ ] **回滚流程已演练**
  验证：测试环境完成「接管 → 回滚 → 集群 Deployment 原样保留」演练（运维手册 4.3 节）；生产值班群已同步回滚预案。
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

## 5. 遗留问题（已知，不阻塞上线）

| 问题 | 影响 | 跟进计划 |
| --- | --- | --- |
| `TestApplicationImagesFromRegistry` 与 `TestAuditLogs` 为既有失败用例（与接管无关） | 无（接管测试全绿） | 随平台修复单独跟进 |
| 真实 GitLab/ArgoCD 环境的手动验证待执行 | 上线依赖本清单第 2 项 | 生产接管前必须完成 |
| 单项重试接口未实现（当前仅任务级「重试失败应用」） | 单应用重试需整批触发重试（仅重试 failed 项，影响可控） | 列入后续迭代 |
| 界面暂无单项回滚入口 | 单应用回滚走 ArgoCD CLI / GitLab 手工（运维手册 4.2 节） | 列入后续迭代 |

签署（全部通过后）：负责人 ＿＿＿＿ / SRE 审阅 ＿＿＿＿ / 日期 ＿＿＿＿
