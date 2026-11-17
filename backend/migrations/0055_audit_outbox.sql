-- 0055: 审计发件箱（生产就绪第 15 项）
-- 审计事件先入队后投递：请求内同步写 audit_outbox（dedupe_key 幂等），
-- 入队成功后立即尝试投递 audit_logs；投递失败保持 pending，由 leader
-- 派发器按退避重试，进程重启不丢。audit_logs 主键与发件箱行同 ID，
-- 重复投递被 ON CONFLICT 吸收（无重复可见审计）。

CREATE TABLE IF NOT EXISTS audit_outbox (
    id              UUID PRIMARY KEY,
    dedupe_key      VARCHAR(200) NOT NULL,
    payload         JSONB        NOT NULL,
    status          VARCHAR(20)  NOT NULL DEFAULT 'pending',
    attempts        INTEGER      NOT NULL DEFAULT 0,
    last_error      TEXT,
    next_attempt_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    sent_at         TIMESTAMPTZ,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_audit_outbox_dedupe_key ON audit_outbox (dedupe_key);
CREATE INDEX IF NOT EXISTS idx_audit_outbox_status ON audit_outbox (status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_audit_outbox_updated_at ON audit_outbox (status, updated_at);

-- 对称回滚: DROP TABLE IF EXISTS audit_outbox;