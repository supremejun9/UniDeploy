-- Phase 3.5: 极简审批流程

-- 环境审批配置
ALTER TABLE environments ADD COLUMN IF NOT EXISTS require_approval BOOLEAN DEFAULT false;
ALTER TABLE environments ADD COLUMN IF NOT EXISTS default_approvers JSONB;

-- 部署记录审批状态（字符串存储，无需 ALTER TYPE；新增 pending_approval / approved / rejected）
CREATE INDEX IF NOT EXISTS idx_deployment_records_pending_approval
    ON deployment_records (created_at DESC)
    WHERE status = 'pending_approval';

-- 审批通过后执行部署所需的原始参数
ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS target_revision VARCHAR(255);
ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS path VARCHAR(255);

-- 审批单
CREATE TABLE IF NOT EXISTS deployment_approvals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    deployment_id UUID REFERENCES deployment_records(id) NOT NULL UNIQUE,
    status VARCHAR(50) DEFAULT 'pending',  -- pending / approved / rejected / expired
    approvers JSONB NOT NULL,
    approved_by VARCHAR(255),
    rejected_by VARCHAR(255),
    comment TEXT,
    expires_at TIMESTAMP NOT NULL DEFAULT (NOW() + INTERVAL '48 hours'),
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_approvals_status ON deployment_approvals(status);
CREATE INDEX IF NOT EXISTS idx_approvals_expires ON deployment_approvals(expires_at) WHERE status = 'pending';
