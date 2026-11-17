-- 0041: Native 基础镜像库
-- 全局基础镜像条目（如 jdk21-native → harbor.example.com/base/jdk:21），
-- 系统设置中集中维护，流水线配置从下拉选择，镜像地址以字符串快照写入
-- native_config.base_image（后台后续修改不回溯影响已配置流水线）。
-- 幂等脚本。

CREATE TABLE IF NOT EXISTS base_images (
    id         UUID PRIMARY KEY,
    name       VARCHAR(255) NOT NULL,
    image_ref  VARCHAR(500) NOT NULL,
    remarks    VARCHAR(500) NOT NULL DEFAULT '',
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_base_images_name ON base_images (name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_base_images_deleted_at ON base_images (deleted_at);
