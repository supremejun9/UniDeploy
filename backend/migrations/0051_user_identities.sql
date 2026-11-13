-- Phase: 生产就绪批次 1 · B11 OAuth 以 issuer + subject 关联身份
-- 此前 OAuth2 回调按 IdP 返回的 preferred_username 命中同名本地账号即签发 JWT，
-- IdP 侧用户名可自定义时等于接管任意同名账号（含本地 admin）。
-- 外部身份改为 (issuer, subject) 唯一绑定：
--   uk_user_identities_issuer_subject  同一 IdP 的同一 subject 只能绑定一个平台账号
--   uk_user_identities_user_issuer     一个平台账号在同一 IdP 只绑定一个 subject
-- 存量账号不做自动回填（回填即按用户名合并，正是要消除的风险）：
-- 由管理员经 POST /api/v1/users/:id/oauth-identity 受审计绑定。
-- 幂等脚本。

CREATE TABLE IF NOT EXISTS user_identities (
    id         UUID PRIMARY KEY,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    issuer     VARCHAR(512) NOT NULL,
    subject    VARCHAR(255) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS uk_user_identities_issuer_subject ON user_identities (issuer, subject);
CREATE UNIQUE INDEX IF NOT EXISTS uk_user_identities_user_issuer ON user_identities (user_id, issuer);

-- 对称回滚: DROP TABLE IF EXISTS user_identities;
