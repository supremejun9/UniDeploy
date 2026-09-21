-- 0025: 多级审批（R22）
-- approval_steps：审批单的步骤链（创建审批时按环境配置展开物化）；
-- environments.approval_steps_config：环境级审批链配置（JSONB 数组）；
-- deployment_approvals.current_step：当前步骤序号（1-based，NULL/0=单级路径）。
-- 保留 deployment_approvals 作头表，过期逻辑不变（头表 expires_at 全链过期）。

CREATE TABLE IF NOT EXISTS approval_steps (
    id                UUID PRIMARY KEY,
    approval_id       UUID        NOT NULL,
    step_order        INTEGER     NOT NULL,
    approver_user_ids JSONB,
    approver_roles    JSONB,
    mode              VARCHAR(10) NOT NULL DEFAULT 'any',
    status            VARCHAR(20) NOT NULL DEFAULT 'pending',
    approved_by_list  JSONB,
    decided_by        VARCHAR(255),
    decided_at        TIMESTAMPTZ,
    comment           TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_approval_steps_approval ON approval_steps (approval_id, step_order);

ALTER TABLE environments ADD COLUMN IF NOT EXISTS approval_steps_config JSONB;
ALTER TABLE deployment_approvals ADD COLUMN IF NOT EXISTS current_step INTEGER;
