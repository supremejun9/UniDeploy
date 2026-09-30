-- 部署位置选项查询覆盖索引（存量项）
CREATE INDEX IF NOT EXISTS idx_deployments_env_created
    ON deployment_records (environment_id, created_at DESC);
