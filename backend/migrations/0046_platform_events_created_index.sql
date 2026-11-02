-- Phase: 体验提升批次 3 · 索引补充（spec 3.6）
-- SSE Last-Event-ID 重放窗口查询（handler/sse_handler.go，后续 Task 引入）：
-- topic LIKE 'deployment.%'/'pipeline.%' AND created_at > ?（窗口 ≤5min）
-- CONCURRENTLY 不锁写；注意不能在事务块内执行（逐文件单语句跑）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_platform_events_created
    ON platform_events (created_at);

-- 对称回滚: DROP INDEX IF EXISTS idx_platform_events_created;
