-- 审计日志按操作类型过滤。
-- CONCURRENTLY 不锁写；注意不能在事务块内执行（逐文件单语句跑）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_audit_logs_action
    ON audit_logs (action);
