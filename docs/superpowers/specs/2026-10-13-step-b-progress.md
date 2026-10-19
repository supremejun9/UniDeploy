# 第二步 B 实施进度交接（部署链路统一 + 首次部署安全校验）

日期：2026-10-13。**全部完成（2026-10-14 收尾）**：前端 Modal、集成回归、设计文档状态均已落地。以下为实施记录。

## 收尾完成项（2026-10-14）

1. **前端确认 Modal**：`WorkloadChangeConfirmModal.tsx`（diff 表格 path/existing/rendered + target_image）；`api/deployments.ts` 新增 `extractWorkloadChangeDetail`（axios 错误 → 40901 detail 提取）；`DeploymentConsole.tsx` onError 捕获弹窗、确认后带 `force: true` 重提交原 payload；`CreateDeploymentPayload.force` 类型。
2. **轮询收敛修复**：`startPolling` 仅在 `record.GitOpsImage != ""` 时做镜像匹配（matchesDeploymentImage 对空 GitOpsImage 恒 false 导致统一链路永不收敛，集成测试曾因此全挂）。
3. **503 语义修复**：`CreateDeployment` 中 ArgoCD 裸错误包装 `ServiceUnavailableDetail`（`TestCreateDeploymentExternalFailureConverged` 期望 50301），40901 等业务 AppError 原样透传。
4. **审计测试修复**：`waitForAuditLog` 加 `created_at DESC`（创建类路由审计 resource_id 为空，全量跑会命中其他测试留下的同 action 旧记录）。
5. **验证结果**：后端集成 `./tests/integration/` 全量两轮通过（364s/轮）；前端 vitest 218/218 通过；`go build/vet`、`tsc -b`、eslint 干净。存量失败仅 redis 快照类 5 个 + GitConfig/GitOpsBootstrap 2 个（本机 redis 不可用，与本次无关）。

## 已完成（后端，build/vet/test 全绿）

1. **EnsureApplicationSafe**（`backend/internal/service/deployment_gitops.go`）：统一部署写入入口。
   - 普通应用直通 `EnsureApplication`；接管应用：live 无 `image.tag` 参数（未迁移）且 `force=false` 时走干跑校验
   - 干跑 `dryRunWorkloadDiff`：读 GitLab 最新 values → `primaryImageNode` 前置校验（整串镜像结构拦截并指引拆分 chart）→ 注入 `values.image.tag` → 模板仓 chart 本地渲染 → 与集群 live Deployment 经 `takeover.NormalizeDeploymentTyped` 同一 typed 表达后 `ValidateRendering`
   - `hasUnexpectedWorkloadChange`：工作负载差异路径（replicas/containers/initContainers/volumes/nodeSelector/tolerations/strategy）中，容器 image == 目标镜像（`repo:ImageTag`，用户主动升级）放行，其余非预期 → `errx.Conflict("接管应用迁移首次部署会变更工作负载…").WithDetail(WorkloadChangeDetail{Type:"workload_change_requires_confirmation", TargetImage, Diff})`（40901）
   - `liveHasImageTagParameter` 识别已迁移（单/双 source 都支持）
2. **三条链路替换**（deployment_service.go）：Deploy / ExecuteApprovedDeployment / RollbackDeployment 的 `deployGitOpsImage` 分支全部改 `EnsureApplicationSafe`（审批执行透传 `record.Force`）。已删：`deployGitOpsImage`、`validateGitOpsSource`、`patchValuesImage`、`gitOpsPatchError`、`gitOpsAutoSyncEnabled`、`unifyTakeoverApplication`。
3. **applyApplicationGitOpsSpec**：接管应用统一填充（RepoURL=binding 模板仓、集群内 destination、ValuesFiles、ReleaseName、UseValuesReplicas）；平台形态（image.tag + automated）。
4. **SyncDeployment**：接管分支删除，统一 `SyncApplication`；approved 记录分流 ExecuteApprovedDeployment（两类应用一致）。
5. **轮询**：`HandleArgoCDStatusChange` 仅 `record.GitOpsImage != ""`（存量在途）走 GitOps 匹配；新部署与普通应用一致按 summary 收敛；`matchesGitOpsImage` 空 GitOpsImage 恒 false。
6. **Force 持久化**：`model.DeploymentRecord.Force` + `migrations/0038_deployment_records_force.sql`；`CreateDeploymentInput.Force`；handler `CreateDeploymentRequest.Force` 透传。
7. **errx**：`AppError.Detail` + `WithDetail`；`response.ErrorEnvelope.Detail` 随 409 响应输出（前端取 `envelope.detail`）。
8. **k8s**：新增 `GetDeployment`。
9. **takeover/validate.go**：新增 `NormalizeDeploymentTyped`（渲染产物 typed 往返，消除 Quantity 字面假阳性 0.1↔100m）；`normalizePodSpec` 对称剔除空 resources。
10. **测试**：`deployment_gitops_test.go` 重写为统一链路（migrate clean / workload change 40901+diff / force / already migrated / manual sync / binding changed / wrong environment + rollback / approval / approval workload change）；`deployment_takeover_safe_test.go` 纯函数分类用例；`application_gitops_destination_test.go` 更新为接管填充语义。三迁移场景已覆盖。

## 待办

1. ~~**前端确认 Modal**~~ ✅ 已完成（见「收尾完成项」）。
2. ~~**集成回归**~~ ✅ 全量两轮通过。
3. ~~**前端测试**~~ ✅ vitest 218/218。
4. ~~**全量后端**~~ ✅ 仅剩存量失败（redis 快照类 5 个 + TestApplicationGitConfigSourceAndApproval + TestApplicationGitOpsBootstrap，本机 redis 不可用，与本次无关）。
5. ~~**文档**~~ ✅ 设计文档第二步已标注完成。
6. ~~**验收对照**~~ ✅ 删除 takeover 分支 ✓；40901+diff ✓；force ✓；前端 Modal ✓；集成三场景 ✓。
7. ~~**后续增强（未实施）**~~ ✅ 已由第二步 C 落地：[2026-10-14-step-c-stale-deployment-cleanup.md](./2026-10-14-step-c-stale-deployment-cleanup.md)。

## 关键语义备忘

- 校验仅触发于"接管应用 + live 无 image.tag 参数 + force=false"；迁移完成（live 带 image.tag）后与普通应用无差别。
- 部署不再写 `record.GitOpsImage`（存量在途记录轮询兼容保留）；统一链路 puts=EnsureApplication upsert，同步靠 upsert 开启的 auto-sync，sync 计数为 0。
- `validateTakeoverDeployment`（记录与绑定一致性）保留，SyncDeployment/Execute 仍把关。
- 测试假 GitLab 的 values 内容须 `strings.ReplaceAll(configFixture, "office-bpm", app.Name)` 与 `ValuesPath=apps/<app.Name>/values.yaml` 绑定一致（valuesTarget 校验）。
