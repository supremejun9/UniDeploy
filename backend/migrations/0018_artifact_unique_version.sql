-- 0018: 制品同名同版本唯一约束（P1）
-- 上传为 check-then-act：ExistsArtifact 查重与 CreateArtifact 落库之间无锁，
-- 并发上传同名同版本（如 CI 自动上传与人工重传同时到达）会产生两条记录
-- 指向同一物理文件，其一 SHA256 与实际内容不符，防静默覆盖（制品投毒面）
-- 被并发窗口绕过。以部分唯一索引兜底，冲突方回滚并返回 409；
-- AutoMigrate 路径由 pkg/database.AutoMigrate 内同名语句补齐
CREATE UNIQUE INDEX IF NOT EXISTS idx_artifacts_repo_name_version
    ON artifacts (repository_id, file_name, version)
    WHERE deleted_at IS NULL;
