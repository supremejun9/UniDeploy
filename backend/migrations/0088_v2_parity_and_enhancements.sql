-- 0088_v2_parity_and_enhancements.sql
-- UniDeploy v2.0 方案全量闭环与企业级治理增强迁移：
-- 1. environments: 补齐 §6.2 上线成功后反向给源码补打归档 Git Tag 开关/前缀，以及非生产环境定时自动休眠/唤醒（FinOps）配置
-- 2. pipelines: 补齐 §6.1 Git tag_push 标签推送触发、标签过滤与 Monorepo 变更路径过滤（watch_paths）
-- 3. registry_credentials: 支持内网自签证书 Harbor 仓库 TLS 跳过校验开关（供 crane 跨仓晋升与 HEAD Manifest 预检使用）
-- 4. release_trains: 支持波次全部成功后自动推进下一波次（auto_advance）
-- 5. deployment_records: 补充观察窗活跃扫描与外部 Git 提交去重性能索引

ALTER TABLE environments
    ADD COLUMN IF NOT EXISTS auto_archive_git_tag   BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS archive_git_tag_prefix VARCHAR(64) NOT NULL DEFAULT 'release-',
    ADD COLUMN IF NOT EXISTS auto_sleep_enabled     BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS auto_sleep_cron        VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS auto_wake_cron         VARCHAR(64) NOT NULL DEFAULT '';

ALTER TABLE pipelines
    ADD COLUMN IF NOT EXISTS auto_trigger_tag BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS tag_filter       VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS watch_paths      JSONB NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE registry_credentials
    ADD COLUMN IF NOT EXISTS insecure_skip_tls_verify BOOLEAN NOT NULL DEFAULT false;

ALTER TABLE release_trains
    ADD COLUMN IF NOT EXISTS auto_advance BOOLEAN NOT NULL DEFAULT false;

CREATE INDEX IF NOT EXISTS idx_deployment_records_post_watch_active
    ON deployment_records (post_watch_until)
    WHERE post_watch_status = 'watching';

CREATE INDEX IF NOT EXISTS idx_deployment_records_app_env_commit
    ON deployment_records (application_id, environment_id, git_commit_sha)
    WHERE git_commit_sha <> '';
