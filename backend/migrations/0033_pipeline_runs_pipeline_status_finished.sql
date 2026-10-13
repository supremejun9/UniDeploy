-- DORA lead time：按 pipeline 定位成功构建并按 finished_at 排序取最近一次。
-- CONCURRENTLY 不锁写；注意不能在事务块内执行（逐文件单语句跑）。
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_pipeline_runs_pipeline_status_finished
    ON pipeline_runs (pipeline_id, status, finished_at);
