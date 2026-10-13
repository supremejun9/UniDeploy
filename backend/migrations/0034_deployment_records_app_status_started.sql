-- DORA MTTR：LATERAL 子查询按应用定位失败后首次成功部署（匹配查询形态）。
-- CONCURRENTLY 不锁写；注意不能在事务块内执行（逐文件单语句跑）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_deployment_records_app_status_started
    ON deployment_records (application_id, status, started_at);
