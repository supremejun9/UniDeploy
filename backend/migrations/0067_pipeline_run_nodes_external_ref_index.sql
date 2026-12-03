-- 0067: 构建记录按环境筛选的关联索引
-- PipelineRun 列表按 environment_id 过滤时，子查询经 pipeline_run_nodes.external_ref
-- 关联 deployment_records.id；该索引让 (node_type, external_ref) 走索引而非全表扫描。
-- CONCURRENTLY 不锁写；pipeline_run_nodes 为热表，迁移执行器会识别并走非事务路径。

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_pipeline_run_nodes_type_external_ref
    ON pipeline_run_nodes (node_type, external_ref)
    WHERE external_ref <> '';
