-- Phase: 体验提升批次 3 · 索引补充（spec 3.6）
-- 部署列表主查询（repository/deployment_repository.go List）：
-- application_id + environment_id 过滤 + created_at DESC 排序
-- 注：idx_deployment_records_application_id（0001_init）成为严格前缀冗余，
-- 为后续清理候选，本轮只增不删。
-- CONCURRENTLY 不锁写；注意不能在事务块内执行（逐文件单语句跑）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_deployments_app_env_created
    ON deployment_records (application_id, environment_id, created_at DESC);

-- 对称回滚: DROP INDEX IF EXISTS idx_deployments_app_env_created;
