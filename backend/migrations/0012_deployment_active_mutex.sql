-- 0012: 部署并发互斥（同应用同环境同时只允许一条在途部署）
-- 应用层检查存在竞态窗口，此部分唯一索引为硬约束：并发创建时后者直接违反约束报错。

CREATE UNIQUE INDEX IF NOT EXISTS idx_deployments_active_app_env
    ON deployment_records (application_id, environment_id)
    WHERE status IN ('pending_approval', 'approved', 'pending', 'running');
