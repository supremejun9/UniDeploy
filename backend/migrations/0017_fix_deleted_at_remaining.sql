-- 0017: 补齐 0010 遗漏的软删除列
-- roles / system_settings / artifacts / artifact_repositories / credentials 的 GORM 模型
-- 含 gorm.DeletedAt（查询会追加 WHERE deleted_at IS NULL），但历史建表 SQL 缺失该列，
-- 导致 DB_AUTO_MIGRATE=false 的生产环境在角色/设置/制品接口上报 column "deleted_at" does not exist。

ALTER TABLE roles ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
CREATE INDEX IF NOT EXISTS idx_roles_deleted_at ON roles (deleted_at);

ALTER TABLE system_settings ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
CREATE INDEX IF NOT EXISTS idx_system_settings_deleted_at ON system_settings (deleted_at);

ALTER TABLE artifacts ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
CREATE INDEX IF NOT EXISTS idx_artifacts_deleted_at ON artifacts (deleted_at);

ALTER TABLE artifact_repositories ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
CREATE INDEX IF NOT EXISTS idx_artifact_repositories_deleted_at ON artifact_repositories (deleted_at);

ALTER TABLE credentials ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
CREATE INDEX IF NOT EXISTS idx_credentials_deleted_at ON credentials (deleted_at);
