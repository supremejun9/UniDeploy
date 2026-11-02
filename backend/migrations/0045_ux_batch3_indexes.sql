-- Phase: 体验提升批次 3 · 索引补充（spec 3.6）
-- up/down 对称性：migrator 为 up-only，对称 DROP 语句以注释保留，回滚时手工执行。

-- platform_events 清理子查询（repository/platform_event_repository.go DeleteTerminalBefore）：
-- status IN (sent,failed) AND created_at < cutoff
CREATE INDEX IF NOT EXISTS idx_platform_events_status_created
    ON platform_events (status, created_at);

-- SSE Last-Event-ID 重放窗口查询（handler/sse_handler.go，后续 Task 引入）：
-- topic LIKE 'deployment.%'/'pipeline.%' AND created_at > ?（窗口 ≤5min）
CREATE INDEX IF NOT EXISTS idx_platform_events_created
    ON platform_events (created_at);

-- 部署列表主查询（repository/deployment_repository.go List）：
-- application_id + environment_id 过滤 + created_at DESC 排序
-- 对称回滚: DROP INDEX IF EXISTS idx_deployments_app_env_created;
CREATE INDEX IF NOT EXISTS idx_deployments_app_env_created
    ON deployment_records (application_id, environment_id, created_at DESC);

-- 对称回滚: DROP INDEX IF EXISTS idx_platform_events_status_created;
-- 对称回滚: DROP INDEX IF EXISTS idx_platform_events_created;
