-- 0056: Dockerfile 平台托管（构建模板 + 应用三选一来源）
-- 模板库（系统设置维护，seed 内置四模板走 Go 侧 First-OrCreate）；
-- 应用 dockerfile_source 三选一：repo（仓库内 Dockerfile，默认，存量零迁移）/
-- template（平台模板+参数）/ inline（自定义内容存平台）。
-- 幂等脚本。

CREATE TABLE IF NOT EXISTS build_templates (
    id            UUID PRIMARY KEY,
    name          VARCHAR(255) NOT NULL,
    category      VARCHAR(50) NOT NULL DEFAULT '',
    version       INT NOT NULL DEFAULT 1,
    params_schema JSONB NOT NULL DEFAULT '[]',
    content       TEXT NOT NULL,
    is_builtin    BOOLEAN NOT NULL DEFAULT FALSE,
    remarks       VARCHAR(500) NOT NULL DEFAULT '',
    created_by    VARCHAR(255) NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ,
    updated_at    TIMESTAMPTZ,
    deleted_at    TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_build_templates_name ON build_templates (name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_build_templates_deleted_at ON build_templates (deleted_at);

ALTER TABLE applications ADD COLUMN IF NOT EXISTS dockerfile_source VARCHAR(20) NOT NULL DEFAULT 'repo';
ALTER TABLE applications ADD COLUMN IF NOT EXISTS build_template_id VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE applications ADD COLUMN IF NOT EXISTS build_template_params JSONB NOT NULL DEFAULT '{}';
ALTER TABLE applications ADD COLUMN IF NOT EXISTS dockerfile_inline TEXT NOT NULL DEFAULT '';
