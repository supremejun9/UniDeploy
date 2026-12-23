-- 0081: DAG 流水线编排模板库（pipeline_templates）与流水线溯源字段
-- 幂等脚本。

CREATE TABLE IF NOT EXISTS pipeline_templates (
    id              UUID PRIMARY KEY,
    name            VARCHAR(128) NOT NULL,
    scene           VARCHAR(32) NOT NULL DEFAULT 'custom',
    target_env_type VARCHAR(20) NOT NULL DEFAULT 'any',
    description     VARCHAR(500) NOT NULL DEFAULT '',
    nodes           JSONB NOT NULL DEFAULT '[]',
    version         INT NOT NULL DEFAULT 1,
    is_builtin      BOOLEAN NOT NULL DEFAULT FALSE,
    is_active       BOOLEAN NOT NULL DEFAULT TRUE,
    created_by      VARCHAR(255) NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ,
    deleted_at      TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_pipeline_templates_name ON pipeline_templates (name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_pipeline_templates_deleted_at ON pipeline_templates (deleted_at);

ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS source_template_id UUID;
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS source_template_version INT;

-- 对称回滚:
-- ALTER TABLE pipelines DROP COLUMN IF EXISTS source_template_version, DROP COLUMN IF EXISTS source_template_id;
-- DROP TABLE IF EXISTS pipeline_templates;
