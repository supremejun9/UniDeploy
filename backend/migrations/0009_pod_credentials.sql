-- 0009: Pod 管理 + 镜像仓库凭证 + Jenkins 全局配置
-- 幂等脚本，生产环境由 Flyway/Liquibase/goose 执行

-- 镜像仓库凭证（用户名/AK + 密码/SK，secret AES 加密存储）
CREATE TABLE IF NOT EXISTS registry_credentials (
    id          UUID PRIMARY KEY,
    name        VARCHAR(255) NOT NULL,
    type        VARCHAR(50)  NOT NULL,
    username    VARCHAR(255) NOT NULL DEFAULT '',
    secret      VARCHAR(1000) NOT NULL DEFAULT '',
    registry_url VARCHAR(500) NOT NULL DEFAULT '',
    region      VARCHAR(100) NOT NULL DEFAULT '',
    project_id  VARCHAR(100) NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ,
    updated_at  TIMESTAMPTZ,
    deleted_at  TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_registry_credentials_name ON registry_credentials (name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_registry_credentials_deleted_at ON registry_credentials (deleted_at);

-- 应用关联镜像仓库凭证（空串表示未关联）
ALTER TABLE applications ADD COLUMN IF NOT EXISTS registry_credential_id VARCHAR(64) NOT NULL DEFAULT '';

-- Jenkins 全局配置存于 system_settings（key = 'jenkins'），复用既有表结构
