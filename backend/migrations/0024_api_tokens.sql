-- 0024: 个人 API Token（R21）
-- token 明文仅在创建响应返回一次；库中只存 SHA256 哈希与展示前缀。
-- scopes 为 JSONB 字符串数组：read（全部 GET）/ deploy（部署/回滚/审批提交）

CREATE TABLE IF NOT EXISTS api_tokens (
    id            UUID PRIMARY KEY,
    user_id       UUID        NOT NULL,
    name          VARCHAR(100) NOT NULL,
    token_hash    VARCHAR(64)  NOT NULL,
    prefix        VARCHAR(16)  NOT NULL,
    scopes        JSONB,
    last_used_at  TIMESTAMPTZ,
    expires_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    deleted_at    TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_api_tokens_hash ON api_tokens (token_hash) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_api_tokens_user ON api_tokens (user_id);
