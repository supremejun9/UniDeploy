-- 0080: 部署主机资源池（deploy_hosts）与 Host 型环境支持（environments 扩展）
-- 幂等脚本。

CREATE TABLE IF NOT EXISTS deploy_hosts (
    id                     UUID PRIMARY KEY,
    name                   VARCHAR(128) NOT NULL,
    host                   VARCHAR(255) NOT NULL,
    port                   INT NOT NULL DEFAULT 22,
    username               VARCHAR(64) NOT NULL,
    auth_type              VARCHAR(20) NOT NULL DEFAULT 'password',
    password               TEXT NOT NULL DEFAULT '',
    private_key            TEXT NOT NULL DEFAULT '',
    known_hosts            TEXT NOT NULL DEFAULT '',
    tags                   JSONB NOT NULL DEFAULT '[]',
    remarks                VARCHAR(500) NOT NULL DEFAULT '',
    last_connection_status VARCHAR(20) NOT NULL DEFAULT 'unknown',
    last_connection_at     TIMESTAMPTZ,
    created_by             VARCHAR(255) NOT NULL DEFAULT '',
    created_at             TIMESTAMPTZ,
    updated_at             TIMESTAMPTZ,
    deleted_at             TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_deploy_hosts_name ON deploy_hosts (name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_deploy_hosts_deleted_at ON deploy_hosts (deleted_at);

-- 扩展 environments 表以支持非 K8s 主机发布环境（env_type = 'gitops' | 'host'）
ALTER TABLE environments ADD COLUMN IF NOT EXISTS env_type VARCHAR(20) NOT NULL DEFAULT 'gitops';
ALTER TABLE environments ADD COLUMN IF NOT EXISTS host_tags JSONB NOT NULL DEFAULT '[]';
ALTER TABLE environments ADD COLUMN IF NOT EXISTS build_env_id UUID;

-- 放宽 K8s/ArgoCD 字段默认值，使 host 型环境可合法存空串
ALTER TABLE environments ALTER COLUMN k8s_cluster_url SET DEFAULT '';
ALTER TABLE environments ALTER COLUMN k8s_kubeconfig SET DEFAULT '';
ALTER TABLE environments ALTER COLUMN argocd_url SET DEFAULT '';
ALTER TABLE environments ALTER COLUMN argocd_token SET DEFAULT '';

-- 对称回滚:
-- ALTER TABLE environments DROP COLUMN IF EXISTS build_env_id, DROP COLUMN IF EXISTS host_tags, DROP COLUMN IF EXISTS env_type;
-- DROP TABLE IF EXISTS deploy_hosts;
