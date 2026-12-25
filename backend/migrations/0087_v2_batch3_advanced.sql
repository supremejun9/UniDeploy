-- 0087_v2_batch3_advanced.sql
-- UniDeploy v2.0 Batch 3 进阶治理与高阶 CD 迁移：
-- 1. application_secrets: 平台 AES-256-GCM 加密业务 Secret（严禁落入 GitLab，通过目标集群窄权限 SSA 直推）
-- 2. release_trains & release_train_items: 多服务组合发版单（分批次波次发布与联动回滚）
-- 3. deployment_records 扩展: 一句话根因诊断、轻量金丝雀状态、发版后 5 分钟异步稳定观察窗
-- 4. environments 扩展: 可选常驻 buildkitd Daemon 构建服务池配置

CREATE TABLE IF NOT EXISTS application_secrets (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id  UUID NOT NULL,
    environment_id  UUID NOT NULL,
    secret_name     VARCHAR(253) NOT NULL,
    description     VARCHAR(500) NOT NULL DEFAULT '',
    data_encrypted  TEXT NOT NULL DEFAULT '',
    keys            JSONB NOT NULL DEFAULT '[]',
    attach_env_from BOOLEAN NOT NULL DEFAULT true,
    last_synced_at  TIMESTAMPTZ,
    last_sync_error TEXT NOT NULL DEFAULT '',
    created_by      VARCHAR(255) NOT NULL DEFAULT '',
    updated_by      VARCHAR(255) NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ,
    deleted_at      TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_app_secrets_app_env_name
    ON application_secrets (application_id, environment_id, secret_name)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_app_secrets_app_env
    ON application_secrets (application_id, environment_id);

CREATE INDEX IF NOT EXISTS idx_app_secrets_deleted_at
    ON application_secrets (deleted_at);

CREATE TABLE IF NOT EXISTS release_trains (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name           VARCHAR(200) NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    environment_id UUID NOT NULL,
    status         VARCHAR(32) NOT NULL DEFAULT 'draft',
    current_wave   INTEGER NOT NULL DEFAULT 0,
    created_by     VARCHAR(255) NOT NULL DEFAULT '',
    started_at     TIMESTAMPTZ,
    finished_at    TIMESTAMPTZ,
    created_at     TIMESTAMPTZ,
    updated_at     TIMESTAMPTZ,
    deleted_at     TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_release_trains_env_id
    ON release_trains (environment_id);

CREATE INDEX IF NOT EXISTS idx_release_trains_status
    ON release_trains (status);

CREATE INDEX IF NOT EXISTS idx_release_trains_deleted_at
    ON release_trains (deleted_at);

CREATE TABLE IF NOT EXISTS release_train_items (
    id                     UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    train_id               UUID NOT NULL,
    application_id         UUID NOT NULL,
    image_tag              VARCHAR(255) NOT NULL,
    wave_order             INTEGER NOT NULL DEFAULT 1,
    deployment_id          UUID,
    previous_deployment_id UUID,
    status                 VARCHAR(32) NOT NULL DEFAULT 'pending',
    error_message          TEXT NOT NULL DEFAULT '',
    created_at             TIMESTAMPTZ,
    updated_at             TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_release_train_items_train_id
    ON release_train_items (train_id);

CREATE INDEX IF NOT EXISTS idx_release_train_items_app_id
    ON release_train_items (application_id);

ALTER TABLE deployment_records
    ADD COLUMN IF NOT EXISTS diagnosis            JSONB,
    ADD COLUMN IF NOT EXISTS canary_enabled       BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS canary_status        VARCHAR(32) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS canary_workload_name VARCHAR(253) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS post_watch_status    VARCHAR(32) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS post_watch_until     TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS post_watch_message   TEXT NOT NULL DEFAULT '';

ALTER TABLE environments
    ADD COLUMN IF NOT EXISTS buildkit_mode        VARCHAR(32) NOT NULL DEFAULT 'job',
    ADD COLUMN IF NOT EXISTS buildkit_daemon_addr VARCHAR(255) NOT NULL DEFAULT '';
