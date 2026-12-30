-- Phase: DAG 安全扫描告警汇总与外部 Git 溯源并发去重加固（0090）
-- 原则：完全幂等、只增不删

-- 1. pipeline_runs 增加非阻断告警汇总字段（NodeStatusWarning 产生时保持 status='success' 不误伤发版单，同时显式标记含安全/质量告警）
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS has_warning BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS warning_count INT NOT NULL DEFAULT 0;

-- 2. 清理历史可能存在的外部 Git 同 commit 并发重复溯源记录，再建部分唯一索引（仅约束未软删的 external_git 非空 commit）
DELETE FROM deployment_records a
USING deployment_records b
WHERE a.deleted_at IS NULL
  AND b.deleted_at IS NULL
  AND a.trigger_source = 'external_git'
  AND b.trigger_source = 'external_git'
  AND a.git_commit_sha <> ''
  AND a.git_commit_sha = b.git_commit_sha
  AND a.application_id = b.application_id
  AND a.environment_id = b.environment_id
  AND (a.created_at > b.created_at OR (a.created_at = b.created_at AND a.id > b.id));

CREATE UNIQUE INDEX IF NOT EXISTS uk_deployment_records_external_git_commit
    ON deployment_records (application_id, environment_id, git_commit_sha)
    WHERE deleted_at IS NULL AND trigger_source = 'external_git' AND git_commit_sha <> '';
