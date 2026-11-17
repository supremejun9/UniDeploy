# 流水线 DAG 化 —— 第一阶段设计（数据模型 + 调度引擎接口）

> 状态：**已实现**（2026-11-16 校正）。迁移落地：`0042_pipeline_dag`、`0043_pipeline_nodes_archived`、`0044_pipeline_approvals`、`0052_graph_snapshot`（运行定义冻结）、`0053_run_lease`（租约单执行者）、`0054_deploy_idempotency`（argocd_deploy 幂等键）；引擎与执行器在 `backend/internal/pipeline/`，前端编排画布与运行视图已上线。本文保留为设计记录，运行语义以 [ARCHITECTURE.md](ARCHITECTURE.md) §6 与代码为准。

## 1. 总体兼容策略

- `pipelines.provider` 枚举扩为 `jenkins / native / dag` 三值并存。老记录不动，新编排流水线用 `dag`。
- `pipeline_runs` 继续作为唯一运行记录表：`status`（整体状态）与 `parameters`（触发参数）列已存在，无需变更；DAG 运行的节点明细全部落在 `pipeline_run_nodes`。
- 过渡判据：`provider = dag` 时前端读 `pipeline_run_nodes` 展示节点视图，否则走原有单构建视图。历史数据 `run_nodes` 为空，天然兼容。
- 节点执行复用 `internal/native` 已验证的 K8s Job 拉起/轮询/日志设施，不引入宿主机 Docker。

## 2. SQL 迁移草稿（backend/migrations/0042_pipeline_dag.sql）

```sql
-- Phase: DAG 流水线（第一阶段：数据模型）
-- 原则：只增不删；pipelines / pipeline_runs 既有列全部保留

-- 2.1 provider 支持 dag 引擎
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS variables JSONB DEFAULT '{}'::jsonb; -- 全局变量（触发参数之外的静态变量）

-- 2.2 节点定义表
CREATE TABLE IF NOT EXISTS pipeline_nodes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    pipeline_id UUID NOT NULL REFERENCES pipelines(id) ON DELETE CASCADE,
    node_name VARCHAR(64) NOT NULL,              -- 业务名（build / test / deploy），pipeline 内唯一
    node_type VARCHAR(32) NOT NULL,              -- shell / buildkit / argocd_deploy / ssh_deploy ...
    config JSONB DEFAULT '{}'::jsonb,            -- 节点类型私有参数（镜像、命令、目标环境等）
    depends_on JSONB DEFAULT '[]'::jsonb,        -- 前置节点 node_name 数组；[] 表示根节点
    timeout_seconds INT,                         -- 单节点超时（空 = 引擎默认 30min）
    position_x INT,                              -- 可视化画布坐标
    position_y INT,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW(),
    UNIQUE (pipeline_id, node_name)
);

CREATE INDEX IF NOT EXISTS idx_pipeline_nodes_pipeline_id ON pipeline_nodes (pipeline_id);

-- 2.3 运行时节点状态表
CREATE TABLE IF NOT EXISTS pipeline_run_nodes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id UUID NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    node_id UUID NOT NULL REFERENCES pipeline_nodes(id),
    -- 冗余快照：运行期间定义被编辑不影响历史回看与进行中运行
    node_name VARCHAR(64) NOT NULL,
    node_type VARCHAR(32) NOT NULL,
    config_snapshot JSONB DEFAULT '{}'::jsonb,
    status VARCHAR(20) NOT NULL DEFAULT 'pending', -- pending/running/success/failed/skipped/aborted
    external_ref VARCHAR(255) NOT NULL DEFAULT '', -- 该节点 K8s Job 的 namespace/job-name（独立日志流定位用）
    started_at TIMESTAMP,
    finished_at TIMESTAMP,
    duration_seconds INT,
    log_snapshot TEXT,                             -- 与 pipeline_runs.log_snapshot 同款，节点独立日志
    failure_detail JSONB,                          -- 复用 FailureDetail 结构
    outputs JSONB DEFAULT '{}'::jsonb,             -- 节点产出（如 IMAGE_REF），供下游节点 Variables 合并
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_pipeline_run_nodes_run_id ON pipeline_run_nodes (run_id);
CREATE INDEX IF NOT EXISTS idx_pipeline_run_nodes_status ON pipeline_run_nodes (status);
```

### 设计取舍说明

| 决策 | 理由 |
|---|---|
| `depends_on` 存 `node_name` 而非 ID | 编排保存前节点可能尚无 ID；name 有 `(pipeline_id, node_name)` 唯一约束兜底；可读，便于 API 直接回显 |
| run_nodes 冗余 name/type/config 快照 | 节点定义表是"活"的，运行明细必须是"死"的；否则改定义会污染进行中/历史运行 |
| 节点状态含 `aborted` | run 级已有 aborted（手动取消），取消需级联到在跑节点，语义对齐 |
| 新增 `outputs` 列 | buildkit 产出 IMAGE_REF → argocd_deploy 消费是核心场景，无它则节点间只能传静态变量 |
| `pipeline_runs` 零改动 | 整体状态 `status`、触发参数 `parameters` 均已存在（认真核对过 0004/0039 迁移），KISS |

## 3. GORM Model 草稿（追加至 backend/internal/model/pipeline.go）

```go
// DAG 流水线相关枚举
const (
	PipelineProviderDAG       = "dag"

	NodeStatusPending = "pending"
	NodeStatusRunning = "running"
	NodeStatusSuccess = "success"
	NodeStatusFailed  = "failed"
	NodeStatusSkipped = "skipped"
	NodeStatusAborted = "aborted"
)

// JSONMap 任意结构 JSONB；节点 config / outputs 使用
type JSONMap map[string]any // 实现 driver.Valuer / sql.Scanner，风格同 ParamMap

// StringSlice 字符串数组 JSONB；depends_on 使用
type StringSlice []string  // 同上

// PipelineNode 节点定义
type PipelineNode struct {
	ID             string      `gorm:"primaryKey;type:uuid" json:"id"`
	PipelineID     string      `gorm:"column:pipeline_id;type:uuid;not null;index" json:"pipeline_id"`
	NodeName       string      `gorm:"column:node_name;size:64;not null;uniqueIndex:uk_pipeline_nodes,priority:2" json:"node_name"`
	NodeType       string      `gorm:"column:node_type;size:32;not null" json:"node_type"`
	Config         JSONMap     `gorm:"column:config;type:jsonb;default:'{}'" json:"config"`
	DependsOn      StringSlice `gorm:"column:depends_on;type:jsonb;default:'[]'" json:"depends_on"`
	TimeoutSeconds *int        `gorm:"column:timeout_seconds" json:"timeout_seconds,omitempty"`
	PositionX      *int        `gorm:"column:position_x" json:"position_x,omitempty"`
	PositionY      *int        `gorm:"column:position_y" json:"position_y,omitempty"`
	CreatedAt      time.Time   `json:"created_at"`
	UpdatedAt      time.Time   `json:"updated_at"`
	// uniqueIndex:uk_pipeline_nodes 的 priority:1 需在 PipelineID tag 上补 priority:1（组合唯一 pipeline_id+node_name）
}

// PipelineRunNode 运行时节点状态
type PipelineRunNode struct {
	ID             string         `gorm:"primaryKey;type:uuid" json:"id"`
	RunID          string         `gorm:"column:run_id;type:uuid;not null;index" json:"run_id"`
	NodeID         string         `gorm:"column:node_id;type:uuid;not null" json:"node_id"`
	NodeName       string         `gorm:"column:node_name;size:64;not null" json:"node_name"`
	NodeType       string         `gorm:"column:node_type;size:32;not null" json:"node_type"`
	ConfigSnapshot JSONMap        `gorm:"column:config_snapshot;type:jsonb;default:'{}'" json:"config_snapshot"`
	Status         string         `gorm:"size:20;not null;default:pending;index" json:"status"`
	ExternalRef    string         `gorm:"column:external_ref;size:255;not null;default:''" json:"external_ref"`
	StartedAt      *time.Time     `gorm:"column:started_at" json:"started_at"`
	FinishedAt     *time.Time     `gorm:"column:finished_at" json:"finished_at"`
	DurationSeconds *int          `gorm:"column:duration_seconds" json:"duration_seconds"`
	LogSnapshot    *string        `gorm:"column:log_snapshot;type:text" json:"-"`
	FailureDetail  *FailureDetail `gorm:"column:failure_detail;type:jsonb" json:"failure_detail,omitempty"`
	Outputs        JSONMap        `gorm:"column:outputs;type:jsonb;default:'{}'" json:"outputs"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`

	Run  *PipelineRun  `gorm:"foreignKey:RunID" json:"-"`
	Node *PipelineNode `gorm:"foreignKey:NodeID" json:"-"`
}
// BeforeCreate 与现有风格一致：补 NewUUID、默认 status=pending
```

`Pipeline` 结构体追加 `Variables JSONMap` 字段（column:variables）。

## 4. 调度引擎接口草稿（backend/internal/pipeline/engine.go）

在需求给定签名基础上补充最小必要项（标注 ➕）：

```go
package pipeline

import (
	"context"

	"github.com/google/uuid"

	"unideploy/internal/model"
)

// TaskExecutor 每种节点类型的执行器（插件化扩展点）
type TaskExecutor interface {
	// Type 返回该执行器对应的节点类型（如 "shell", "buildkit"）
	Type() string
	// Execute 执行具体的任务逻辑；阻塞至任务终态或 ctx 取消
	Execute(ctx context.Context, taskCtx *TaskContext) error
}

// TaskContext 节点执行所需的全部上下文
type TaskContext struct {
	RunID       uuid.UUID
	NodeRunID   uuid.UUID          // ➕ 定位 pipeline_run_nodes 行（上报/日志/外部引用都挂它）
	Node        *model.PipelineNode
	Variables   map[string]string  // 全局变量 < 触发参数 < 直接上游 outputs；并行上游同名产出冲突显式失败（见 §8）
	ReportStatus func(status string)   // running/success/failed/aborted（skipped 由引擎写，不经执行器）
	WriteLog     func(content string)  // 引擎侧加时间戳前缀、截断、落 log_snapshot 并推 WS
	SetExternalRef func(ref string)    // ➕ 执行器拉起 K8s Job 后回报，前端日志流凭它定位
	ReportOutput  func(key, value string) // ➕ 写入 run_nodes.outputs，调度下游前合并进其 Variables
}

// RunEventSink 引擎 → 外部的事件出口（落库后由实现方广播 eventbus / SSE）
type RunEventSink interface { // ➕ 前端节点图实时刷新依赖，引擎不直接依赖 eventbus 具体实现
	NodeStatusChanged(ctx context.Context, runID uuid.UUID, nodeRunID uuid.UUID, status string)
	LogAppended(ctx context.Context, runID uuid.UUID, nodeRunID uuid.UUID, line string)
}

// RunStore 引擎所需的持久化操作（实现阶段落 repository 层，此处只定契约）
type RunStore interface { // ➕
	LoadRunGraph(ctx context.Context, runID uuid.UUID) (run *model.PipelineRun, defs []*model.PipelineNode, runNodes []*model.PipelineRunNode, err error)
	UpdateNodeStatus(ctx context.Context, nodeRunID uuid.UUID, status string, startedAt, finishedAt *time.Time, externalRef string) error
	AppendNodeLog(ctx context.Context, nodeRunID uuid.UUID, content string) error
	SaveNodeOutputs(ctx context.Context, nodeRunID uuid.UUID, outputs model.JSONMap) error
	FinishRun(ctx context.Context, runID uuid.UUID, status string) error
}

// Engine DAG 调度器
type Engine interface {
	// Run 执行整条流水线（拓扑解析 → 就绪层并发调度 → 聚合终态）；幂等：重复 Run 返回 ErrRunNotRunnable
	Run(ctx context.Context, runID uuid.UUID) error
	// RegisterExecutor 注册节点执行器（按 Type() 去重，后注册覆盖先注册）
	RegisterExecutor(executor TaskExecutor)
	// Cancel 取消运行：在跑节点收取消信号（→ aborted），未跑节点标 skipped
	Cancel(ctx context.Context, runID uuid.UUID) error // ➕ run 级 aborted 语义已存在，引擎必须能产生它
}
```

执行器清单（第二阶段实现，本期只留注册位）：`shell`、`buildkit`（复用 `internal/native` 的 BuildInput/Job 渲染）、`argocd_deploy`、`ssh_deploy`。

## 5. DAG 拓扑解析与调度（伪代码）

```
BuildGraph(defs):
    nameSet = {n.NodeName}                          # 校验 depends_on 引用存在，缺失 → 报错拒绝运行
    adj[succ] += dep; indegree[succ] = len(depends_on)
    若 Kahn 遍历计数 < |V| → 存环，拒绝运行           # 保存编排时就预检，触发时二次校验

ScheduleLoop(run):                                   # 引擎主循环（errgroup + 单 goroutine 汇聚）
    ready = indegree == 0 的节点                     # 第一层可并发
    failed = false
    对每个 ready 节点 go execute(node)

execute(node):
    ReportStatus(running); StartedAt=now
    err = executor.Execute(ctx, taskCtx)             # 超时用节点 timeout_seconds 包 ctx
    终态:
        success → status=success; outputs 合并到后继 Variables; 后继 indegree-- → 归零则入 ready
        failed  → status=failed; failed=true; cancel(ctx)          # fail-fast：取消其余在跑节点
        canceled→ status=aborted
    onTerminal(succ):                                # 后继处理
        failed/skipped/aborted 传播 → 后继 status=skipped（递归，含其全部下游）
    全部终态后聚合 run 状态:
        任一 failed → run=failed; 其余 aborted/skipped 已落
        取消所致   → run=aborted
        否则       → run=success
```

要点：
- **并发粒度**：入度为 0 的节点同层并发（`golang.org/x/sync/errgroup` + 有界信号量，并发上限可配）。
- **Skip 传播**：前置为 failed/skipped/aborted 时后继直接 `skipped`，不消耗执行器；传递到叶子为止。
- **失败策略**：默认 fail-fast（首个 failed 即取消在跑节点）——与现有 run 级 aborted 语义、资源保护一致；"跑完独立分支"留作后续 `on_failure=continue` 扩展位（YAGNI，本期不建模）。
- **幂等/恢复**：引擎重启后 `Run` 发现 run_nodes 已有 running 记录 → 走 K8s Job 状态对账（复用现有 poller 思路）后继续调度。

## 6. 架构图

### 6.1 ER 关系

```mermaid
erDiagram
    applications ||--|| pipelines : "一对一（既有）"
    pipelines ||--o{ pipeline_nodes : "定义"
    pipelines ||--o{ pipeline_runs : "运行（既有表复用）"
    pipeline_runs ||--o{ pipeline_run_nodes : "节点明细"
    pipeline_nodes ||--o{ pipeline_run_nodes : "定义快照"

    pipelines {
        uuid id PK
        uuid application_id FK
        string provider "jenkins|native|dag"
        jsonb variables "全局变量（新增）"
    }
    pipeline_nodes {
        uuid id PK
        uuid pipeline_id FK
        string node_name "pipeline 内唯一"
        string node_type "shell|buildkit|argocd_deploy|ssh_deploy"
        jsonb config
        jsonb depends_on "前置 node_name 数组"
    }
    pipeline_runs {
        uuid id PK
        uuid pipeline_id FK
        string status "整体状态（既有）"
        jsonb parameters "触发参数（既有）"
    }
    pipeline_run_nodes {
        uuid id PK
        uuid run_id FK
        uuid node_id FK
        string node_name "快照"
        string node_type "快照"
        jsonb config_snapshot
        string status "pending|running|success|failed|skipped|aborted"
        string external_ref "K8s Job 定位"
        text log_snapshot "节点独立日志"
        jsonb outputs "供下游 Variables"
    }
```

### 6.2 节点状态机

```mermaid
stateDiagram-v2
    [*] --> pending : 引擎创建 run_nodes
    pending --> running : 入度归零被调度
    pending --> skipped : 前置 failed/skipped/aborted 级联
    running --> success : 执行器返回 nil
    running --> failed : 执行器报错 / K8s Job Failed / 超时
    running --> aborted : run 取消或 fail-fast 波及
    success --> [*]
    failed --> [*]
    skipped --> [*]
    aborted --> [*]
```

### 6.3 调度流程

```mermaid
flowchart TB
    A[触发 Run: pipeline_runs 落 pending + 按 defs 生成 run_nodes 全 pending] --> B[加载图: 校验 depends_on 引用与成环]
    B -->|非法| Z1[run=failed, failure_detail=图错误]
    B -->|合法| C[就绪队列 = 入度 0 节点]
    C --> D{就绪节点并发执行<br/>executor.Execute}
    D --> E[节点终态落库 + eventbus 广播]
    E -->|success| F[outputs 合并至后继 Variables<br/>后继入度-1, 归零入队]
    F --> C
    E -->|failed| G[fail-fast: cancel 其余在跑节点]
    G --> H[在跑节点→aborted<br/>未跑下游→skipped 递归]
    E -->|全节点终态| I[聚合 run 状态落库<br/>failed / aborted / success]
```

## 7. 交付边界（设计时约定，均已交付）

- 设计期"本期"项：迁移 SQL、GORM model、engine.go 接口与类型、repository 契约、拓扑预检函数——已全部落地。
- 设计期"不做"项的后续落地：Engine 调度循环（含租约单执行者/fencing/接管）、五种执行器（git_clone/buildkit/shell/ssh_deploy/argocd_deploy）、前端编排画布与运行视图均已实现；`on_failure` 失败策略仍为后续扩展位（本期未建模）。

## 8. 变量解析与冲突（生产就绪第 19d 项）

优先级（低 → 高，后者覆盖前者）：

1. 全局变量 `pipelines.variables`；
2. 触发参数（run 创建时合并进 `run.Parameters`，仅非空值覆盖）；
3. 直接上游节点 `outputs`（`ReportOutput`，无论值是否为空均覆盖）。

并行上游产出同名键时，值相同可合并；值不同则下游节点派发前**显式失败**，错误信息指明下游节点、变量名与两个上游节点及各自值。不按 `depends_on` 顺序静默择一——那会让下游拿到不可预期值且无法追溯来源。

执行器插值统一走 `executors.ExpandVars`（`${NAME}`，`[A-Za-z_][A-Za-z0-9_]*`）：引用未定义变量立即失败并列出缺失变量名，不再把 `${...}` 原样带进镜像引用/通知消息。`notify` 与 `ssh_deploy`（镜像字段）均已切换到该函数，新增执行器应复用之。
