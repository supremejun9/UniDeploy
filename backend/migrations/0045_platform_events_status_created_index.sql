-- Phase: 体验提升批次 3 · 索引补充（spec 3.6）
-- platform_events 清理子查询（repository/platform_event_repository.go DeleteTerminalBefore）：
-- status IN (sent,failed) AND created_at < cutoff
-- CONCURRENTLY 不锁写；注意不能在事务块内执行（逐文件单语句跑）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_platform_events_status_created
    ON platform_events (status, created_at);

-- 对称回滚: DROP INDEX IF EXISTS idx_platform_events_status_created;
