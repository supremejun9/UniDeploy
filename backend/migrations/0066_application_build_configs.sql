-- 0066: 构建配置按环境隔离（镜像仓库 + Dockerfile 来源）
-- 行不存在时回退 applications 表同名字段（创建表单填写的各环境初始值）；
-- 任一环境保存过即完全独立，无需回填存量数据。
-- 幂等脚本。

CREATE TABLE IF NOT EXISTS application_build_configs (
    id                     UUID PRIMARY KEY,
    application_id         UUID NOT NULL,
    environment_id         UUID NOT NULL,
    registry_type          VARCHAR(50) NOT NULL DEFAULT '',
    registry_url           VARCHAR(500) NOT NULL DEFAULT '',
    registry_project       VARCHAR(255) NOT NULL DEFAULT '',
    registry_credential_id VARCHAR(64) NOT NULL DEFAULT '',
    dockerfile_source      VARCHAR(20) NOT NULL DEFAULT 'repo',
    dockerfile_path        VARCHAR(255) NOT NULL DEFAULT '/Dockerfile',
    build_template_id      VARCHAR(64) NOT NULL DEFAULT '',
    build_template_params  JSONB NOT NULL DEFAULT '{}',
    dockerfile_inline      TEXT NOT NULL DEFAULT '',
    created_at             TIMESTAMPTZ,
    updated_at             TIMESTAMPTZ,
    deleted_at             TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_app_build_configs_app_env
    ON application_build_configs (application_id, environment_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_application_build_configs_deleted_at
    ON application_build_configs (deleted_at);
