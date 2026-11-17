-- Phase: DAG 流水线（第一阶段：数据模型）
-- 原则：只增不删；pipelines / pipeline_runs 既有列全部保留，provider 扩展 dag 值

-- provider 支持 dag 引擎；variables 为流水线级全局变量（触发参数之外的静态变量）
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS variables JSONB DEFAULT '{}'::jsonb;

-- 节点定义表：一条流水线的 DAG 编排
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

-- 运行时节点状态表：每次运行的节点明细（前端节点视图 + 节点独立日志流）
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
    failure_detail JSONB,                          -- 复用 pipeline_runs.failure_detail 的 FailureDetail 结构
    outputs JSONB DEFAULT '{}'::jsonb,             -- 节点产出（如 IMAGE_REF），供下游节点 Variables 合并
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_pipeline_run_nodes_run_id ON pipeline_run_nodes (run_id);
CREATE INDEX IF NOT EXISTS idx_pipeline_run_nodes_status ON pipeline_run_nodes (status);
