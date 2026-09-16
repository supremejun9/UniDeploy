-- 0010: 修复 GORM 模型与 SQL 迁移的 schema 漂移
-- pipelines / deployment_approvals 的 GORM 模型含 gorm.DeletedAt（GORM 查询会追加
-- WHERE deleted_at IS NULL），但历史建表 SQL 缺失该列，导致 DB_AUTO_MIGRATE=false 的
-- 生产环境（走 migrations 建表）在审批/流水线接口上报 column "deleted_at" does not exist。

ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
CREATE INDEX IF NOT EXISTS idx_pipelines_deleted_at ON pipelines (deleted_at);

ALTER TABLE deployment_approvals ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
CREATE INDEX IF NOT EXISTS idx_deployment_approvals_deleted_at ON deployment_approvals (deleted_at);
