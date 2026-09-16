-- Phase 2.5: 镜像仓库配置、部署耗时、回滚支持

ALTER TABLE applications ADD COLUMN IF NOT EXISTS registry_type VARCHAR(50) DEFAULT '';
ALTER TABLE applications ADD COLUMN IF NOT EXISTS registry_url VARCHAR(500) DEFAULT '';

ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS duration_seconds INT;

CREATE INDEX IF NOT EXISTS idx_deployment_records_argo_active
    ON deployment_records (argocd_application_name)
    WHERE status IN ('pending', 'running');
