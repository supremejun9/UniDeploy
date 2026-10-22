-- 0040: Native 构建凭证（Maven settings.xml / NPM .npmrc / Git 访问令牌）
-- 全局一对多凭证库：组织级私服账号（Nexus/Artifactory/Verdaccio/GitLab）集中管理，
-- 流水线经 native_config.build_credential_ids 按需绑定，不与应用强耦合。
-- secret 为整文件内容（settings.xml 全文可达数 KB，用 TEXT 不限长），
-- AES-256-GCM 加密落库（pkg/crypto），接口不回显。
-- 幂等脚本。

CREATE TABLE IF NOT EXISTS build_credentials (
    id         UUID PRIMARY KEY,
    name       VARCHAR(255) NOT NULL,
    type       VARCHAR(50)  NOT NULL,
    secret     TEXT         NOT NULL DEFAULT '',
    host       VARCHAR(255) NOT NULL DEFAULT '',
    remarks    VARCHAR(500) NOT NULL DEFAULT '',
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_build_credentials_name ON build_credentials (name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_build_credentials_deleted_at ON build_credentials (deleted_at);
