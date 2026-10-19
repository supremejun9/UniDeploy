-- 部署记录 Force 标记：用户确认迁移首部署的工作负载差异后带确认重新提交，
-- 审批链路需要随记录持久化该确认（审批执行时透传 EnsureApplicationSafe）
ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS "force" BOOLEAN NOT NULL DEFAULT FALSE;
