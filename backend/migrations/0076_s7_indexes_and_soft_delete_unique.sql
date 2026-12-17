-- S7: 数据库索引补齐与软删同名重建部分唯一索引对齐
-- 1. roles(name) 与 artifact_repositories(name) 改为 WHERE deleted_at IS NULL 部分唯一索引，
--    解决软删除角色/制品库后无法创建同名资源的缺陷，并与 GORM 模型定义保持零漂移。
-- 2. pipeline_runs 补齐租约恢复扫描复合索引与 environment_ids GIN 索引。

DROP INDEX IF EXISTS idx_roles_name;
CREATE UNIQUE INDEX IF NOT EXISTS idx_roles_name_active ON roles (name) WHERE deleted_at IS NULL;

DROP INDEX IF EXISTS idx_artifact_repos_name;
DROP INDEX IF EXISTS idx_artifact_repositories_name;
CREATE UNIQUE INDEX IF NOT EXISTS idx_artifact_repos_name_active ON artifact_repositories (name) WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_pipeline_runs_lease_scan
    ON pipeline_runs (status, lease_expires_at)
    WHERE status = 'running';

CREATE INDEX IF NOT EXISTS idx_pipeline_runs_environment_ids_gin
    ON pipeline_runs USING GIN (environment_ids)
    WHERE environment_ids IS NOT NULL;
