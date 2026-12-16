-- 0074: 构建模板版本快照（build_template_versions）+ 应用/环境构建配置钉住版本
-- build_templates.version 此前只增号不落历史内容：模板一改立即波及存量应用。
-- 版本快照表保存每个版本的正文与参数 schema，应用配置按「模板 ID + 版本号」钉住解析；
-- 存量模板回填当前版本快照，存量 template 应用回填钉住模板当前版本号。幂等脚本。

CREATE TABLE IF NOT EXISTS build_template_versions (
    id            UUID PRIMARY KEY,
    template_id   UUID NOT NULL,
    version       INT NOT NULL,
    params_schema JSONB NOT NULL DEFAULT '[]',
    content       TEXT NOT NULL,
    remarks       VARCHAR(500) NOT NULL DEFAULT '',
    created_by    VARCHAR(255) NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_build_template_versions_template_version
    ON build_template_versions (template_id, version);

-- 存量模板：以当前版本号落一份当前内容快照
INSERT INTO build_template_versions (id, template_id, version, params_schema, content, remarks, created_by, created_at)
SELECT gen_random_uuid(), t.id, t.version, t.params_schema, t.content, t.remarks, t.created_by,
       COALESCE(t.updated_at, t.created_at, NOW())
FROM build_templates t
WHERE NOT EXISTS (
    SELECT 1 FROM build_template_versions v
    WHERE v.template_id = t.id AND v.version = t.version
);

ALTER TABLE applications ADD COLUMN IF NOT EXISTS build_template_version INT NOT NULL DEFAULT 0;
ALTER TABLE application_build_configs ADD COLUMN IF NOT EXISTS build_template_version INT NOT NULL DEFAULT 0;

-- 存量 template 绑定（应用级 + 环境级）：钉住模板当前版本号
UPDATE applications a
SET build_template_version = t.version
FROM build_templates t
WHERE t.id::text = a.build_template_id
  AND a.dockerfile_source = 'template'
  AND a.build_template_version = 0;

UPDATE application_build_configs c
SET build_template_version = t.version
FROM build_templates t
WHERE t.id::text = c.build_template_id
  AND c.dockerfile_source = 'template'
  AND c.build_template_version = 0;
