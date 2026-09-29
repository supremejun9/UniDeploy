-- 接管任务重试计数上限（T8）
ALTER TABLE takeover_tasks
    ADD COLUMN IF NOT EXISTS retry_count INTEGER NOT NULL DEFAULT 0;
