-- 0020: 应用成员归属模型（R01 资源级隔离，修复横向越权）
-- 应用创建者自动写入 owner；role 仅 owner/member 两值；
-- 唯一索引限定未删除记录，软删后允许重新添加成员。幂等脚本。

CREATE TABLE IF NOT EXISTS application_members (
    id             UUID PRIMARY KEY,
    application_id UUID NOT NULL REFERENCES applications(id),
    user_id        UUID NOT NULL REFERENCES users(id),
    role           VARCHAR(20) NOT NULL,            -- owner / member
    created_at     TIMESTAMPTZ,
    updated_at     TIMESTAMPTZ,
    deleted_at     TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_application_members_app_user
    ON application_members (application_id, user_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_application_members_user ON application_members (user_id);
CREATE INDEX IF NOT EXISTS idx_application_members_deleted_at ON application_members (deleted_at);
