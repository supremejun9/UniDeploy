-- 批次 4.16：RecoverStaleItemSync / ItemSyncSummaries 按 sync_status 扫描
-- RecoverStaleItemSync（repository/takeover_repository.go）：
-- sync_status = 'syncing' AND updated_at < now-10min
-- 列序 (sync_status, updated_at) 与等值前缀 + 范围扫描匹配
-- CONCURRENTLY 不锁写；注意不能在事务块内执行（逐文件单语句跑）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_takeover_items_sync_status_updated
    ON takeover_items (sync_status, updated_at);

-- 对称回滚: DROP INDEX IF EXISTS idx_takeover_items_sync_status_updated;
