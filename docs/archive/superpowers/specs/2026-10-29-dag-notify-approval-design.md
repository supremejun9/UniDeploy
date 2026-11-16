# DAG 节点库新增「消息通知」与「审批」— 设计文档

日期:2026-10-29
状态:待用户确认

## 1. 背景与目标

DAG 流水线节点库现有 5 种原生类型(shell/buildkit/argocd_deploy/ssh_deploy/git_clone)。本设计新增两个原生节点类型:

- **notify(消息通知)**:Go 进程内直接 HTTP POST Webhook,不拉 K8s Job;支持 `${VAR}` 变量插值与 4000 字符截断;支持企业微信/钉钉/飞书三种报文格式。
- **approval(审批)**:运行到该节点时流水线挂起,审批单落库,审批人在流水线运行详情页通过/拒绝后流水线继续或失败。

原节点库中 shell 变体「消息通知」(curl 脚本)保留并改名「Webhook 通知 (curl)」,历史画布节点经 `config.preset` 反查渲染不受影响。

## 2. SQL 迁移(migrations/0044_pipeline_approvals.sql)

```sql
-- Phase: DAG 审批节点(流水线级人工审批单)
-- 原则:只增不删;审批单生命周期跟随运行记录级联清理

CREATE TABLE IF NOT EXISTS pipeline_approvals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id UUID NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    node_run_id UUID NOT NULL REFERENCES pipeline_run_nodes(id) ON DELETE CASCADE,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',   -- pending/approved/rejected/expired(复用 ApprovalStatus* 常量)
    approvers JSONB NOT NULL DEFAULT '[]'::jsonb,    -- 审批人用户名/角色列表(复用 StringList)
    approved_by VARCHAR(255),                        -- 通过人(终态后不可变)
    rejected_by VARCHAR(255),                        -- 拒绝人
    comment TEXT,                                    -- 审批意见(拒绝时必填)
    expires_at TIMESTAMP NOT NULL,                   -- 审批截止时间,超时转 expired
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

-- node_run_id 唯一:一次节点运行一张审批单,执行器重启重放幂等复用
CREATE UNIQUE INDEX IF NOT EXISTS uk_pipeline_approvals_node_run ON pipeline_approvals (node_run_id);
CREATE INDEX IF NOT EXISTS idx_pipeline_approvals_status ON pipeline_approvals (status);
```

## 3. 后端模型(internal/model/pipeline.go)

```go
const (
    NodeTypeNotify   = "notify"   // 消息通知节点(进程内 Webhook POST,无 K8s Job)
    NodeTypeApproval = "approval" // 人工审批节点(阻塞轮询审批单,支持重启重放)
)
// IsValidNodeType 白名单加入两者
// 审批单状态复用 deployment_approval.go 的 ApprovalStatusPending/Approved/Rejected/Expired

// PipelineApproval 流水线审批单;node_run_id 唯一(一次节点运行一张审批单)
type PipelineApproval struct {
    ID         string     `gorm:"primaryKey;type:uuid" json:"id"`
    RunID      string     `gorm:"column:run_id;type:uuid;not null" json:"run_id"`
    NodeRunID  string     `gorm:"column:node_run_id;type:uuid;not null;uniqueIndex" json:"node_run_id"`
    Status     string     `gorm:"size:20;not null;default:pending;index" json:"status"`
    Approvers  StringList `gorm:"column:approvers;type:jsonb;not null" json:"approvers"`
    ApprovedBy *string    `gorm:"column:approved_by;size:255" json:"approved_by"`
    RejectedBy *string    `gorm:"column:rejected_by;size:255" json:"rejected_by"`
    Comment    *string    `gorm:"column:comment;type:text" json:"comment"`
    ExpiresAt  time.Time  `gorm:"column:expires_at;not null" json:"expires_at"`
    CreatedAt  time.Time  `json:"created_at"`
    UpdatedAt  time.Time  `json:"updated_at"`
}
```

## 4. Repository(internal/repository/pipeline_approval_repository.go)

| 方法 | 行为 |
|---|---|
| `Create(ctx, *PipelineApproval)` | 插入审批单 |
| `FindByNodeRunID(ctx, nodeRunID)` | 按节点运行行查审批单;无记录返回 `model.ErrApprovalNotFound` |
| `Decide(ctx, id, decision, by, comment) (bool, error)` | 条件更新 `status='pending' → approved/rejected`;返回 false 表示已被处理(幂等护栏) |
| `Expire(ctx, id) (bool, error)` | 条件更新 `status='pending' AND expires_at < now() → expired` |

## 5. 执行器(internal/pipeline/executors/)

### 5.1 notify.go — NotifyExecutor

- `NewNotifyExecutor()` 无外部依赖;`Type() = "notify"`。
- config:`webhook_url`(必填)、`message`(必填)、`format`(wecom/dingtalk/feishu,默认 wecom)。
- 流程:
  1. 变量插值:对 `message` 做 `${VAR}` → `tc.Variables[VAR]` 替换(未定义的占位保持原样)。
  2. 截断:插值后的 message 超过 4000 字符截断到 4000(防上游日志打爆 Webhook)。
  3. 按格式构造 JSON 报文并 `http.Post`(10s 超时):
     - wecom/dingtalk:`{"msgtype":"text","text":{"content":...}}`
     - feishu:`{"msg_type":"text","content":{"text":...}}`
  4. 非 2xx → 节点 failed(报状态码与响应摘要);成功 → `WriteLog` 确认行后 success。
- 无 K8s Job,`external_ref` 留空。

### 5.2 approval.go — ApprovalExecutor

- `NewApprovalExecutor(repo *repository.PipelineApprovalRepository)`;`Type() = "approval"`。
- config:`approvers`(逗号分隔用户名,必填)、`timeout_hours`(默认 48,对齐平台审批超时)。
- 流程:
  1. **幂等查单**:先 `FindByNodeRunID`;已有单则按其状态处理(重启重放衔接):
     - `approved` → 直接 success(产出 `APPROVED_BY`/`APPROVAL_COMMENT`)
     - `rejected`/`expired` → 直接 failed
     - `pending` → 复用继续轮询(不重复建单)
  2. **建单**:无单则 `Create`(approvers 解析 trim 去空,`expires_at = now + timeout_hours`),`WriteLog` 提示审批人与截止时间。
  3. **轮询**(5s 节奏,复用 `executorPollEvery`):
     - `status == approved` → success,`ReportOutput` 写入 `APPROVED_BY`、`APPROVAL_COMMENT` 供下游 `${VAR}` 引用。
     - `status == rejected` → failed(日志含拒绝人与意见)。
     - `status == pending && now > expires_at` → `Expire` 置 expired 后 failed。
     - ctx 取消(运行取消/中止)→ 按 aborted 收敛(引擎已有语义),审批单留 pending 由 `expires_at` 兜底过期。

## 6. 接口定义(internal/handler/pipeline_approval_handler.go)

挂在现有 `pipelineRuns` 路由组,权限复用 `approvals:*` 中间件:

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/pipeline-runs/:runId/nodes/:nodeRunId/approval` | `PermApprovalsView` | 审批单详情(状态/审批人/剩余时间/意见) |
| POST | `/pipeline-runs/:runId/nodes/:nodeRunId/approval/approve` | `PermApprovalsApprove` | 通过;body `{comment?}` |
| POST | `/pipeline-runs/:runId/nodes/:nodeRunId/approval/reject` | `PermApprovalsReject` | 拒绝;body `{comment}`(必填,对齐部署审批) |

Service 层(`PipelineApprovalService` 或并入 pipeline_service,实现时按现有拆分习惯定)校验:
- run/nodeRun 存在且 node_run 属于该 run(404);
- 审批单存在且 pending(409「已处理」);
- `user.Username ∈ approvers || user.Role ∈ approvers`(403,与部署审批 `loadPendingApproval` 完全一致,无 admin 例外)。

**测试发送端点**(编辑器「测试发送」按钮用):

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| POST | `/pipelines/notify/test` | `PermPipelinesConfigure` | body `{webhook_url, format, message}`,进程内直发并返回结果 |

## 7. 前端

### 7.1 types/pipeline.ts
`PipelineNodeType` 联合类型追加 `'notify' | 'approval'`。

### 7.2 dagMeta.ts
- `NODE_TYPE_META` 新增 notify(BellOutlined,琥珀色)、approval(SafetyCertificateOutlined,紫色)元数据。
- `PALETTE_GROUPS`「基础任务」分组新增两个原生条目(key=类型同名);原 shell 变体条目 label 改「Webhook 通知 (curl)」,其余不动。
- `nodeSummary`:notify 显示 Webhook host;approval 显示「审批: a, b」。
- `PipelineNodeRunStatus` 不变(审批挂起期间节点状态为 running)。

### 7.3 PropertiesPanel.tsx
- `nodeType === 'notify'`:Webhook URL / 消息内容 / 格式下拉(企微/钉钉/飞书,默认企微)+ **「测试发送」按钮**(调 `/pipelines/notify/test`,成功 Message 提示,失败展示原因)。
- `nodeType === 'approval'`:审批人输入(逗号分隔)/ 审批时限小时数(默认 48)。
- 原 shell notify 变体表单保留不动。

### 7.4 运行详情(NodeLogDrawer.tsx 内嵌审批区块)
点击 approval 节点弹出的日志抽屉顶部渲染审批操作面板:
- `Statistic.Countdown` 倒计时至 `expires_at`(剩余时间);
- 审批人列表、当前状态 Tag;
- pending 且当前用户在审批人列表(或 admin)时显示「通过 / 拒绝」按钮 + 意见输入;操作成功后刷新 run nodes 与审批单。

## 8. 接线(cmd/server/main.go)

```go
dagEngine.RegisterExecutor(executors.NewNotifyExecutor())
dagEngine.RegisterExecutor(executors.NewApprovalExecutor(pipelineApprovalRepo))
```

repository 实例随现有 repo 构造段创建;handler 与路由注册对齐现有模式。

## 9. 测试

- 后端:notify 格式报文/插值/截断/非 2xx 单测;approval 建单/幂等复用(四态)/超时转 expired/下游产出单测;repo Decide/Expire 条件更新单测;service 审批人判定(403/409)单测。
- 前端:dagMeta 新增类型与摘要测试;PropertiesPanel 新表单与测试发送交互测试;RunNode/NodeLogDrawer 审批面板测试。
- 全量 `go test ./...` 与前端 `vitest` 全绿后交付,暂停等待实机测试(审批挂起与放行),测试通过后再提交代码。

## 10. 边界细节(用户确认吸收)

1. 审批超时判定同时看 `status` 与 `expires_at`:pending 且过期 → 先置 expired 再报错;重启重放遇终态单(approved→success,rejected/expired→failed)不重复建单。
2. notify 插值后 message 截断至 4000 字符。
3. PropertiesPanel notify 表单带「测试发送」;运行详情审批面板带「通过/拒绝」与 `Statistic.Countdown` 剩余时间。
