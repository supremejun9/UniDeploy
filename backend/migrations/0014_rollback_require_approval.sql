-- 0014: 回滚审批独立开关（P0-2）
-- 回滚是故障恢复动作而非变更动作，默认免审批以保证 MTTR；
-- 需要强管控的環境可显式开启 rollback_require_approval=true

ALTER TABLE environments ADD COLUMN IF NOT EXISTS rollback_require_approval BOOLEAN NOT NULL DEFAULT false;
