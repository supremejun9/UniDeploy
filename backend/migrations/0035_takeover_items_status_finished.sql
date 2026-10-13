-- 接管落地聚合：按状态 + 完成时间窗口统计。
-- CONCURRENTLY 不锁写；注意不能在事务块内执行（逐文件单语句跑）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_takeover_items_status_finished
    ON takeover_items (status, finished_at);
