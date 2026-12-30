-- 0089_release_train_build_mode.sql
-- 组合发版单支持「先构建再按波次发」模式：
-- 为 release_train_items 增加构建来源（image / build）、Git 分支/Tag、关联流水线及运行记录、产物镜像引用字段。

ALTER TABLE release_train_items
    ALTER COLUMN image_tag SET DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_type     VARCHAR(32)  NOT NULL DEFAULT 'image',
    ADD COLUMN IF NOT EXISTS git_ref         VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS pipeline_id     UUID,
    ADD COLUMN IF NOT EXISTS pipeline_run_id UUID,
    ADD COLUMN IF NOT EXISTS built_image_ref VARCHAR(500) NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_release_train_items_pipeline_run_id
    ON release_train_items (pipeline_run_id);
