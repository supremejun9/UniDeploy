-- Phase: DAG 审批节点（流水线级人工审批单）
-- 原则：只增不删；审批单生命周期跟随运行记录级联清理

CREATE TABLE IF NOT EXISTS pipeline_approvals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id UUID NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    node_run_id UUID NOT NULL REFERENCES pipeline_run_nodes(id) ON DELETE CASCADE,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',   -- pending/approved/rejected/expired（复用 ApprovalStatus* 常量）
    approvers JSONB NOT NULL DEFAULT '[]'::jsonb,    -- 审批人用户名/角色列表（复用 StringList）
    approved_by VARCHAR(255),                        -- 通过人（终态后不可变）
    rejected_by VARCHAR(255),                        -- 拒绝人
    comment TEXT,                                    -- 审批意见（拒绝时必填）
    expires_at TIMESTAMP NOT NULL,                   -- 审批截止时间，超时转 expired
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

-- node_run_id 唯一：一次节点运行一张审批单，执行器重启重放幂等复用
CREATE UNIQUE INDEX IF NOT EXISTS uk_pipeline_approvals_node_run ON pipeline_approvals (node_run_id);
CREATE INDEX IF NOT EXISTS idx_pipeline_approvals_status ON pipeline_approvals (status);
