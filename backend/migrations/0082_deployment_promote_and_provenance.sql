-- 0082: 部署记录补充镜像 Digest、GitOps Commit SHA 与环境晋升来源溯源字段
-- 幂等脚本；所有新增列均带默认值或可空，对存量部署记录与旧 Helm 模板完全兼容。

ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS image_digest VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS git_commit_sha VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS promoted_from_id UUID;

CREATE INDEX IF NOT EXISTS idx_deployment_records_promoted_from_id ON deployment_records (promoted_from_id);

-- 对称回滚: DROP INDEX IF EXISTS idx_deployment_records_promoted_from_id; ALTER TABLE deployment_records DROP COLUMN IF EXISTS promoted_from_id, DROP COLUMN IF EXISTS git_commit_sha, DROP COLUMN IF EXISTS image_digest;
