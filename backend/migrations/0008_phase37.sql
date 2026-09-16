-- Phase 3.7: 自定义角色 / LDAP / 制品库

-- 自定义角色（permissions 为权限标识数组，如 "applications:view"）
CREATE TABLE IF NOT EXISTS roles (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name VARCHAR(100) NOT NULL,
    description VARCHAR(500),
    permissions JSONB NOT NULL DEFAULT '[]',
    is_system BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_roles_name ON roles (name);

-- 用户-角色关联（支持多角色）
CREATE TABLE IF NOT EXISTS user_roles (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role_id UUID NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
    created_at TIMESTAMP DEFAULT NOW(),
    PRIMARY KEY (user_id, role_id)
);

-- 用户认证来源：local / ldap
ALTER TABLE users ADD COLUMN IF NOT EXISTS auth_source VARCHAR(20) NOT NULL DEFAULT 'local';
-- 用户名唯一性仅约束未删除用户（软删除后允许重建同名账号）
-- 0001 以列内联 UNIQUE 建了全局唯一约束 users_username_key，仅 DROP INDEX 无法移除，
-- 残留会导致「软删后重建同名用户」仍然失败且与 AutoMigrate 产物（部分唯一索引）漂移
DROP INDEX IF EXISTS idx_users_username;
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_username_key;
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username_active ON users (username) WHERE deleted_at IS NULL;

-- 制品库
CREATE TABLE IF NOT EXISTS artifact_repositories (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name VARCHAR(255) NOT NULL,
    description VARCHAR(500),
    storage_path VARCHAR(500) NOT NULL DEFAULT '',
    created_by VARCHAR(255) NOT NULL,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_artifact_repos_name ON artifact_repositories (name);

CREATE TABLE IF NOT EXISTS artifacts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    repository_id UUID NOT NULL REFERENCES artifact_repositories(id) ON DELETE CASCADE,
    application_id UUID REFERENCES applications(id),
    file_name VARCHAR(500) NOT NULL,
    version VARCHAR(100) NOT NULL DEFAULT '',
    size BIGINT NOT NULL DEFAULT 0,
    sha256 VARCHAR(64) NOT NULL DEFAULT '',
    content_type VARCHAR(255) NOT NULL DEFAULT 'application/octet-stream',
    storage_key VARCHAR(700) NOT NULL,
    uploaded_by VARCHAR(255) NOT NULL,
    created_at TIMESTAMP DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_artifacts_repository ON artifacts (repository_id);
CREATE INDEX IF NOT EXISTS idx_artifacts_application ON artifacts (application_id);

-- 制品库存储凭证（预留：local / oss / s3）
CREATE TABLE IF NOT EXISTS credentials (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name VARCHAR(255) NOT NULL,
    type VARCHAR(50) NOT NULL DEFAULT 'local',
    config JSONB,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_credentials_name ON credentials (name);
