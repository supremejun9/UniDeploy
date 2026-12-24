-- 0083_environment_defaults.sql
-- 环境级应用接入默认配置（S16）：新建应用选择该环境时自动继承默认镜像凭证、镜像项目、命名空间与流水线模板，
-- 减少研发重复填写基础设施参数。
ALTER TABLE environments
    ADD COLUMN IF NOT EXISTS default_registry_credential_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS default_registry_project VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS default_namespace VARCHAR(128) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS default_pipeline_template_id VARCHAR(64) NOT NULL DEFAULT '';

-- 对称回滚:
-- ALTER TABLE environments DROP COLUMN IF EXISTS default_pipeline_template_id, DROP COLUMN IF EXISTS default_namespace, DROP COLUMN IF EXISTS default_registry_project, DROP COLUMN IF EXISTS default_registry_credential_id;
