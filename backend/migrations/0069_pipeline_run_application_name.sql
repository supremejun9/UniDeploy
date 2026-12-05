-- 构建记录保留应用名快照：应用（含软删）后历史构建仍能显示触发时的应用名，
-- 避免发布记录出现「已删除应用 · 短 ID」。
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS application_name VARCHAR(255) NOT NULL DEFAULT '';

-- 回填历史记录：应用行仍存在（含软删，applications 为软删模型）时按流水线归属补名；
-- 已物理删除的历史应用无法还原，保持空串由前端兜底。
UPDATE pipeline_runs r
SET application_name = a.name
FROM pipelines p
JOIN applications a ON a.id = p.application_id
WHERE r.pipeline_id = p.id
  AND r.application_name = '';

-- 对称回滚: ALTER TABLE pipeline_runs DROP COLUMN IF EXISTS application_name;
