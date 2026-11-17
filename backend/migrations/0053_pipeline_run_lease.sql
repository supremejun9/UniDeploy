-- Phase: DAG 租约单执行者与跨副本取消（A7）
-- pipeline_runs 引入租约三列 + 持久化取消请求列：
--   lease_owner      进程实例 ID（随机 UUID，装配层生成一次注入 engine，不得仅用主机名）
--   lease_generation 认领代次：每次认领 +1 单调递增，失租旧主落库凭它被 fencing 拒绝
--   lease_expires_at NULL = 未持有租约；认领/续租/过期判断一律用数据库 now()，不用应用时钟
--   cancel_requested 跨副本取消请求落库：owner 副本心跳观察后收敛 aborted 并清回 false

ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS lease_owner VARCHAR(80);
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS lease_generation BIGINT NOT NULL DEFAULT 0;
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS lease_expires_at TIMESTAMPTZ;
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS cancel_requested BOOLEAN NOT NULL DEFAULT false;

-- 对称回滚: ALTER TABLE pipeline_runs DROP COLUMN IF EXISTS cancel_requested, DROP COLUMN IF EXISTS lease_expires_at, DROP COLUMN IF EXISTS lease_generation, DROP COLUMN IF EXISTS lease_owner;
