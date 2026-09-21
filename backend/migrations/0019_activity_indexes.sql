-- 0019: 活动流/趋势查询索引（F-14）
-- 仪表盘 Activity（deployment_records UNION ALL pipeline_runs ORDER BY created_at DESC）
-- 与 Overview/Trends 按 created_at 过滤聚合，两表此前仅有 application_id/status 等
-- 索引，排序与时间范围过滤退化为全表扫描 + 显式排序。
-- DESC 索引使「按时间倒序取前 N」直接沿索引扫描，无需排序步骤。

CREATE INDEX IF NOT EXISTS idx_deployments_created_at
    ON deployment_records (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_created_at
    ON pipeline_runs (created_at DESC);
