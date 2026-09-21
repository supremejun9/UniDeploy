-- Phase 2: 环境软删除与 ArgoCD 集成支持

ALTER TABLE environments ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
ALTER TABLE environments DROP CONSTRAINT IF EXISTS environments_name_key;
CREATE UNIQUE INDEX IF NOT EXISTS idx_environments_name_active
    ON environments (name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_environments_deleted_at ON environments (deleted_at);

CREATE INDEX IF NOT EXISTS idx_deployment_records_argocd_app
    ON deployment_records (argocd_application_name);
