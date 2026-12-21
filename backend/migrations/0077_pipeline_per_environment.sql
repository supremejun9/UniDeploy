-- 0077: 流水线按「应用 × 环境」隔离（方案 A）
-- 1. pipelines 表增加 environment_id（可为空，兼容未绑定环境的存量/测试记录）
-- 2. 放开 application_id 单列唯一约束，改为 (application_id, environment_id) 软删安全唯一索引
-- 3. 自动回填存量流水线的 environment_id（优先按编排 argocd_deploy.env_name 推导，再回退应用 GitOps/接管绑定）

ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS environment_id UUID REFERENCES environments(id);

DROP INDEX IF EXISTS idx_pipelines_application_id;
CREATE INDEX IF NOT EXISTS idx_pipelines_application_id ON pipelines (application_id);
CREATE INDEX IF NOT EXISTS idx_pipelines_environment_id ON pipelines (environment_id);

-- 回填 1：DAG 编排里存在 argocd_deploy 节点时，以该节点指向的环境为准
UPDATE pipelines p
SET environment_id = sub.env_id
FROM (
    SELECT DISTINCT ON (pn.pipeline_id)
        pn.pipeline_id,
        e.id AS env_id
    FROM pipeline_nodes pn
    JOIN environments e
      ON e.name = NULLIF(TRIM(pn.config->>'env_name'), '')
     AND e.deleted_at IS NULL
    WHERE pn.node_type = 'argocd_deploy'
    ORDER BY pn.pipeline_id, pn.created_at ASC
) sub
WHERE p.id = sub.pipeline_id
  AND p.environment_id IS NULL;

-- 回填 2：无 argocd_deploy 节点的存量流水线，回退应用主 GitOps / 接管 / 绑定表环境
UPDATE pipelines p
SET environment_id = sub.env_id
FROM (
    SELECT
        p2.id AS pipeline_id,
        COALESCE(
            (SELECT e.id FROM environments e WHERE e.deleted_at IS NULL AND e.id::text = NULLIF(TRIM(a.gitops->>'environment_id'), '') LIMIT 1),
            (SELECT e.id FROM environments e WHERE e.deleted_at IS NULL AND e.id::text = NULLIF(TRIM(a.takeover->>'environment_id'), '') LIMIT 1),
            (SELECT b.environment_id FROM application_gitops_bindings b JOIN environments e ON e.id = b.environment_id AND e.deleted_at IS NULL WHERE b.application_id = a.id ORDER BY b.created_at ASC LIMIT 1)
        ) AS env_id
    FROM pipelines p2
    JOIN applications a ON a.id = p2.application_id
    WHERE p2.environment_id IS NULL
) sub
WHERE p.id = sub.pipeline_id
  AND p.environment_id IS NULL
  AND sub.env_id IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uk_pipelines_app_env_active
    ON pipelines (application_id, environment_id)
    WHERE deleted_at IS NULL AND environment_id IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uk_pipelines_app_default_active
    ON pipelines (application_id)
    WHERE deleted_at IS NULL AND environment_id IS NULL;
